package eas

import (
	"bytes"
	"errors"
	"html"
	"io"
	"mime"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	nethtml "golang.org/x/net/html"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"

	"imap-activesync/internal/eas/wbxml"
)

// easDateLayout is the EAS DateReceived format ([MS-ASDTYPE] DateTime).
const easDateLayout = "2006-01-02T15:04:05.000Z"

// Body Type values ([MS-ASAIRS] 2.2.2.41).
const (
	bodyTypePlain = 1
	bodyTypeHTML  = 2
	bodyTypeMIME  = 4
)

// bodyPref is the client's requested body rendering (from BodyPreference).
type bodyPref struct {
	typ        int  // 1 plain, 2 html, 4 MIME; 0 = unset
	truncation int  // TruncationSize; 0 = no truncation (full body)
	preview    int  // requested Preview length ([MS-ASAIRS] 2.2.2.41); 0 = none
	scrubBody  bool // Apple device: deliver the Type-1/2 body as scrubbed clean text
}

// fetchedEmail is one message fetched from IMAP with its raw body and structure.
type fetchedEmail struct {
	uid           goimap.UID
	read          bool
	flagged       bool
	envelope      *goimap.Envelope
	internalDate  time.Time
	raw           []byte
	bodyStructure goimap.BodyStructure
}

// renderEmailData builds the EAS ApplicationData (Email + AirSyncBase Body +
// Attachments) for a message ([MS-ASEMAIL] / [MS-ASAIRS]).
func renderEmailData(m fetchedEmail, collID string, pref bodyPref) *wbxml.Element {
	data := wbxml.Node(wbxml.TagAirSyncApplicationData)
	appendEmailProperties(data, m, collID, pref)
	return data
}

// appendEmailProperties appends the email fields, body, and attachments to a
// container (Sync ApplicationData or Search Properties).
func appendEmailProperties(data *wbxml.Element, m fetchedEmail, collID string, pref bodyPref) {
	// Element order matches what Exchange/Z-Push actually put on the wire (the
	// streamer order in z-push syncmail.php), which is what iOS is built against
	// and accepts. NOTE: the [MS-ASEMAIL] §6.1 XSD sequence and the §4 example
	// disagree with each other AND with this — a real spec inconsistency — and iOS
	// renders nothing if the order doesn't match the Exchange order. Verified by
	// capturing the predecessor's working response. Order:
	//   To, Cc, From, Subject, ThreadTopic, DateReceived, DisplayTo, Importance,
	//   Read, MessageClass, ReplyTo, InternetCPID, Body, Attachments, ContentClass,
	//   Flag, NativeBodyType.
	if env := m.envelope; env != nil {
		appendIf(data, wbxml.TagEmailTo, formatAddrList(env.To))
		appendIf(data, wbxml.TagEmailCc, formatAddrList(env.Cc))
		appendIf(data, wbxml.TagEmailFrom, formatAddrList(env.From))
		data.Append(wbxml.Text(wbxml.TagEmailSubject, sanitizeText(env.Subject)))
		appendIf(data, wbxml.TagEmailThreadTopic, sanitizeText(env.Subject))
	}
	data.Append(wbxml.Text(wbxml.TagEmailDateReceived, m.internalDate.UTC().Format(easDateLayout)))
	if env := m.envelope; env != nil {
		appendIf(data, wbxml.TagEmailDisplayTo, displayNames(env.To))
	}
	data.Append(wbxml.Text(wbxml.TagEmailImportance, "1"))
	data.Append(wbxml.Text(wbxml.TagEmailRead, boolBit(m.read)))
	data.Append(wbxml.Text(wbxml.TagEmailMessageClass, "IPM.Note"))
	if env := m.envelope; env != nil {
		appendIf(data, wbxml.TagEmailReplyTo, formatAddrList(env.ReplyTo))
	}
	// InternetCPID ([MS-ASEMAIL] 2.2.2.39): the message's original code page. The
	// daemon decodes all bodies to UTF-8, so it reports UTF-8 (code page 65001).
	data.Append(wbxml.Text(wbxml.TagEmailInternetCPID, "65001"))

	typ, content, truncated, est := renderBody(m.raw, pref)
	// The body Data goes out as a WBXML inline string (STR_I) for EVERY type,
	// including MIME (Type 4). renderBody has already NUL-stripped and
	// UTF-8-coerced the content, so it is a safe inline string. Exchange/Z-Push
	// stream the MIME body this way (STREAMER_TYPE_STREAM_ASPLAIN) and iOS renders
	// it; emitting MIME as OPAQUE parses cleanly but leaves iOS showing an empty
	// body — verified byte-for-byte against the predecessor's working response.
	body := wbxml.Node(wbxml.TagAirSyncBaseBody,
		wbxml.Text(wbxml.TagAirSyncBaseType, strconv.Itoa(typ)),
		wbxml.Text(wbxml.TagAirSyncBaseEstimatedDataSize, strconv.Itoa(est)),
		wbxml.Text(wbxml.TagAirSyncBaseTruncated, boolBit(truncated)),
		wbxml.Text(wbxml.TagAirSyncBaseData, content),
	)
	// AirSyncBase Preview ([MS-ASAIRS] 2.2.2.41): a short plaintext list snippet,
	// emitted ONLY when the client asked for one (a Preview length in its
	// BodyPreference) — matching Z-Push (imap.php:1282). Always scrubbed plaintext.
	if pref.preview > 0 {
		if pv := truncateRunes(scrubbedText(m.raw), pref.preview); pv != "" {
			body.Append(wbxml.Text(wbxml.TagAirSyncBasePreview, pv))
		}
	}
	data.Append(body)

	if att := attachmentsElement(collID, m.uid, m.bodyStructure); att != nil {
		data.Append(att)
	}

	data.Append(wbxml.Text(wbxml.TagEmailContentClass, "urn:content-classes:message"))
	// Flag ([MS-ASEMAIL] 2.2.2.27): always a Flag container holding a FlagStatus
	// child — 0 = not flagged, 2 = flagged for follow-up. Exchange/Z-Push always
	// emit the FlagStatus child; iOS rejects a bare empty <Flag/>. (Our wbxml table
	// names the FlagStatus token TagEmailStatus.)
	flagStatus := "0"
	if m.flagged {
		flagStatus = "2"
	}
	data.Append(wbxml.Node(wbxml.TagEmailFlag, wbxml.Text(wbxml.TagEmailStatus, flagStatus)))

	nbt := typ
	if nbt == bodyTypeMIME {
		nbt = bodyTypePlain
	}
	data.Append(wbxml.Text(wbxml.TagAirSyncBaseNativeBodyType, strconv.Itoa(nbt)))
}

