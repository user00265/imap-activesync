// Package wire implements the EAS HTTP transport envelope defined by
// [MS-ASHTTP]: the OPTIONS discovery response, the POST request query (both the
// plain-text and base64-encoded forms), the command-code table, and the
// content-type/header constants. It parses the request *envelope* only; the
// WBXML body is handled by package wbxml.
package wire

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Content types and headers ([MS-ASHTTP] 2.2.1.1.2 / 2.2.2.1.2).
const (
	ContentTypeWBXML = "application/vnd.ms-sync.wbxml"

	HeaderProtocolVersion  = "MS-ASProtocolVersion"
	HeaderProtocolVersions = "MS-ASProtocolVersions"
	HeaderProtocolCommands = "MS-ASProtocolCommands"
	HeaderServerActiveSync = "MS-Server-ActiveSync"
	HeaderPolicyKey        = "X-MS-PolicyKey"
	HeaderAcceptMultiPart  = "MS-ASAcceptMultiPart"
)

// Version161 is the only EAS protocol version this daemon serves (first pass).
const Version161 = "16.1"

// IsSupportedVersion reports whether v is a protocol version this server speaks.
func IsSupportedVersion(v string) bool {
	for _, s := range SupportedVersions {
		if s == v {
			return true
		}
	}
	return false
}

// SupportedVersionsValue is the comma-joined MS-ASProtocolVersions header value.
func SupportedVersionsValue() string { return strings.Join(SupportedVersions, ",") }

// SupportedCommandsValue is the comma-joined MS-ASProtocolCommands header value.
func SupportedCommandsValue() string { return strings.Join(SupportedCommands, ",") }

// SupportedVersions is advertised in OPTIONS and in re-init POST responses.
// First pass: 16.1 only, by design.
var SupportedVersions = []string{Version161}

// SupportedCommands is advertised in OPTIONS. It lists the commands the daemon
// actually handles; extend it as handlers land (advertising an unimplemented
// command would invite requests we can't serve).
var SupportedCommands = []string{
	"Provision",
	"FolderSync",
	"FolderCreate",
	"FolderDelete",
	"FolderUpdate",
	"Sync",
	"GetItemEstimate",
	"Ping",
	"ItemOperations",
	"SendMail",
	"SmartForward",
	"SmartReply",
	"MoveItems",
	"MeetingResponse",
	"Settings",
	"Search",
	"Find",
	"ResolveRecipients",
}

// WriteOptions writes the [MS-ASHTTP] OPTIONS discovery response headers
// (section 3.2.5.2: the response MUST carry MS-ASProtocolVersions and
// MS-ASProtocolCommands). serverVersion is the MS-Server-ActiveSync value.
func WriteOptions(w http.ResponseWriter, serverVersion string) {
	h := w.Header()
	h.Set(HeaderProtocolVersions, strings.Join(SupportedVersions, ","))
	h.Set(HeaderProtocolCommands, strings.Join(SupportedCommands, ","))
	h.Set(HeaderServerActiveSync, serverVersion)
	h.Set("Public", "OPTIONS,POST")
	h.Set("Allow", "OPTIONS,POST")
	w.WriteHeader(http.StatusOK)
}

// commandCodes maps each EAS command name to the numeric code used in the
// base64-encoded query value ([MS-ASHTTP] 2.2.1.1.1.1.2). Codes 5–8 are
// unassigned.
var commandCodes = map[string]byte{
	"Sync":              0,
	"SendMail":          1,
	"SmartForward":      2,
	"SmartReply":        3,
	"GetAttachment":     4,
	"FolderSync":        9,
	"FolderCreate":      10,
	"FolderDelete":      11,
	"FolderUpdate":      12,
	"MoveItems":         13,
	"GetItemEstimate":   14,
	"MeetingResponse":   15,
	"Search":            16,
	"Settings":          17,
	"Ping":              18,
	"ItemOperations":    19,
	"Provision":         20,
	"ResolveRecipients": 21,
	"ValidateCert":      22,
	"Find":              23,
}

var codeCommands = func() map[byte]string {
	m := make(map[byte]string, len(commandCodes))
	for name, code := range commandCodes {
		m[code] = name
	}
	return m
}()

// protocolVersionByte maps the base64 query's 1-byte version field to the
// dotted version string ([MS-ASHTTP] 2.2.1.1.1.1).
var protocolVersionByte = map[byte]string{
	161: "16.1",
	160: "16.0",
	141: "14.1",
	140: "14.0",
	121: "12.1",
	120: "12.0",
}

