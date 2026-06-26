// Spec-derived tests for the EAS HTTP transport envelope (package wire).
//
// SPEC AUTHORITY: docs/Exchange_ActiveSync_Documentation/[MS-ASHTTP].pdf
// (v20250520). Every spec claim below carries the verbatim quote and the PDF
// page it was verified on. Section numbers are taken from the document body,
// not recalled from memory.
//
// Red/blue mentality: well-formed requests must parse to the exact Request
// fields the spec prescribes; malformed requests must be rejected with an
// error (never mis-parsed, never panic).
package wire_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"imap-activesync/internal/eas/wire"
)

// newPOST builds a POST *http.Request whose URL carries the given raw query.
// The path is the ActiveSync virtual directory from [MS-ASHTTP] 2.2.1.1.1
// (page 12): "/<ActiveSync virtual directory name>?<query value>".
func newPOST(t *testing.T, rawQuery string) *http.Request {
	t.Helper()
	u := &url.URL{Scheme: "https", Host: "contoso.com", Path: "/Microsoft-Server-ActiveSync", RawQuery: rawQuery}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, u.String(), nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	return req
}

// ---------------------------------------------------------------------------
// GOOD DATA: plain-text query value ([MS-ASHTTP] 2.2.1.1.1.2, pages 16-17)
// ---------------------------------------------------------------------------

// TestParsePlain_SpecExample parses the verbatim plain-text example from the
// spec.
//
// [MS-ASHTTP] 2.2.1.1.1 (page 13):
//
//	"POST /Microsoft-Server-
//	 ActiveSync?Cmd=Sync&User=rmjones&DeviceId=v140Device&DeviceType=SmartPhone HTTP/1.1"
//
// The plain-text ABNF ([MS-ASHTTP] 2.2.1.1.1.2, page 16):
//
//	"plain-text-query = command-spec '&' user-spec '&' device-id-spec '&'
//	 device-type-spec *('&' parameter-spec)"
//	"command-spec = \"Cmd=\" command-name"
//	"user-spec = \"User=\" user-name"
//	"device-id-spec = \"DeviceId=\" device-id"
//	"device-type-spec = \"DeviceType=\" device-type"
func TestParsePlain_SpecExample(t *testing.T) {
	req := newPOST(t, "Cmd=Sync&User=rmjones&DeviceId=v140Device&DeviceType=SmartPhone")
	req.Header.Set(wire.HeaderProtocolVersion, "14.0")

	got, err := wire.ParseRequest(req)
	if err != nil {
		t.Fatalf("ParseRequest: %v", err)
	}
	if got.Command != "Sync" {
		t.Errorf("Command = %q, want %q", got.Command, "Sync")
	}
	// Code 0 = Sync, per the command-codes table ([MS-ASHTTP] 2.2.1.1.1.1.2, page 15).
	if got.CommandCode != 0 {
		t.Errorf("CommandCode = %d, want 0 (Sync)", got.CommandCode)
	}
	if got.User != "rmjones" {
		t.Errorf("User = %q, want %q", got.User, "rmjones")
	}
	if got.DeviceID != "v140Device" {
		t.Errorf("DeviceID = %q, want %q", got.DeviceID, "v140Device")
	}
	if got.DeviceType != "SmartPhone" {
		t.Errorf("DeviceType = %q, want %q", got.DeviceType, "SmartPhone")
	}
	// MS-ASProtocolVersion header is the version the client declares
	// ([MS-ASHTTP] 2.2.1.1.2.6, summarized page 18 "Required" table).
	if got.ProtocolVersion != "14.0" {
		t.Errorf("ProtocolVersion = %q, want %q", got.ProtocolVersion, "14.0")
	}
}

// TestParsePlain_CommandSpecificParams checks the command-specific URI
// parameters carry through.
//
// [MS-ASHTTP] 2.2.1.1.1.2.5 (page 17): the AttachmentName, CollectionId,
// ItemId, LongId, and Occurrence parameters are "specified by the
// parameter-spec ABNF rule portion of the plain text query value." The
// SaveInSent parameter (same table): "Set this parameter to T to instruct the
// server to save the Message object in the user's Sent Items folder; otherwise,
// set the parameter to F."
func TestParsePlain_CommandSpecificParams(t *testing.T) {
	raw := "Cmd=SmartReply&User=u&DeviceId=dev1&DeviceType=SP" +
		"&CollectionId=7&ItemId=42&LongId=L99&Occurrence=O1&SaveInSent=T"
	got, err := wire.ParseRequest(newPOST(t, raw))
	if err != nil {
		t.Fatalf("ParseRequest: %v", err)
	}
	wantParams := map[string]string{
		"CollectionId": "7",
		"ItemId":       "42",
		"LongId":       "L99",
		"Occurrence":   "O1",
	}
	for k, want := range wantParams {
		if got.Params[k] != want {
			t.Errorf("Params[%q] = %q, want %q", k, got.Params[k], want)
		}
	}
	if !got.SaveInSent {
		t.Errorf("SaveInSent = false, want true for SaveInSent=T")
	}
}