// attachmentsElement enumerates a message's attachment parts into an
// AirSyncBase Attachments element. Each attachment's FileReference encodes
// "collId:uid:partPath" so ItemOperations can fetch it later. Returns nil when
// there are no attachments.
func attachmentsElement(collID string, uid goimap.UID, bs goimap.BodyStructure) *wbxml.Element {
	if bs == nil {
		return nil
	}
	wrap := wbxml.Node(wbxml.TagAirSyncBaseAttachments)
	bs.Walk(func(path []int, part goimap.BodyStructure) bool {
		sp, ok := part.(*goimap.BodyStructureSinglePart)
		if !ok || !isAttachment(sp) {
			return true // descend into multiparts
		}
		name := attachmentFilename(sp)
		if name == "" {
			name = "attachment"
		}
		// [MS-ASAIRS] 2.2.2.7 Attachment children, in schema order: DisplayName,
		// FileReference, Method, EstimatedDataSize, ContentId, IsInline. NOTE:
		// ContentType is NOT a valid Attachment child (it belongs to Body /
		// ItemOperations Properties) — emitting it produced a malformed Attachment
		// that iOS rejected, re-priming the whole folder.
		att := wbxml.Node(wbxml.TagAirSyncBaseAttachment,
			wbxml.Text(wbxml.TagAirSyncBaseDisplayName, sanitizeText(name)),
			wbxml.Text(wbxml.TagAirSyncBaseFileReference, fileReference(collID, uid, path)),
			wbxml.Text(wbxml.TagAirSyncBaseMethod, "1"), // normal attachment
			wbxml.Text(wbxml.TagAirSyncBaseEstimatedDataSize, strconv.FormatUint(uint64(sp.Size), 10)),
		)
		if d := sp.Disposition(); d != nil && strings.EqualFold(d.Value, "inline") {
			att.Append(wbxml.Text(wbxml.TagAirSyncBaseIsInline, "1"))
		}
		wrap.Append(att)
		return true
	})
	if len(wrap.Children) == 0 {
		return nil
	}
	return wrap
}

