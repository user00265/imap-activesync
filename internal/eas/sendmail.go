package eas

import (
	"bytes"
	"context"
	"errors"
	"net/mail"
	"strconv"
	"strings"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/imap"
	"imap-activesync/internal/smtp"
	"imap-activesync/internal/store"
)

// Compose (SendMail / SmartReply / SmartForward) failure Status values. The spec
// is explicit that these are NOT a command-specific enum: "Valid Status values
// are listed in section 2.2.2" ([MS-ASCMD] 2.2.3.177.14 / .16) — i.e. the common
// status codes. Returned only on failure; success is an empty response with no
// Status element ([MS-ASCMD] 2.2.1.17).
const (
	composeStatusInvalidContent      = 101 // missing/empty <Mime> content
	composeStatusInvalidXML          = 103 // malformed command structure
	composeStatusInvalidMIME         = 107 // <Mime> could not be parsed
	composeStatusServerError         = 110 // server misconfiguration (no SMTP endpoint)
	composeStatusRetryLater          = 111 // transient submission failure (retry)
	composeStatusRecipientUnresolved = 116 // an SMTP recipient was rejected
	composeStatusNoRecipient         = 119 // message has no resolvable recipients
	composeStatusSubmissionFailed    = 120 // generic SMTP submission failure
)

// handleSendMail submits an outbound message ([MS-ASCMD] 2.2.1.17). The device
// supplies a complete MIME message in <Mime>; the daemon relays it via the
// domain's SMTP submission endpoint using the device's own credentials, and
// (if requested) saves a copy to the Sent folder. Success is an empty HTTP 200.
func (s *Server) handleSendMail(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagComposeMailSendMail {
		return composeStatus(wbxml.TagComposeMailSendMail, composeStatusInvalidXML), nil
	}
	if code := s.submitOutbound(ctx, req, root); code != 0 {
		return composeStatus(wbxml.TagComposeMailSendMail, code), nil
	}
	return nil, nil // empty response = success
}

// submitOutbound relays the <Mime> of a ComposeMail command (SendMail /
// SmartReply / SmartForward) via SMTP and optionally saves to Sent. It returns
// 0 on success or a ComposeMail status code on failure.
func (s *Server) submitOutbound(ctx context.Context, req *Request, root *wbxml.Element) int {
	mimeEl := root.Child(wbxml.TagComposeMailMime)
	if mimeEl == nil {
		req.Log.Debug("compose: request carried no Mime element")
		return composeStatusInvalidContent
	}
	raw := mimeBytes(mimeEl)
	if len(raw) == 0 {
		req.Log.Debug("compose: Mime element was empty")
		return composeStatusInvalidContent
	}
	backend := req.Account.Backend
	if backend.SMTPAddress == "" {
		req.Log.Error("compose: no smtp_address configured")
		return composeStatusServerError
	}
	to, err := parseRecipients(raw)
	if err != nil {
		req.Log.Warn("compose: Mime could not be parsed", "err", err)
		return composeStatusInvalidMIME
	}
	if len(to) == 0 {
		req.Log.Warn("compose: message has no resolvable recipients")
		return composeStatusNoRecipient
	}
	outMsg := stripBcc(raw)
	// [MS-ASCMD] 2.2.1.17: the envelope sender is the authenticated user, set on
	// the server — NOT whatever From the device put in the MIME (which would let a
	// device spoof an arbitrary sender at submission).
	from := req.Account.Login

	user, pass, _ := req.HTTP.BasicAuth()
	submitter := smtp.New(backend.SMTPAddress, backend.SMTPStartTLS, backend.TLSConfig())
	req.Log.Debug("compose: submitting", "from", from, "recipients", len(to), "endpoint", backend.SMTPAddress)
	if err := submitter.Send(ctx, user, pass, from, to, outMsg); err != nil {
		code := classifySubmitError(err)
		req.Log.Warn("compose: submission failed", "err", err, "status", code)
		return code
	}
	req.Log.Notice("mail sent", "from", from, "recipients", len(to))
	s.learnSentContacts(req, raw)
	if root.Child(wbxml.TagComposeMailSaveInSentItems) != nil {
		s.saveToSent(ctx, req, outMsg)
	}
	return 0
}

// classifySubmitError maps an SMTP submission failure to its [MS-ASCMD] §2.2.2
// ComposeMail Status: a connection-level hiccup is retryable (111), a refused
// recipient is unresolved (116), and everything else is a generic submission
// failure (120).
func classifySubmitError(err error) int {
	switch {
	case errors.Is(err, smtp.ErrTransient):
		return composeStatusRetryLater
	case errors.Is(err, smtp.ErrRecipientRejected):
		return composeStatusRecipientUnresolved
	case errors.Is(err, smtp.ErrNoRecipients):
		return composeStatusNoRecipient
	default:
		return composeStatusSubmissionFailed
	}
}

func mimeBytes(el *wbxml.Element) []byte {
	if el.HasText() {
		return []byte(el.Str())
	}
	return el.Bytes()
}