// TestParsePlain_SaveInSentDefaultFalse: spec says SaveInSent is F by default.
//
// [MS-ASHTTP] 2.2.1.1.1.2.5 (page 17): "The SaveInSent parameter is set to F by
// default."
func TestParsePlain_SaveInSentDefaultFalse(t *testing.T) {
	got, err := wire.ParseRequest(newPOST(t, "Cmd=SendMail&User=u&DeviceId=d&DeviceType=SP"))
	if err != nil {
		t.Fatalf("ParseRequest: %v", err)
	}
	if got.SaveInSent {
		t.Errorf("SaveInSent = true, want false by default (no SaveInSent param)")
	}
	// SaveInSent=F must also yield false.
	got, err = wire.ParseRequest(newPOST(t, "Cmd=SendMail&User=u&DeviceId=d&DeviceType=SP&SaveInSent=F"))
	if err != nil {
		t.Fatalf("ParseRequest: %v", err)
	}
	if got.SaveInSent {
		t.Errorf("SaveInSent = true for SaveInSent=F, want false")
	}
}

// TestParsePlain_PolicyKeyHeader: X-MS-PolicyKey is read from the request
// header in the plain-text form.
//
// [MS-ASHTTP] 2.2.1.1.2.8 / table on page 18: the "X-MS-PolicyKey" header
// "Specifies the policy key assigned by the server to the client." Example
// value from 4.4 SendMail (page 34): "X-MS-PolicyKey: 2034202722".
func TestParsePlain_PolicyKeyHeader(t *testing.T) {
	req := newPOST(t, "Cmd=Sync&User=u&DeviceId=d&DeviceType=SP")
	req.Header.Set(wire.HeaderPolicyKey, "2034202722")
	got, err := wire.ParseRequest(req)
	if err != nil {
		t.Fatalf("ParseRequest: %v", err)
	}
	if !got.HasPolicyKey || got.PolicyKey != 2034202722 {
		t.Errorf("PolicyKey = %d (has=%v), want 2034202722 (has=true)", got.PolicyKey, got.HasPolicyKey)
	}
}

// ---------------------------------------------------------------------------
// GOOD DATA: base64-encoded query value ([MS-ASHTTP] 2.2.1.1.1.1, pages 13-14)
// ---------------------------------------------------------------------------

// specBase64Example is the verbatim base64 query value from [MS-ASHTTP]
// 2.2.1.1.1 / 2.2.1.1.1.1 (page 13):
//
//	"POST /Microsoft-Server-ActiveSync?jAAJBAp2MTQwRGV2aWNlAApTbWFydFBob25l HTTP/1.1"
//
// The spec states (page 13) this is EQUIVALENT to the plain-text example
// "Cmd=Sync&User=rmjones&DeviceId=v140Device&DeviceType=SmartPhone" with
// MS-ASProtocolVersion: 14.0 — "The following two examples are equivalent."
const specBase64Example = "jAAJBAp2MTQwRGV2aWNlAApTbWFydFBob25l"

