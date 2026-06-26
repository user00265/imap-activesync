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
		return string(raw), "" // not parseable as MIME; treat whole thing as text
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

// normalizeSpacing collapses runs of spaces/tabs to one space and 3+ newlines to
// a blank line, and trims — so decoded preheader padding doesn't leave long gaps.
func normalizeSpacing(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = htmlSpacesRE.ReplaceAllString(s, " ")
	s = htmlNewlineRE.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

// HTML→text scrubbing patterns, compiled once. (Improves on Z-Push's
// Utils::ConvertHtmlToText, which only drops <style> and strip_tags().)
var (
	htmlBodyRE     = regexp.MustCompile(`(?is)<body[^>]*>(.*?)</body>`)
	htmlScriptRE   = regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`)
	htmlStyleRE    = regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`)
	htmlNoScriptRE = regexp.MustCompile(`(?is)<noscript[^>]*>.*?</noscript>`)
	htmlHeadRE     = regexp.MustCompile(`(?is)<head[^>]*>.*?</head>`)
	htmlCommentRE  = regexp.MustCompile(`(?is)<!--.*?-->`)
	htmlBlockTagRE = regexp.MustCompile(`(?i)<(?:br|/p|/div|/li|/tr|/h[1-6])\s*/?>`)
	htmlSpacesRE   = regexp.MustCompile(`[ \t]+`)
	htmlNewlineRE  = regexp.MustCompile(`\n{3,}`)
)

// htmlToText converts an HTML body to readable plaintext: narrow to <body>, drop
// <script>/<style>/<noscript>/<head> and comments (so embedded CSS never shows
// up as preview text), promote block tags to newlines, strip remaining tags,
// decode entities, and normalize whitespace.
func htmlToText(in string) string {
	b := []byte(in)
	if m := htmlBodyRE.FindSubmatch(b); m != nil {
		b = m[1]
	} else {
		b = htmlHeadRE.ReplaceAll(b, nil)
	}
	b = htmlScriptRE.ReplaceAll(b, nil)
	b = htmlStyleRE.ReplaceAll(b, nil)
	b = htmlNoScriptRE.ReplaceAll(b, nil)
	b = htmlCommentRE.ReplaceAll(b, nil)
	b = htmlBlockTagRE.ReplaceAll(b, []byte("\n"))

	var sb strings.Builder
	sb.Grow(len(b))
	inTag := false
	for _, c := range b {
		switch {
		case c == '<':
			inTag = true
		case c == '>':
			inTag = false
		case !inTag:
			sb.WriteByte(c)
		}
	}
	out := html.UnescapeString(sb.String())
	out = strings.ReplaceAll(out, "\r\n", "\n")
	out = strings.ReplaceAll(out, "\r", "\n")
	out = htmlSpacesRE.ReplaceAllString(out, " ")
	out = htmlNewlineRE.ReplaceAllString(out, "\n\n")
	return strings.TrimSpace(out)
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