// Base64 command-parameter tags ([MS-ASHTTP] 2.2.1.1.1.1.3).
const (
	paramAttachmentName = 0
	paramCollectionID   = 1
	paramItemID         = 3
	paramLongID         = 4
	paramOccurrence     = 6
	paramOptions        = 7
	paramUser           = 8
)

var paramNames = map[byte]string{
	paramAttachmentName: "AttachmentName",
	paramCollectionID:   "CollectionId",
	paramItemID:         "ItemId",
	paramLongID:         "LongId",
	paramOccurrence:     "Occurrence",
	paramUser:           "User",
}

// Options bitmask flags carried by the base64 Options parameter
// ([MS-ASHTTP] 2.2.1.1.1.1.3).
const (
	optSaveInSent      = 0x01
	optAcceptMultiPart = 0x02
)

// Request is the decoded EAS request envelope (transport metadata, not body).
type Request struct {
	Command         string
	CommandCode     byte
	ProtocolVersion string
	User            string
	DeviceID        string
	DeviceType      string
	PolicyKey       uint32
	HasPolicyKey    bool
	Locale          uint16
	SaveInSent      bool
	AcceptMultiPart bool
	Params          map[string]string
}

// CommandCode returns the numeric command code for a command name, and whether
// it is known.
func CommandCode(name string) (byte, bool) {
	c, ok := commandCodes[name]
	return c, ok
}

// ParseRequest decodes the EAS POST request envelope from the URL query and
// headers ([MS-ASHTTP] 2.2.1.1.1). It accepts both the plain-text and the
// base64-encoded query forms.
func ParseRequest(r *http.Request) (*Request, error) {
	raw := r.URL.RawQuery
	if raw == "" {
		return nil, errors.New("wire: missing query string")
	}
	// The plain form carries a "Cmd" query parameter; the base64 form is a single
	// opaque token ([MS-ASHTTP] 2.2.1.1.1.1 vs 2.2.1.1.2). Discriminate
	// structurally — parse for the Cmd key — rather than substring-matching
	// "cmd=", which can misfire on a base64 payload that happens to contain it.
	var req *Request
	var err error
	if values, perr := url.ParseQuery(raw); perr == nil && values.Has("Cmd") {
		req, err = parsePlain(raw, r.Header)
	} else {
		req, err = parseBase64(raw)
	}
	if err != nil {
		return nil, err
	}
	if err := validateIdentifiers(req); err != nil {
		return nil, err
	}
	return req, nil
}

// validateIdentifiers rejects request identifiers carrying control characters.
// DeviceID (and the account derived from User) become components of NUL-joined
// bbolt keys; a crafted NUL could otherwise forge a key aliasing another
// account's state (a tenant-isolation bypass). Control characters are never
// valid in these fields.
func validateIdentifiers(req *Request) error {
	for _, f := range []struct{ name, val string }{
		{"DeviceId", req.DeviceID},
		{"DeviceType", req.DeviceType},
		{"User", req.User},
	} {
		if i := strings.IndexFunc(f.val, isControlChar); i >= 0 {
			return fmt.Errorf("wire: %s contains a forbidden control character at offset %d", f.name, i)
		}
	}
	// Query params (CollectionId/ItemId/LongId/AttachmentName/Occurrence) are
	// equally untrusted and can reach NUL-joined store keys — validate them too.
	for name, val := range req.Params {
		if i := strings.IndexFunc(val, isControlChar); i >= 0 {
			return fmt.Errorf("wire: param %s contains a forbidden control character at offset %d", name, i)
		}
	}
	return nil
}

// isControlChar reports whether r is a C0 control, DEL, or NUL — none of which
// belong in an EAS identifier.
func isControlChar(r rune) bool { return r < 0x20 || r == 0x7f }

func parsePlain(raw string, hdr http.Header) (*Request, error) {
	values, err := url.ParseQuery(raw)
	if err != nil {
		return nil, fmt.Errorf("wire: parse query: %w", err)
	}
	cmd := values.Get("Cmd")
	code, ok := commandCodes[cmd]
	if !ok {
		return nil, fmt.Errorf("wire: unknown command %q", cmd)
	}
	req := &Request{
		Command:         cmd,
		CommandCode:     code,
		ProtocolVersion: hdr.Get(HeaderProtocolVersion),
		User:            values.Get("User"),
		DeviceID:        values.Get("DeviceId"),
		DeviceType:      values.Get("DeviceType"),
		Params:          map[string]string{},
	}
	for _, key := range []string{"AttachmentName", "CollectionId", "ItemId", "LongId", "Occurrence"} {
		if v := values.Get(key); v != "" {
			req.Params[key] = v
		}
	}
	if v := strings.ToUpper(values.Get("SaveInSent")); v == "T" {
		req.SaveInSent = true
	}
	if pk := hdr.Get(HeaderPolicyKey); pk != "" {
		n, err := strconv.ParseUint(pk, 10, 32)
		if err != nil {
			return nil, fmt.Errorf("wire: invalid %s header: %w", HeaderPolicyKey, err)
		}
		req.PolicyKey = uint32(n)
		req.HasPolicyKey = true
	}
	return req, nil
}