// TestParseBase64_SpecExample decodes the spec's own worked base64 example and
// asserts it lands on the same envelope fields the layout prescribes.
//
// Byte-sequence layout ([MS-ASHTTP] 2.2.1.1.1.1, pages 13-14):
//
//	"Protocol version (1 byte): ... This value SHOULD be 141, 160 or 161.
//	 This value MAY be 140 or 121."
//	"Command code (1 byte): An integer that specifies the command"
//	"Locale (2 bytes): An integer that specifies the locale"
//	"Device ID length (1 byte): ... This value MUST be greater than 0."
//	"Device ID (variable): ... The length of this field is specified by the
//	 Device ID length field."
//	"Policy key length (1 byte): ... The only valid values are 0 or 4."
//	"Device type length (1 byte): ..."
//	"Device type (variable): ..."
//
// The decoded bytes of jAA... are: 140,0, locale 0x0904, len=10
// "v140Device", pkLen=0, len=10 "SmartPhone". So version byte 140 -> "14.0"
// and command code 0 -> Sync.
func TestParseBase64_SpecExample(t *testing.T) {
	// Guard: the example must be the layout we think it is. This is not a
	// tautology against production code; it pins the test vector to the raw
	// decode independent of ParseRequest.
	raw, err := base64.StdEncoding.DecodeString(specBase64Example)
	if err != nil {
		t.Fatalf("decode spec example: %v", err)
	}
	if raw[0] != 140 || raw[1] != 0 {
		t.Fatalf("spec example header bytes = %d,%d; want 140,0", raw[0], raw[1])
	}

	got, err := wire.ParseRequest(newPOST(t, specBase64Example))
	if err != nil {
		t.Fatalf("ParseRequest(base64): %v", err)
	}
	if got.Command != "Sync" || got.CommandCode != 0 {
		t.Errorf("Command/Code = %q/%d, want Sync/0", got.Command, got.CommandCode)
	}
	if got.ProtocolVersion != "14.0" {
		t.Errorf("ProtocolVersion = %q, want 14.0 (version byte 140)", got.ProtocolVersion)
	}
	if got.DeviceID != "v140Device" {
		t.Errorf("DeviceID = %q, want v140Device", got.DeviceID)
	}
	if got.DeviceType != "SmartPhone" {
		t.Errorf("DeviceType = %q, want SmartPhone", got.DeviceType)
	}
	// Locale bytes in the example are 0x09,0x04 -> 0x0904 big-endian
	// ([MS-ASHTTP] 2.2.1.1.1.1 page 14: "Locale (2 bytes)"). The value is
	// preserved verbatim; its [MS-LCID] meaning is out of scope for the wire layer.
	if got.Locale != 0x0904 {
		t.Errorf("Locale = %#04x, want 0x0904", got.Locale)
	}
	if got.HasPolicyKey {
		t.Errorf("HasPolicyKey = true, want false (policy key length 0)")
	}
}

// b64Builder assembles a [MS-ASHTTP] 2.2.1.1.1.1 byte sequence and returns the
// base64 query value. It is a constructive helper, not a parser; it exists so
// the base64 good-data tests are not just re-runs of the single spec vector.
type b64Builder struct{ buf []byte }

func (b *b64Builder) u8(v byte) { b.buf = append(b.buf, v) }
func (b *b64Builder) u16(v uint16) {
	b.buf = append(b.buf, byte(v>>8&0xff), byte(v&0xff))
}
func (b *b64Builder) u32(v uint32) {
	b.buf = append(b.buf, byte(v>>24&0xff), byte(v>>16&0xff), byte(v>>8&0xff), byte(v&0xff))
}

// lenStr writes a 1-byte length prefix followed by the string bytes, matching
// the "Device ID length"/"Device ID" and Encoded Parameter Length/Value layout
// ([MS-ASHTTP] 2.2.1.1.1.1 page 14 and 2.2.1.1.1.1.1 page 14). Test inputs are
// short, so the length always fits in one byte.
func (b *b64Builder) lenStr(s string) {
	b.buf = append(b.buf, byte(len(s)&0xff))
	b.buf = append(b.buf, s...)
}

func (b *b64Builder) encode() string { return base64.StdEncoding.EncodeToString(b.buf) }

// TestParseBase64_EquivalentToPlain builds a base64 query and a plain-text
// query that the spec deems equivalent, and asserts ParseRequest produces
// matching envelope fields.
//
// [MS-ASHTTP] 2.2.1.1.1 (page 13): "Either format can be used with protocol
// versions 12.1, 14.0, 14.1, 16.0, and 16.1." This is the round-trip proof
// that the two encodings denote the same request.
func TestParseBase64_EquivalentToPlain(t *testing.T) {
	var b b64Builder
	b.u8(161)   // Protocol version 161 -> "16.1"
	b.u8(9)     // Command code 9 -> FolderSync (page 15)
	b.u16(1033) // Locale 0x0409 (en-US per [MS-LCID]); value preserved verbatim
	b.lenStr("AndroidPhone12")
	b.u8(0) // Policy key length 0 -> absent
	b.lenStr("Android")
	// User parameter: Tag 8 ([MS-ASHTTP] 2.2.1.1.1.1.3, page 16: "8  User").
	b.u8(8)
	b.lenStr("alice")

	got, err := wire.ParseRequest(newPOST(t, b.encode()))
	if err != nil {
		t.Fatalf("ParseRequest(base64): %v", err)
	}

	// The equivalent plain-text form.
	plain, err := wire.ParseRequest(newPOST(t, "Cmd=FolderSync&User=alice&DeviceId=AndroidPhone12&DeviceType=Android"))
	if err != nil {
		t.Fatalf("ParseRequest(plain): %v", err)
	}

	if got.Command != plain.Command || got.Command != "FolderSync" {
		t.Errorf("Command base64=%q plain=%q, want FolderSync", got.Command, plain.Command)
	}
	if got.CommandCode != plain.CommandCode || got.CommandCode != 9 {
		t.Errorf("CommandCode base64=%d plain=%d, want 9", got.CommandCode, plain.CommandCode)
	}
	if got.User != plain.User || got.User != "alice" {
		t.Errorf("User base64=%q plain=%q, want alice", got.User, plain.User)
	}
	if got.DeviceID != plain.DeviceID || got.DeviceID != "AndroidPhone12" {
		t.Errorf("DeviceID base64=%q plain=%q, want AndroidPhone12", got.DeviceID, plain.DeviceID)
	}
	if got.DeviceType != plain.DeviceType || got.DeviceType != "Android" {
		t.Errorf("DeviceType base64=%q plain=%q, want Android", got.DeviceType, plain.DeviceType)
	}
	if got.ProtocolVersion != "16.1" {
		t.Errorf("ProtocolVersion = %q, want 16.1 (version byte 161)", got.ProtocolVersion)
	}
}