func isAttachment(sp *goimap.BodyStructureSinglePart) bool {
	if d := sp.Disposition(); d != nil && strings.EqualFold(d.Value, "attachment") {
		return true
	}
	return attachmentFilename(sp) != ""
}

// attachmentFilename resolves a part's filename, including RFC 2231
// extended/continued forms (filename*=UTF-8”…, filename*0*=…, filename*1*=…)
// that the plain Filename() helper misses — so non-ASCII / long filenames aren't
// lost and shown as the "attachment" fallback.
func attachmentFilename(sp *goimap.BodyStructureSinglePart) string {
	if fn := sp.Filename(); fn != "" {
		return fn
	}
	if d := sp.Disposition(); d != nil {
		if fn := reassembleParam(d.Params, "filename"); fn != "" {
			return fn
		}
	}
	return reassembleParam(sp.Params, "name")
}

// reassembleParam reconstructs an RFC 2231 parameter (handling charset/percent
// encoding and *N* continuations) by handing the raw params to mime.ParseMediaType,
// which implements RFC 2231.
func reassembleParam(params map[string]string, base string) string {
	if params == nil {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("application/octet-stream")
	for k, v := range params {
		lk := strings.ToLower(k)
		if lk != base && !strings.HasPrefix(lk, base+"*") {
			continue
		}
		sb.WriteString("; ")
		sb.WriteString(k)
		sb.WriteByte('=')
		if strings.HasSuffix(k, "*") {
			sb.WriteString(v) // RFC 2231 extended value: token form, unquoted
		} else {
			sb.WriteString(mimeQuoteString(v))
		}
	}
	if _, ps, err := mime.ParseMediaType(sb.String()); err == nil {
		return ps[base]
	}
	return ""
}

func mimeQuoteString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := range len(s) {
		if s[i] == '"' || s[i] == '\\' {
			b.WriteByte('\\')
		}
		b.WriteByte(s[i])
	}
	b.WriteByte('"')
	return b.String()
}

// renderBody selects and truncates the body per the client's preference.
func renderBody(raw []byte, pref bodyPref) (typ int, content string, truncated bool, est int) {
	// Apple devices don't request a <Preview> and use the truncated Type-1/2 body
	// as the message-list snippet, so for them that body is delivered as scrubbed
	// clean text (plain part, else HTML reduced to text, filtered to printable
	// multi-language text + emoji). Type 4 (MIME) is always verbatim — never here.
	if pref.scrubBody && pref.typ != bodyTypeMIME {
		full := scrubbedText(raw)
		est = len(full)
		if pref.truncation > 0 && len(full) > pref.truncation {
			full = strings.ToValidUTF8(full[:pref.truncation], "")
			truncated = true
		}
		return bodyTypePlain, full, truncated, est
	}

	var full string
	switch pref.typ {
	case bodyTypeMIME:
		full, typ = string(raw), bodyTypeMIME
	case bodyTypeHTML:
		plain, htm := extractText(raw)
		if htm != "" {
			full, typ = htm, bodyTypeHTML
		} else {
			full, typ = plain, bodyTypePlain
		}
	default: // plain (1) or unset
		plain, htm := extractText(raw)
		switch {
		case plain != "":
			full, typ = plain, bodyTypePlain
		case htm != "":
			full, typ = htm, bodyTypeHTML // only HTML available
		default:
			full, typ = string(raw), bodyTypePlain
		}
	}

	// Every body type is emitted as a WBXML inline string, so coerce to a safe
	// string (NUL-strip + valid UTF-8). MIME (Type 4) is included: Exchange/Z-Push
	// stream it NUL-stripped as a plain string and iOS renders that, whereas
	// emitting it verbatim as OPAQUE leaves iOS showing an empty body. NUL/8-bit
	// bytes are rare in real MIME (headers are ASCII; payloads are base64/QP), so
	// the coercion is effectively lossless for what the device displays.
	full = sanitizeText(full)
	est = len(full)
	if pref.truncation > 0 && len(full) > pref.truncation {
		full = full[:pref.truncation]
		truncated = true
		// Slicing on a byte budget can cut a multi-byte rune; re-validate so the
		// inline string stays well-formed UTF-8.
		full = strings.ToValidUTF8(full, "")
	}
	return typ, full, truncated, est
}