// parseRecipients derives the SMTP envelope recipient list from the message
// headers (To + Cc + Bcc). A non-nil error means the MIME headers could not be
// parsed at all (→ caller maps to InvalidMIME); an empty list with a nil error
// means the message addressed no one (→ MessageHasNoRecipient). The envelope
// SENDER is not derived here — it is always the authenticated identity.
func parseRecipients(raw []byte) (to []string, err error) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{})
	for _, hdr := range []string{"To", "Cc", "Bcc"} {
		list, e := msg.Header.AddressList(hdr)
		if e != nil {
			continue
		}
		for _, a := range list {
			// De-dup case-insensitively (RFC 5321 §2.3.11/§4.1.2: the domain is
			// case-insensitive; common mail systems fold the local-part too).
			key := strings.ToLower(a.Address)
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			to = append(to, a.Address)
		}
	}
	return to, nil
}

// stripBcc removes blind-copy headers (Bcc and Resent-Bcc, with their folded
// continuation lines) from the transmitted message; their recipients are still
// delivered via RCPT TO. Both carry blind-copy semantics and MUST NOT be exposed
// to other recipients (RFC 5322 §3.6.3 / §3.6.6).
func stripBcc(raw []byte) []byte {
	sep := []byte("\r\n\r\n")
	idx := bytes.Index(raw, sep)
	if idx < 0 {
		sep = []byte("\n\n")
		idx = bytes.Index(raw, sep)
	}
	if idx < 0 {
		return raw // no header/body boundary; leave untouched
	}
	header := raw[:idx]
	rest := raw[idx:]

	lines := bytes.Split(header, []byte("\n"))
	out := make([][]byte, 0, len(lines))
	skip := false
	for _, line := range lines {
		trimmed := bytes.TrimRight(line, "\r")
		if skip {
			if len(trimmed) > 0 && (trimmed[0] == ' ' || trimmed[0] == '\t') {
				continue // folded continuation of the Bcc header
			}
			skip = false
		}
		if hasPrefixFold(trimmed, "bcc:") || hasPrefixFold(trimmed, "resent-bcc:") {
			skip = true
			continue
		}
		out = append(out, line)
	}
	return append(bytes.Join(out, []byte("\n")), rest...)
}

func hasPrefixFold(b []byte, prefix string) bool {
	if len(b) < len(prefix) {
		return false
	}
	return strings.EqualFold(string(b[:len(prefix)]), prefix)
}

// saveToSent best-effort appends the sent message to the Sent folder, marked
// read.
func (s *Server) saveToSent(ctx context.Context, req *Request, msg []byte) {
	mailbox := s.sentMailbox(req.Account.Ref)
	if mailbox == "" {
		return
	}
	err := req.Account.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		ac := cl.Append(mailbox, int64(len(msg)), &goimap.AppendOptions{Flags: []goimap.Flag{goimap.FlagSeen}})
		if _, err := ac.Write(msg); err != nil {
			return err
		}
		if err := ac.Close(); err != nil {
			return err
		}
		_, err := ac.Wait()
		return err
	})
	if err != nil {
		// Save-to-Sent is best-effort (the message was already relayed), so this
		// never fails the command — but distinguish a full mailbox so an operator
		// can see it ([OVERQUOTA]) rather than reading it as a generic glitch.
		if imap.IsOverQuota(err) {
			req.Log.Warn("sendmail: save to Sent skipped — mailbox full", "mailbox", mailbox, "err", err)
		} else {
			req.Log.Warn("sendmail: save to Sent failed", "err", err)
		}
	}
}

// learnSentContacts extracts To/Cc/Bcc addresses from a successfully-sent
// message and upserts them into the learned contact store. Names from outgoing
// mail are the highest-quality signal — the user deliberately chose them.
func (s *Server) learnSentContacts(req *Request, raw []byte) {
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return
	}
	account := req.Account.Ref.Account
	for _, hdr := range []string{"To", "Cc", "Bcc"} {
		list, _ := msg.Header.AddressList(hdr)
		for _, a := range list {
			if a.Address == "" {
				continue
			}
			_ = s.store.UpsertContact(account, store.Contact{
				Email:       a.Address,
				DisplayName: a.Name,
				Source:      store.ContactSourceSent,
			})
		}
	}
}

func (s *Server) sentMailbox(ref store.AccountRef) string {
	fh, ok, err := s.store.GetFolderHierarchy(ref)
	if err != nil || !ok {
		return ""
	}
	for _, f := range fh.Folders {
		if f.Type == folderTypeSent {
			return f.Mailbox
		}
	}
	return ""
}

// composeStatus builds a ComposeMail error response under the given command tag.
func composeStatus(tag wbxml.Tag, code int) *wbxml.Element {
	return wbxml.Node(tag,
		wbxml.Text(wbxml.TagComposeMailStatus, strconv.Itoa(code)),
	)
}