// TestParseBase64_PolicyKeyAndOptions exercises the optional 4-byte policy key
// and the Options bitmask parameter.
//
// [MS-ASHTTP] 2.2.1.1.1.1 (page 14): "Policy key length (1 byte): ... The only
// valid values are 0 or 4." and "Policy key (4 bytes, optional): An unsigned
// integer".
//
// Options flags ([MS-ASHTTP] 2.2.1.1.1.1.3, page 16): "SaveInSent 0x01",
// "AcceptMultiPart 0x02". The Options parameter is Tag 7 (page 16: "7 Options").
func TestParseBase64_PolicyKeyAndOptions(t *testing.T) {
	var b b64Builder
	b.u8(161)
	b.u8(1) // SendMail (code 1, page 15)
	b.u16(0)
	b.lenStr("dev")
	b.u8(4)           // policy key length 4
	b.u32(0x793F7862) // 2034202722 from the SendMail example, page 34
	b.lenStr("SP")
	b.u8(7) // Options parameter
	b.u8(1) // length
	b.u8(wire01SaveInSent | wire01AcceptMultiPart)

	got, err := wire.ParseRequest(newPOST(t, b.encode()))
	if err != nil {
		t.Fatalf("ParseRequest(base64): %v", err)
	}
	if !got.HasPolicyKey || got.PolicyKey != 2034202722 {
		t.Errorf("PolicyKey = %d (has=%v), want 2034202722 (has=true)", got.PolicyKey, got.HasPolicyKey)
	}
	if !got.SaveInSent {
		t.Errorf("SaveInSent = false, want true (Options bit 0x01)")
	}
	if !got.AcceptMultiPart {
		t.Errorf("AcceptMultiPart = false, want true (Options bit 0x02)")
	}
}

// TestParseBase64_NamedParamsViaTags exercises the tag->name parameter mapping
// for the non-Options, non-User parameters.
//
// [MS-ASHTTP] 2.2.1.1.1.1.3 (page 16) tag table: "0 AttachmentName",
// "1 CollectionId", "3 ItemId", "4 LongId", "6 Occurrence". Each Encoded
// Parameter is Tag(1) Length(1) Value(var) per 2.2.1.1.1.1.1 (page 14).
func TestParseBase64_NamedParamsViaTags(t *testing.T) {
	var b b64Builder
	b.u8(161)
	b.u8(2) // SmartForward (code 2, page 15)
	b.u16(0)
	b.lenStr("dev")
	b.u8(0)
	b.lenStr("SP")
	// Tag 1 CollectionId, Tag 3 ItemId, Tag 4 LongId, Tag 6 Occurrence, Tag 0 AttachmentName.
	for _, p := range []struct {
		tag byte
		val string
	}{{1, "col5"}, {3, "item9"}, {4, "long2"}, {6, "occ3"}, {0, "att.bin"}} {
		b.u8(p.tag)
		b.lenStr(p.val)
	}
	got, err := wire.ParseRequest(newPOST(t, b.encode()))
	if err != nil {
		t.Fatalf("ParseRequest(base64): %v", err)
	}
	want := map[string]string{
		"CollectionId":   "col5",
		"ItemId":         "item9",
		"LongId":         "long2",
		"Occurrence":     "occ3",
		"AttachmentName": "att.bin",
	}
	for k, v := range want {
		if got.Params[k] != v {
			t.Errorf("Params[%q] = %q, want %q ([MS-ASHTTP] 2.2.1.1.1.1.3)", k, got.Params[k], v)
		}
	}
}