// extractText returns the text/plain and text/html parts of a MIME message.
func extractText(raw []byte) (plain, htmlPart string) {
	mr, err := mail.CreateReader(bytes.NewReader(raw))
	if err != nil && !message.IsUnknownCharset(err) {
		// Completely unparseable. Strip the RFC 2822 header block (everything
		// up to and including the first blank line) so envelope headers —
		// Return-Path, Received, etc. — never surface as preview text.
		body := string(afterFirstBlankLine(raw))
		if looksHTML(body) {
			return "", body
		}
		return body, ""
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break // end of parts
		}
		if err != nil && !message.IsUnknownCharset(err) {
			break // a genuinely malformed part; stop reading
		}
		// An unknown-charset error is non-fatal: the part is still usable (the body
		// just wasn't transcoded), so keep going rather than dropping it and every
		// part after it.
		ih, ok := part.Header.(*mail.InlineHeader)
		if !ok {
			_, _ = io.Copy(io.Discard, part.Body) // attachment
			continue
		}
		ct, _, _ := ih.ContentType()
		b, _ := io.ReadAll(part.Body)
		switch ct {
		case "text/plain":
			if plain == "" {
				plain = string(b)
			}
		case "text/html":
			if htmlPart == "" {
				htmlPart = string(b)
			}
		}
	}
	return plain, htmlPart
}

// scrubbedText extracts a message's human-readable text for a list snippet /
// Preview: the text/plain part if present, otherwise the HTML part reduced to
// text, then HTML-entity-decoded, filtered to printable multi-language text +
// emoji, and whitespace-collapsed.
func scrubbedText(raw []byte) string {
	plain, htmlPart := extractText(raw)
	// Guard against broken mailers that insert a blank line mid-header-block,
	// causing the MIME parser to misclassify subsequent headers as body content.
	// When "plain" starts with recognized RFC 2822 header names, strip the
	// stray header block and re-route HTML content through htmlToText.
	if plain != "" {
		plain = stripMIMEHeaders(plain)
		if looksHTML(plain) {
			htmlPart, plain = plain, ""
		}
	}
	var t string
	if strings.TrimSpace(plain) != "" {
		// Marketing senders stuff HTML entities into the text/plain preheader
		// ("&#8199;&#847;…" padding), so decode entities here too — not just on the
		// HTML path (htmlToText already decodes).
		t = html.UnescapeString(plain)
	} else {
		t = htmlToText(htmlPart)
	}
	return normalizeSpacing(cleanDisplayText(t))
}

// mimeHeaderLineRE matches the first line of a string that looks like a
// stray RFC 2822 envelope or transport header — a signal that a broken mailer
// inserted a blank line mid-header-block and the MIME parser classified the
// remaining headers as body content. Only unambiguous transport names are
// matched; common phrases like "From the desk of" are intentionally excluded.
var mimeHeaderLineRE = regexp.MustCompile(
	`(?i)^(return-path|received|received-spf|from|to|date|subject|message-id|` +
		`x-original-to|x-forwarded-to|delivered-to|` +
		`dkim-signature|arc-seal|arc-message-signature|arc-authentication-results|authentication-results|` +
		`mime-version|content-type|content-transfer-encoding)\s*:`)

// stripMIMEHeaders removes a leading stray RFC 2822 header block from s.
// When s does not start with a recognized header name, it is returned unchanged.
// When s starts with a header name and contains no blank-line separator (e.g. a
// truncated header-only slice), it returns "" so raw headers never leak as body.
func stripMIMEHeaders(s string) string {
	if !mimeHeaderLineRE.MatchString(s) {
		return s
	}
	if i := strings.Index(s, "\r\n\r\n"); i >= 0 {
		return s[i+4:]
	}
	if i := strings.Index(s, "\n\n"); i >= 0 {
		return s[i+2:]
	}
	return ""
}

// hasHeaderBodySep reports whether raw contains an RFC 5322 header/body blank
// line separator (CRLF+CRLF or LF+LF).
func hasHeaderBodySep(raw []byte) bool {
	return bytes.Contains(raw, []byte("\r\n\r\n")) || bytes.Contains(raw, []byte("\n\n"))
}

// afterFirstBlankLine returns the bytes following the first CRLF+CRLF or LF+LF
// in raw — the body of an RFC 2822 message after stripping its header block.
// If no blank line is found and raw starts with a recognized RFC 2822 header,
// nil is returned so raw headers never leak as preview text.
func afterFirstBlankLine(raw []byte) []byte {
	if i := bytes.Index(raw, []byte("\r\n\r\n")); i >= 0 {
		return raw[i+4:]
	}
	if i := bytes.Index(raw, []byte("\n\n")); i >= 0 {
		return raw[i+2:]
	}
	if mimeHeaderLineRE.Match(raw) {
		return nil
	}
	return raw
}