func parseBase64(raw string) (*Request, error) {
	data, err := decodeBase64(raw)
	if err != nil {
		return nil, fmt.Errorf("wire: base64 query: %w", err)
	}
	p := &byteReader{b: data}

	verByte, err := p.u8()
	if err != nil {
		return nil, err
	}
	version, ok := protocolVersionByte[verByte]
	if !ok {
		return nil, fmt.Errorf("wire: unknown protocol version byte %d", verByte)
	}
	code, err := p.u8()
	if err != nil {
		return nil, err
	}
	cmd, ok := codeCommands[code]
	if !ok {
		return nil, fmt.Errorf("wire: unknown command code %d", code)
	}
	locale, err := p.u16()
	if err != nil {
		return nil, err
	}
	devID, err := p.lenPrefixed()
	if err != nil {
		return nil, fmt.Errorf("wire: device id: %w", err)
	}
	if len(devID) == 0 {
		return nil, errors.New("wire: empty device id")
	}

	req := &Request{
		Command:         cmd,
		CommandCode:     code,
		ProtocolVersion: version,
		DeviceID:        string(devID),
		Locale:          locale,
		Params:          map[string]string{},
	}

	pkLen, err := p.u8()
	if err != nil {
		return nil, err
	}
	switch pkLen {
	case 0:
		// No policy key present.
	case 4:
		pk, err := p.u32()
		if err != nil {
			return nil, err
		}
		req.PolicyKey = pk
		req.HasPolicyKey = true
	default:
		return nil, fmt.Errorf("wire: invalid policy key length %d", pkLen)
	}

	devType, err := p.lenPrefixed()
	if err != nil {
		return nil, fmt.Errorf("wire: device type: %w", err)
	}
	req.DeviceType = string(devType)

	// Remaining bytes are zero or more encoded command parameters.
	for p.remaining() > 0 {
		tag, err := p.u8()
		if err != nil {
			return nil, err
		}
		val, err := p.lenPrefixed()
		if err != nil {
			return nil, fmt.Errorf("wire: param 0x%02X: %w", tag, err)
		}
		applyParam(req, tag, val)
	}
	return req, nil
}

func applyParam(req *Request, tag byte, val []byte) {
	switch tag {
	case paramOptions:
		if len(val) == 1 {
			req.SaveInSent = val[0]&optSaveInSent != 0
			req.AcceptMultiPart = val[0]&optAcceptMultiPart != 0
		}
	case paramUser:
		req.User = string(val)
	default:
		if name, ok := paramNames[tag]; ok {
			req.Params[name] = string(val)
		}
	}
}

func decodeBase64(s string) ([]byte, error) {
	// The query value is base64 per [RFC2045]; tolerate missing padding.
	if data, err := base64.StdEncoding.DecodeString(s); err == nil {
		return data, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}

// byteReader is a bounds-checked sequential reader over the base64 payload.
type byteReader struct {
	b   []byte
	pos int
}

func (r *byteReader) remaining() int { return len(r.b) - r.pos }

func (r *byteReader) u8() (byte, error) {
	if r.pos >= len(r.b) {
		return 0, errors.New("wire: unexpected end of query")
	}
	v := r.b[r.pos]
	r.pos++
	return v, nil
}

func (r *byteReader) u16() (uint16, error) {
	hi, err := r.u8()
	if err != nil {
		return 0, err
	}
	lo, err := r.u8()
	if err != nil {
		return 0, err
	}
	return uint16(hi)<<8 | uint16(lo), nil
}

func (r *byteReader) u32() (uint32, error) {
	var v uint32
	for range 4 {
		b, err := r.u8()
		if err != nil {
			return 0, err
		}
		v = v<<8 | uint32(b)
	}
	return v, nil
}

func (r *byteReader) lenPrefixed() ([]byte, error) {
	n, err := r.u8()
	if err != nil {
		return nil, err
	}
	if r.pos+int(n) > len(r.b) {
		return nil, errors.New("wire: truncated length-prefixed field")
	}
	v := r.b[r.pos : r.pos+int(n)]
	r.pos += int(n)
	return v, nil
}