// TestParseBase64_TruncatedMidLocale: a buffer that ends partway through the
// 2-byte Locale field must error (covers the u16 EOF path), not panic.
//
// [MS-ASHTTP] 2.2.1.1.1.1 (page 14): "Locale (2 bytes)" is a fixed-width field.
func TestParseBase64_TruncatedMidLocale(t *testing.T) {
	// version, code, then only ONE of the two locale bytes.
	q := base64.StdEncoding.EncodeToString([]byte{161, 0, 0xAB})
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panicked on mid-locale truncation: %v", r)
		}
	}()
	if got, err := wire.ParseRequest(newPOST(t, q)); err == nil {
		t.Fatalf("mid-locale truncation parsed to %+v, want error", got)
	}
}

// TestParseBase64_TruncatedMidPolicyKey: pkLen=4 but fewer than 4 policy-key
// bytes follow (covers the u32 EOF path).
//
// [MS-ASHTTP] 2.2.1.1.1.1 (page 14): "Policy key (4 bytes, optional)".
func TestParseBase64_TruncatedMidPolicyKey(t *testing.T) {
	// version, code, locale(2), devIDlen=1, 'X', pkLen=4, then only 2 pk bytes.
	q := base64.StdEncoding.EncodeToString([]byte{161, 0, 0, 0, 1, 'X', 4, 0, 0})
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panicked on mid-policykey truncation: %v", r)
		}
	}()
	if got, err := wire.ParseRequest(newPOST(t, q)); err == nil {
		t.Fatalf("mid-policykey truncation parsed to %+v, want error", got)
	}
}

// Mirror of the spec Options flag values ([MS-ASHTTP] 2.2.1.1.1.1.3, page 16).
// Declared in the test so the expectation is independent of the production
// constants (which are unexported anyway).
const (
	wire01SaveInSent      byte = 0x01
	wire01AcceptMultiPart byte = 0x02
)

// ---------------------------------------------------------------------------
// CommandCode: the command-codes table ([MS-ASHTTP] 2.2.1.1.1.1.2, page 15)
// ---------------------------------------------------------------------------

// TestCommandCode_SpecTable asserts every (Code, Command) pair from the spec
// table, and that the codes are consistent with ParseRequest.
//
// [MS-ASHTTP] 2.2.1.1.1.1.2 (page 15) command-codes table, verbatim rows:
//
//	0 Sync, 1 SendMail, 2 SmartForward, 3 SmartReply, 4 GetAttachment,
//	9 FolderSync, 10 FolderCreate, 11 FolderDelete, 12 FolderUpdate,
//	13 MoveItems, 14 GetItemEstimate, 15 MeetingResponse, 16 Search,
//	17 Settings, 18 Ping, 19 ItemOperations, 20 Provision,
//	21 ResolveRecipients, 22 ValidateCert, 23 Find.
func TestCommandCode_SpecTable(t *testing.T) {
	table := map[string]byte{
		"Sync": 0, "SendMail": 1, "SmartForward": 2, "SmartReply": 3,
		"GetAttachment": 4, "FolderSync": 9, "FolderCreate": 10,
		"FolderDelete": 11, "FolderUpdate": 12, "MoveItems": 13,
		"GetItemEstimate": 14, "MeetingResponse": 15, "Search": 16,
		"Settings": 17, "Ping": 18, "ItemOperations": 19, "Provision": 20,
		"ResolveRecipients": 21, "ValidateCert": 22, "Find": 23,
	}
	for name, want := range table {
		got, ok := wire.CommandCode(name)
		if !ok {
			t.Errorf("CommandCode(%q) ok=false, want known", name)
			continue
		}
		if got != want {
			t.Errorf("CommandCode(%q) = %d, want %d ([MS-ASHTTP] 2.2.1.1.1.1.2)", name, got, want)
		}
	}
}

// TestCommandCode_CodesAreUnique guards against two commands colliding on one
// numeric code — the base64 round-trip (name->code->name) would otherwise be
// ambiguous.
func TestCommandCode_CodesAreUnique(t *testing.T) {
	seen := map[byte]string{}
	names := []string{
		"Sync", "SendMail", "SmartForward", "SmartReply", "GetAttachment",
		"FolderSync", "FolderCreate", "FolderDelete", "FolderUpdate",
		"MoveItems", "GetItemEstimate", "MeetingResponse", "Search",
		"Settings", "Ping", "ItemOperations", "Provision",
		"ResolveRecipients", "ValidateCert", "Find",
	}
	for _, n := range names {
		c, ok := wire.CommandCode(n)
		if !ok {
			t.Fatalf("CommandCode(%q) ok=false", n)
		}
		if prev, dup := seen[c]; dup {
			t.Errorf("code %d shared by %q and %q", c, prev, n)
		}
		seen[c] = n
	}
}