// looksHTML reports whether s appears to be an HTML document (starts with a
// doctype or html tag after trimming whitespace).
func looksHTML(s string) bool {
	t := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(t, "<!doctype") || strings.HasPrefix(t, "<html")
}

// normalizeSpacing collapses whitespace so preview text is dense and readable:
// horizontal whitespace runs → one space, whitespace-only lines (a common
// artifact of stripping HTML table/div structure) → paragraph break, 3+
// consecutive newlines → one blank line.
func normalizeSpacing(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = htmlSpacesRE.ReplaceAllString(s, " ")
	s = htmlBlankLineRE.ReplaceAllString(s, "\n\n")
	s = htmlNewlineRE.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

// Whitespace normalization patterns used by htmlToText and normalizeSpacing.
var (
	htmlSpacesRE    = regexp.MustCompile(`[ \t]+`)
	htmlBlankLineRE = regexp.MustCompile(`\n[ \t]*(\n[ \t]*)+`)
	htmlNewlineRE   = regexp.MustCompile(`\n{3,}`)
)

// skipHTMLNodes is the set of element names whose entire subtrees are discarded
// when converting HTML to text — they carry no user-visible content.
var skipHTMLNodes = map[string]bool{
	"head": true, "style": true, "script": true, "noscript": true,
	"title": true, "template": true, "meta": true, "link": true,
}

// blockHTMLNodes is the set of element names that separate visual paragraphs.
// Opening and closing one of these contributes a newline to the text stream.
var blockHTMLNodes = map[string]bool{
	"p": true, "div": true, "br": true, "hr": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"tr": true, "li": true, "ul": true, "ol": true, "blockquote": true,
	"table": true, "section": true, "article": true, "header": true,
	"footer": true, "aside": true, "main": true, "nav": true, "pre": true,
}

// htmlToText converts an HTML document to readable plaintext using the HTML5
// parser. This is strictly better than regex: HTML is not a regular language,
// so regex on HTML has fundamental failure modes (CSS in <style> blocks leaking
// as preview text, greedy/lazy matching on nested tags, etc.). The parser
// naturally separates <head> from <body> as tree nodes — <style>/<script>
// subtrees are skipped without any pattern matching. The HTML5 error-recovery
// rules handle the malformed markup that marketing emails routinely produce.
func htmlToText(in string) string {
	if in == "" {
		return ""
	}
	doc, err := nethtml.Parse(strings.NewReader(in))
	if err != nil {
		return ""
	}
	// The HTML5 parser always synthesises a <body> node, even for bare fragments
	// and for input that has no explicit <body> tag at all.
	body := htmlFindNode(doc, "body")
	if body == nil {
		body = doc // should not happen; safe fallback: walk the whole tree
	}
	var sb strings.Builder
	sb.Grow(len(in) / 4)
	htmlWalkText(body, &sb)
	out := sb.String()
	out = htmlSpacesRE.ReplaceAllString(out, " ")
	out = htmlBlankLineRE.ReplaceAllString(out, "\n\n")
	out = htmlNewlineRE.ReplaceAllString(out, "\n\n")
	return strings.TrimSpace(out)
}

// htmlFindNode returns the first element node with the given tag name (depth-first).
func htmlFindNode(n *nethtml.Node, tag string) *nethtml.Node {
	if n.Type == nethtml.ElementNode && n.Data == tag {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := htmlFindNode(c, tag); found != nil {
			return found
		}
	}
	return nil
}

// htmlWalkText appends the human-visible text from n and its subtree to sb.
// Subtrees rooted at elements in skipHTMLNodes are dropped entirely. Block
// elements contribute a newline. Elements with an inline display:none are
// silently skipped (the preheader padding trick used by marketing mailers).
func htmlWalkText(n *nethtml.Node, sb *strings.Builder) {
	switch n.Type {
	case nethtml.TextNode:
		sb.WriteString(n.Data)
		return
	case nethtml.ElementNode:
		if skipHTMLNodes[n.Data] {
			return
		}
		if htmlAttrHas(n, "style", "display:none") {
			return
		}
		if blockHTMLNodes[n.Data] {
			sb.WriteByte('\n')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			htmlWalkText(c, sb)
		}
		if blockHTMLNodes[n.Data] {
			sb.WriteByte('\n')
		}
		return
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		htmlWalkText(c, sb)
	}
}

// htmlAttrHas reports whether element n has an attribute with the given key
// whose value (lowercased, spaces removed) contains sub. Used to detect
// inline display:none without a CSS engine.
func htmlAttrHas(n *nethtml.Node, key, sub string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			v := strings.ReplaceAll(strings.ToLower(a.Val), " ", "")
			return strings.Contains(v, sub)
		}
	}
	return false
}