// TestCommandCode_ConsistentWithBase64Parse: code emitted by CommandCode is the
// same code a base64 request carrying that command decodes to.
func TestCommandCode_ConsistentWithBase64Parse(t *testing.T) {
	for _, name := range []string{"Sync", "FolderSync", "Ping", "Find", "Provision"} {
		code, ok := wire.CommandCode(name)
		if !ok {
			t.Fatalf("CommandCode(%q) ok=false", name)
		}
		var b b64Builder
		b.u8(161)
		b.u8(code)
		b.u16(0)
		b.lenStr("dev")
		b.u8(0)
		b.lenStr("SP")
		got, err := wire.ParseRequest(newPOST(t, b.encode()))
		if err != nil {
			t.Fatalf("ParseRequest for %q: %v", name, err)
		}
		if got.Command != name || got.CommandCode != code {
			t.Errorf("base64 code %d decoded to %q/%d, want %q/%d", code, got.Command, got.CommandCode, name, code)
		}
	}
}

// ---------------------------------------------------------------------------
// GOOD DATA: WriteOptions ([MS-ASHTTP] 3.2.5.2 + 2.2.4.1.2, pages 30, 26)
// ---------------------------------------------------------------------------

// TestWriteOptions_RequiredHeaders asserts the two MUST headers.
//
// [MS-ASHTTP] 3.2.5.2 (page 30): "The server's response MUST contain both the
// MS-ASProtocolCommands header, as specified in section 2.2.4.1.2.1, and the
// MS-ASProtocolVersions header, as specified in section 2.2.4.1.2.2."
//
// [MS-ASHTTP] 2.2.4.1.2.2 (page 26): MS-ASProtocolVersions "contains a
// comma-delimited list of the ActiveSync protocol versions ... The latest
// version is 16.1." 2.2.4.1.2.1 (page 26): MS-ASProtocolCommands "contains a
// comma-delimited list of the ActiveSync commands supported by the server."
func TestWriteOptions_RequiredHeaders(t *testing.T) {
	rec := httptest.NewRecorder()
	wire.WriteOptions(rec, "imap-activesync/1.0")
	res := rec.Result()
	defer func() { _ = res.Body.Close() }()

	if res.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", res.StatusCode)
	}

	versions := res.Header.Get(wire.HeaderProtocolVersions)
	if versions == "" {
		t.Fatalf("missing %s header (MUST per [MS-ASHTTP] 3.2.5.2)", wire.HeaderProtocolVersions)
	}
	// Must advertise 16.1, the latest version ([MS-ASHTTP] 2.2.4.1.2.2, page 26).
	found := false
	for _, v := range strings.Split(versions, ",") {
		if strings.TrimSpace(v) == "16.1" {
			found = true
		}
	}
	if !found {
		t.Errorf("%s = %q, want it to include 16.1", wire.HeaderProtocolVersions, versions)
	}

	commands := res.Header.Get(wire.HeaderProtocolCommands)
	if commands == "" {
		t.Fatalf("missing %s header (MUST per [MS-ASHTTP] 3.2.5.2)", wire.HeaderProtocolCommands)
	}
	// Comma-delimited; every advertised command must be a known command code.
	for _, c := range strings.Split(commands, ",") {
		c = strings.TrimSpace(c)
		if c == "" {
			t.Errorf("%s contains an empty entry: %q", wire.HeaderProtocolCommands, commands)
			continue
		}
		if _, ok := wire.CommandCode(c); !ok {
			t.Errorf("%s advertises %q, which has no command code in [MS-ASHTTP] 2.2.1.1.1.1.2", wire.HeaderProtocolCommands, c)
		}
	}
}

// TestWriteOptions_ServerHeader: the MS-Server-ActiveSync value is passed
// through.
//
// [MS-ASHTTP] OPTIONS example 4.3 (page 33): "MS-Server-ActiveSync:
// 14.00.0536.000".
func TestWriteOptions_ServerHeader(t *testing.T) {
	rec := httptest.NewRecorder()
	wire.WriteOptions(rec, "16.00.0001.000")
	if got := rec.Header().Get(wire.HeaderServerActiveSync); got != "16.00.0001.000" {
		t.Errorf("%s = %q, want 16.00.0001.000", wire.HeaderServerActiveSync, got)
	}
}

// ---------------------------------------------------------------------------
// SHIT DATA: malformed requests must be rejected, never mis-parsed.
// ---------------------------------------------------------------------------

// TestParse_EmptyQueryRejected: an empty query is not a valid request line.
//
// [MS-ASHTTP] 2.2.1.1.1 (page 12): "/<ActiveSync virtual directory name>?<query
// value>" — a query value is required for POST.
func TestParse_EmptyQueryRejected(t *testing.T) {
	if got, err := wire.ParseRequest(newPOST(t, "")); err == nil {
		t.Fatalf("empty query parsed to %+v, want error", got)
	}
}

// TestParse_UnknownPlainCommandRejected: an unknown command name must error.
//
// [MS-ASHTTP] 2.2.1.1.1.2.1 (page 17): "Valid values, represented by the
// command-name ABNF rule, are specified in the 'Command' column of the table in
// section 2.2.1.1.1.1.2." A name outside that table is not valid.
func TestParse_UnknownPlainCommandRejected(t *testing.T) {
	if got, err := wire.ParseRequest(newPOST(t, "Cmd=Frobnicate&User=u&DeviceId=d&DeviceType=SP")); err == nil {
		t.Fatalf("unknown command parsed to %+v, want error", got)
	}
}

// TestCommandCode_UnknownReturnsFalse mirrors the parse rejection at the
// CommandCode contract level.
func TestCommandCode_UnknownReturnsFalse(t *testing.T) {
	for _, name := range []string{"Frobnicate", "", "sync" /* case-sensitive */, "Autodiscover"} {
		if c, ok := wire.CommandCode(name); ok {
			t.Errorf("CommandCode(%q) = %d, ok=true; want ok=false", name, c)
		}
	}
}

// TestParse_MissingCmdRejected: a plain query (no Cmd=) that is also not valid
// base64 must be rejected, not silently accepted with an empty command.
//
// The plain-text ABNF ([MS-ASHTTP] 2.2.1.1.1.2, page 16) makes command-spec
// mandatory: "plain-text-query = command-spec '&' user-spec ...".
func TestParse_MissingCmdRejected(t *testing.T) {
	// No "cmd=" substring -> routed to base64; "User=u&DeviceId=..." is not
	// valid base64, so it must error.
	if got, err := wire.ParseRequest(newPOST(t, "User=u&DeviceId=d&DeviceType=SP")); err == nil {
		t.Fatalf("query without Cmd parsed to %+v, want error", got)
	}
}

// TestParse_MalformedBase64Rejected: a query that routes to base64 but is not
// decodable must error and must not panic.
//
// [MS-ASHTTP] 2.2.1.1.1.1 (page 13): the byte sequence "is converted to base64
// as specified in [RFC2045]". Garbage outside the base64 alphabet is invalid.
func TestParse_MalformedBase64Rejected(t *testing.T) {
	cases := []string{
		"!!!not base64!!!",
		"@@@@",
		"AAAA====", // too much padding
		"%%%%%%",
	}
	for _, q := range cases {
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("ParseRequest(%q) panicked: %v", q, r)
				}
			}()
			if got, err := wire.ParseRequest(newPOST(t, q)); err == nil {
				t.Errorf("ParseRequest(%q) = %+v, want error", q, got)
			}
		}()
	}
}

// TestParse_Base64TruncatedRejected: well-formed base64 whose decoded bytes are
// too short for the mandatory fixed fields must error.
//
// [MS-ASHTTP] 2.2.1.1.1.1 (page 14): "Device ID length (1 byte): ... This value
// MUST be greater than 0." A length prefix that runs past the buffer, or a
// missing device type, is structurally invalid.
func TestParse_Base64TruncatedRejected(t *testing.T) {
	cases := map[string][]byte{
		"only version byte":                 {161},
		"version+code, no locale":           {161, 9},
		"declares 5-byte devID but has 0":   {161, 9, 0, 0, 5},
		"empty device id (length 0)":        {161, 9, 0, 0, 0 /* devIDlen=0 */},
		"missing device type after pkLen=0": {161, 9, 0, 0, 1, 'X', 0 /* pkLen=0, then EOF */},
	}
	for name, raw := range cases {
		q := base64.StdEncoding.EncodeToString(raw)
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%s: ParseRequest panicked: %v", name, r)
				}
			}()
			if got, err := wire.ParseRequest(newPOST(t, q)); err == nil {
				t.Errorf("%s: ParseRequest = %+v, want error", name, got)
			}
		}()
	}
}