// cleanDisplayText keeps human-readable content of ANY language — letters, marks
// (combining accents/diacritics, essential to Arabic/Indic/Thai/…), numbers,
// punctuation, symbols, and emoji — and drops control/format characters,
// undecodable bytes, and other non-printables. Snippet/preview text ONLY; the
// full body is delivered verbatim.
func cleanDisplayText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == utf8.RuneError: // invalid byte sequence (and stray U+FFFD) → drop
			continue
		case r == '\n' || r == '\t':
			b.WriteRune(r)
		case r == '\u200d': // ZERO WIDTH JOINER (U+200D) — holds emoji sequences together
			b.WriteRune(r)
		case isInvisibleJunk(r): // zero-width / invisible spam padding -> drop
			continue
		case unicode.IsSpace(r): // nbsp, em-space, \r, … → one plain space
			b.WriteByte(' ')
		case unicode.IsPrint(r): // categories L, M, N, P, S (all scripts + emoji)
			b.WriteRune(r)
		default: // Cc, Cf, Cs, Co, Cn → drop
		}
	}
	return b.String()
}

// isInvisibleJunk reports whether r is a zero-width / invisible character that
// spam and marketing mail use as preheader padding. Most are format chars (Cf)
// that cleanDisplayText drops anyway; the ones here also cover invisibles in
// printable categories (e.g. the combining grapheme joiner is a Mark) that would
// otherwise survive. ZWJ (U+200D) is intentionally NOT here — it holds emoji
// sequences together and is kept earlier in cleanDisplayText.
func isInvisibleJunk(r rune) bool {
	switch r {
	case '\u200b', // ZERO WIDTH SPACE
		'\u200c', // ZERO WIDTH NON-JOINER
		'\u2060', // WORD JOINER
		'\u00ad', // SOFT HYPHEN
		'\u034f', // COMBINING GRAPHEME JOINER
		'\u180e', // MONGOLIAN VOWEL SEPARATOR
		'\u2061', // FUNCTION APPLICATION
		'\u2062', // INVISIBLE TIMES
		'\u2063', // INVISIBLE SEPARATOR
		'\u2064', // INVISIBLE PLUS
		'\ufeff': // ZERO WIDTH NO-BREAK SPACE / BOM
		return true
	}
	return false
}

// truncateRunes returns the first n runes of s (UTF-8 safe). n <= 0 → "".
func truncateRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

// isAppleDevice reports whether the EAS DeviceType identifies an iOS client.
// iOS does not request a <Preview>, so for these devices the truncated Type-1/2
// list body is scrubbed to clean text directly.
func isAppleDevice(deviceType string) bool {
	switch strings.ToLower(deviceType) {
	case "iphone", "ipad", "ipod":
		return true
	}
	return false
}

func formatAddrList(addrs []goimap.Address) string {
	parts := make([]string, 0, len(addrs))
	for _, a := range addrs {
		if a.Mailbox == "" || a.Host == "" {
			continue
		}
		email := a.Mailbox + "@" + a.Host
		if a.Name != "" {
			parts = append(parts, a.Name+" <"+email+">")
		} else {
			parts = append(parts, email)
		}
	}
	return strings.Join(parts, ", ")
}

func displayNames(addrs []goimap.Address) string {
	parts := make([]string, 0, len(addrs))
	for _, a := range addrs {
		if a.Name != "" {
			parts = append(parts, a.Name)
		} else if a.Mailbox != "" && a.Host != "" {
			parts = append(parts, a.Mailbox+"@"+a.Host)
		}
	}
	return strings.Join(parts, ", ")
}

func appendIf(parent *wbxml.Element, tag wbxml.Tag, value string) {
	if value != "" {
		parent.Append(wbxml.Text(tag, value))
	}
}

func boolBit(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// sanitizeText drops NUL and coerces invalid UTF-8 so the text is safe as a
// WBXML inline string.
func sanitizeText(s string) string {
	s = strings.ToValidUTF8(s, "�")
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	return s
}