// TestParse_Base64UnknownVersionByteRejected: a version byte outside the spec's
// set must error.
//
// [MS-ASHTTP] 2.2.1.1.1.1 (page 14): "Protocol version (1 byte): ... This value
// SHOULD be 141, 160 or 161. This value MAY be 140 or 121."
func TestParse_Base64UnknownVersionByteRejected(t *testing.T) {
	var b b64Builder
	b.u8(99) // not a valid protocol version byte
	b.u8(0)
	b.u16(0)
	b.lenStr("dev")
	b.u8(0)
	b.lenStr("SP")
	if got, err := wire.ParseRequest(newPOST(t, b.encode())); err == nil {
		t.Fatalf("unknown version byte parsed to %+v, want error", got)
	}
}

// TestParse_Base64UnknownCommandCodeRejected: an unassigned command code (5-8
// are unassigned in the table) must error.
//
// [MS-ASHTTP] 2.2.1.1.1.1.2 (page 15): the command-codes table assigns codes
// 0-4 and 9-23; codes 5,6,7,8 are absent.
func TestParse_Base64UnknownCommandCodeRejected(t *testing.T) {
	for _, code := range []byte{5, 6, 7, 8, 200} {
		var b b64Builder
		b.u8(161)
		b.u8(code)
		b.u16(0)
		b.lenStr("dev")
		b.u8(0)
		b.lenStr("SP")
		if got, err := wire.ParseRequest(newPOST(t, b.encode())); err == nil {
			t.Errorf("command code %d parsed to %+v, want error", code, got)
		}
	}
}

// TestParse_Base64InvalidPolicyKeyLengthRejected: policy key length other than
// 0 or 4 is invalid.
//
// [MS-ASHTTP] 2.2.1.1.1.1 (page 14): "Policy key length (1 byte): ... The only
// valid values are 0 or 4."
func TestParse_Base64InvalidPolicyKeyLengthRejected(t *testing.T) {
	for _, pkLen := range []byte{1, 2, 3, 5, 8} {
		var b b64Builder
		b.u8(161)
		b.u8(0)
		b.u16(0)
		b.lenStr("dev")
		b.u8(pkLen) // invalid
		// Provide enough trailing bytes that the failure is the length check,
		// not an early EOF.
		for range int(pkLen) {
			b.u8(0)
		}
		b.lenStr("SP")
		if got, err := wire.ParseRequest(newPOST(t, b.encode())); err == nil {
			t.Errorf("policy key length %d parsed to %+v, want error", pkLen, got)
		}
	}
}

// TestParse_PlainInvalidPolicyKeyHeaderRejected: a non-numeric X-MS-PolicyKey
// header must be rejected rather than silently dropped.
//
// [MS-ASHTTP] 2.2.1.1.2.8: the X-MS-PolicyKey value is the policy key, an
// unsigned integer ([MS-ASPROV] 2.2.2.42). A non-integer is malformed.
func TestParse_PlainInvalidPolicyKeyHeaderRejected(t *testing.T) {
	req := newPOST(t, "Cmd=Sync&User=u&DeviceId=d&DeviceType=SP")
	req.Header.Set(wire.HeaderPolicyKey, "not-a-number")
	if got, err := wire.ParseRequest(req); err == nil {
		t.Fatalf("non-numeric policy key parsed to %+v, want error", got)
	}
}

// TestParse_OversizedGarbageValues: large/garbage query values must not panic;
// they either parse deterministically (plain text tolerates long opaque values)
// or are rejected. The contract under test is "no panic, no mis-parse".
func TestParse_OversizedGarbageValues(t *testing.T) {
	big := strings.Repeat("A", 100000)
	// Plain text path: a known command with an enormous opaque User value.
	req := newPOST(t, "Cmd=Sync&User="+big+"&DeviceId=d&DeviceType=SP")
	got, err := wire.ParseRequest(req)
	if err != nil {
		t.Fatalf("oversized plain query errored unexpectedly: %v", err)
	}
	if got.User != big {
		t.Errorf("oversized User mangled (len got %d, want %d)", len(got.User), len(big))
	}

	// Base64 path: a huge but valid base64 blob of zero bytes. First byte 0 is
	// not a valid version -> must error, must not hang/panic.
	blob := base64.StdEncoding.EncodeToString(make([]byte, 50000))
	if _, err := wire.ParseRequest(newPOST(t, blob)); err == nil {
		t.Errorf("50k zero-byte base64 blob parsed without error, want error (version byte 0)")
	}
}
