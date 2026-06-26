package wbxml_test

// Spec-derived conformance suite for the EAS WBXML codec.
//
// Spec authority (verified by text-extracting the PDF with
// `mutool draw -F txt`, not recalled from memory):
//
//   docs/Exchange_ActiveSync_Documentation/[MS-ASWBXML].pdf, v20250520.
//
//   * Page 8, "1.6 Standards Assignments": the global WBXML tokens used by
//     this algorithm, quoting token NAME / hex VALUE / reference. Relevant
//     rows verbatim:
//         SWITCH_PAGE  0   [WBXML1.2]
//         END          1   [WBXML1.2]
//         STR_I        3   [WBXML1.2]
//         OPAQUE      C3   [WBXML1.2]
//     (These hex values are exactly the gtSwitchPage/gtEnd/gtStrI/gtOpaque
//     constants in codec.go.)
//
//   * Page 36-37, "2.1.3 Processing Rules": 'The processing rules for this
//     algorithm are specified in [WBXML1.2].' and 'This algorithm uses the
//     following features ... Inline strings ... Opaque data' and 'This
//     algorithm does not use the following features ... String tables,
//     Entities, Processing instructions, Attribute encoding.'
//
//   * Page 37-40, "3 Algorithm Examples": the one worked example in the
//     spec. It gives an XML document AND its byte-by-byte WBXML encoding,
//     including the header breakdown:
//         03  Version number - WBXML version 1.3
//         01  Unknown public identifier
//         6A  Charset = UTF-8
//         00  String table length
//     and the tag-with-content rule, e.g. '45  <airsync:Sync>, with content
//     (0x05 + 0x40)'. The complete byte stream (pages 37-39) is reproduced as
//     the golden vector specExampleBytes below.
//
//   * Page 10-11 (Code Page 0: AirSync), 11-13 (Contacts), 18-19 (Code Page 7:
//     FolderHierarchy), 27-29 (Code Page 17: AirSyncBase): tag name -> token
//     tables. Specific tokens used by the golden vector and round-trip cases
//     are cited inline at each test.
//
// WBXML 1.3 structure note: the high bit (0x40, "content flag") of a tag
// token signals the element has content; the low 6 bits are the token. The
// multi-byte integer (mb_u_int32) encodes 7 bits per byte big-endian with the
// high bit set on every byte except the last. These are [WBXML1.2]/[WBXML1.3]
// global structural rules referenced by [MS-ASWBXML] page 36 ("2.1.3
// Processing Rules"); they are exercised by the inline-string, opaque, and
// truncation cases below.

import (
	"bytes"
	"errors"
	"math/rand"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// ---------------------------------------------------------------------------
// Structural comparison helper (independent of the codec).
// ---------------------------------------------------------------------------

// equalTree reports whether two element trees are structurally identical:
// same tag, same inline-string presence + value, same opaque bytes, and the
// same ordered children recursively. This is the round-trip invariant; it is
// deliberately written by hand rather than reusing reflect.DeepEqual so that
// the unexported str/hasStr/data fields are compared through the public API.
func equalTree(t *testing.T, want, got *wbxml.Element) bool {
	t.Helper()
	if (want == nil) != (got == nil) {
		t.Errorf("nil mismatch: want==nil:%v got==nil:%v", want == nil, got == nil)
		return false
	}
	if want == nil {
		return true
	}
	ok := true
	if want.Tag != got.Tag {
		t.Errorf("tag mismatch: want %s(0x%04X) got %s(0x%04X)",
			want.Tag.Name(), uint16(want.Tag), got.Tag.Name(), uint16(got.Tag))
		ok = false
	}
	if want.HasText() != got.HasText() {
		t.Errorf("tag %s: HasText mismatch: want %v got %v", want.Tag.Name(), want.HasText(), got.HasText())
		ok = false
	}
	if want.Str() != got.Str() {
		t.Errorf("tag %s: Str mismatch: want %q got %q", want.Tag.Name(), want.Str(), got.Str())
		ok = false
	}
	if !bytes.Equal(want.Bytes(), got.Bytes()) {
		t.Errorf("tag %s: Bytes mismatch: want %x got %x", want.Tag.Name(), want.Bytes(), got.Bytes())
		ok = false
	}
	if len(want.Children) != len(got.Children) {
		t.Errorf("tag %s: child count mismatch: want %d got %d", want.Tag.Name(), len(want.Children), len(got.Children))
		return false
	}
	for i := range want.Children {
		if !equalTree(t, want.Children[i], got.Children[i]) {
			ok = false
		}
	}
	return ok
}

// ---------------------------------------------------------------------------
// Golden vector: the worked example from [MS-ASWBXML] section 3 (pages 37-40).
// ---------------------------------------------------------------------------

// specExampleBytes is the complete WBXML byte stream printed in
// [MS-ASWBXML] section 3, "Algorithm Examples" (page 37, lines 47-51 of the
// text extraction). Transcribed verbatim from the PDF:
//
//	03 01 6A 00 45 5C 4F 50 03 43 6F 6E 74 61 63 74 73 00 01 4B 03 32 00 01 52 03 32 00 01 4E 03
//	31 00 01 56 47 4D 03 32 3A 31 00 01 5D 00 11 4A 46 03 31 00 01 4C 03 30 00 01 4D 03 31 00 01
//	01 00 01 5E 03 46 75 6E 6B 2C 20 44 6F 6E 00 01 5F 03 44 6F 6E 00 01 69 03 46 75 6E 6B 00 01
//	00 11 56 03 31 00 01 01 01 01 01 01 01
var specExampleBytes = []byte{
	0x03, 0x01, 0x6A, 0x00, 0x45, 0x5C, 0x4F, 0x50, 0x03, 0x43, 0x6F, 0x6E, 0x74, 0x61, 0x63, 0x74,
	0x73, 0x00, 0x01, 0x4B, 0x03, 0x32, 0x00, 0x01, 0x52, 0x03, 0x32, 0x00, 0x01, 0x4E, 0x03,
	0x31, 0x00, 0x01, 0x56, 0x47, 0x4D, 0x03, 0x32, 0x3A, 0x31, 0x00, 0x01, 0x5D, 0x00, 0x11, 0x4A,
	0x46, 0x03, 0x31, 0x00, 0x01, 0x4C, 0x03, 0x30, 0x00, 0x01, 0x4D, 0x03, 0x31, 0x00, 0x01,
	0x01, 0x00, 0x01, 0x5E, 0x03, 0x46, 0x75, 0x6E, 0x6B, 0x2C, 0x20, 0x44, 0x6F, 0x6E, 0x00, 0x01,
	0x5F, 0x03, 0x44, 0x6F, 0x6E, 0x00, 0x01, 0x69, 0x03, 0x46, 0x75, 0x6E, 0x6B, 0x00, 0x01,
	0x00, 0x11, 0x56, 0x03, 0x31, 0x00, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01, 0x01,
}

// specExampleTree is the structure the spec's byte-by-byte description (pages
// 37-39) decodes to. Tag tokens cited against their code-page tables:
//
//	Sync 0x05, Collections 0x1C, Collection 0x0F, Class 0x10, SyncKey 0x0B,
//	CollectionId 0x12, Status 0x0E, Commands 0x16, Add 0x07, ServerId 0x0D,
//	ApplicationData 0x1D        -> AirSync, page 10-11.
//	Body 0x0A, Type 0x06, EstimatedDataSize 0x0C, Truncated 0x0D,
//	NativeBodyType 0x16         -> AirSyncBase (page 17), page 27-29.
//	FileAs 0x1E, FirstName 0x1F, LastName 0x29 -> Contacts (page 1), page 11-13.
func specExampleTree() *wbxml.Element {
	return wbxml.Node(wbxml.TagAirSyncSync,
		wbxml.Node(wbxml.TagAirSyncCollections,
			wbxml.Node(wbxml.TagAirSyncCollection,
				wbxml.Text(wbxml.TagAirSyncClass, "Contacts"),
				wbxml.Text(wbxml.TagAirSyncSyncKey, "2"),
				wbxml.Text(wbxml.TagAirSyncCollectionId, "2"),
				wbxml.Text(wbxml.TagAirSyncStatus, "1"),
				wbxml.Node(wbxml.TagAirSyncCommands,
					wbxml.Node(wbxml.TagAirSyncAdd,
						wbxml.Text(wbxml.TagAirSyncServerId, "2:1"),
						wbxml.Node(wbxml.TagAirSyncApplicationData,
							wbxml.Node(wbxml.TagAirSyncBaseBody,
								wbxml.Text(wbxml.TagAirSyncBaseType, "1"),
								wbxml.Text(wbxml.TagAirSyncBaseEstimatedDataSize, "0"),
								wbxml.Text(wbxml.TagAirSyncBaseTruncated, "1"),
							),
							wbxml.Text(wbxml.TagContactsFileAs, "Funk, Don"),
							wbxml.Text(wbxml.TagContactsFirstName, "Don"),
							wbxml.Text(wbxml.TagContactsLastName, "Funk"),
							wbxml.Text(wbxml.TagAirSyncBaseNativeBodyType, "1"),
						),
					),
				),
			),
		),
	)
}

// TestGoldenUnmarshalSpecExample asserts that decoding the spec's exact byte
// stream yields the spec's exact structure. This is a black-box anchor: the
// expectation comes from the PDF, not from what Marshal happens to emit.
func TestGoldenUnmarshalSpecExample(t *testing.T) {
	got, err := wbxml.Unmarshal(specExampleBytes)
	if err != nil {
		t.Fatalf("Unmarshal(spec example) error: %v", err)
	}
	if !equalTree(t, specExampleTree(), got) {
		t.Fatalf("spec example decoded to the wrong structure")
	}
}

// TestGoldenMarshalSpecExample asserts that encoding the spec's structure
// reproduces the spec's exact byte stream. The codec emits OPAQUE only for
// Opaque() leaves and uses STR_I for text, code-page switches exactly where
// the namespace changes, and END after every element with content — which is
// precisely the layout the spec example uses, so the bytes must match
// byte-for-byte.
func TestGoldenMarshalSpecExample(t *testing.T) {
	got, err := wbxml.Marshal(specExampleTree())
	if err != nil {
		t.Fatalf("Marshal(spec tree) error: %v", err)
	}
	if !bytes.Equal(specExampleBytes, got) {
		t.Fatalf("Marshal did not reproduce the spec bytes\n want: % X\n got:  % X", specExampleBytes, got)
	}
}

// TestGoldenHeaderBytes pins the four header bytes the spec breaks down on
// page 37: "03 Version number - WBXML version 1.3 / 01 Unknown public
// identifier / 6A Charset = UTF-8 / 00 String table length", followed
// immediately by the root start tag (no string table, per the processing
// rules on page 36 that EAS "does not use ... String tables").
func TestGoldenHeaderBytes(t *testing.T) {
	out, err := wbxml.Marshal(wbxml.Empty(wbxml.TagAirSyncSync))
	if err != nil {
		t.Fatalf("Marshal error: %v", err)
	}
	wantHeader := []byte{0x03, 0x01, 0x6A, 0x00}
	if !bytes.HasPrefix(out, wantHeader) {
		t.Fatalf("header mismatch: want prefix % X, got % X", wantHeader, out)
	}
	// Sync 0x05 with no content -> token 0x05 (content bit clear). AirSync
	// page 10: "Sync 0x05". WBXML 1.3: empty element clears the 0x40 content
	// flag.
	if len(out) != 5 || out[4] != 0x05 {
		t.Fatalf("empty Sync element: want 5 bytes ending in 0x05, got % X", out)
	}
}

// ---------------------------------------------------------------------------
// Round-trip: varied valid trees -> Marshal -> Unmarshal -> equal.
// ---------------------------------------------------------------------------

func TestRoundTripVariedTrees(t *testing.T) {
	cases := []struct {
		name string
		tree *wbxml.Element
	}{
		{
			name: "single empty element",
			// FolderSync 0x16 on FolderHierarchy (page 18-19), empty.
			tree: wbxml.Empty(wbxml.TagFolderHierarchyFolderSync),
		},
		{
			name: "text leaf",
			tree: wbxml.Text(wbxml.TagAirSyncSyncKey, "0"),
		},
		{
			name: "empty-string text leaf",
			// hasStr true but value "" -> STR_I followed by a lone NUL.
			tree: wbxml.Text(wbxml.TagAirSyncSyncKey, ""),
		},
		{
			name: "opaque leaf",
			tree: wbxml.Opaque(wbxml.TagAirSyncBaseBody, []byte("MIME\r\nbody\x00with NUL\x01\xff")),
		},
		{
			name: "empty opaque leaf is encoded as empty element",
			// Opaque with zero-length data has no content bit and decodes
			// back as an element with neither text nor bytes.
			tree: wbxml.Opaque(wbxml.TagAirSyncBaseBody, nil),
		},
		{
			name: "nested nodes",
			tree: wbxml.Node(wbxml.TagFolderHierarchyFolderSync,
				wbxml.Text(wbxml.TagFolderHierarchySyncKey, "0"),
				wbxml.Node(wbxml.TagFolderHierarchyChanges,
					wbxml.Text(wbxml.TagFolderHierarchyCount, "2"),
					wbxml.Node(wbxml.TagFolderHierarchyAdd,
						wbxml.Text(wbxml.TagFolderHierarchyServerId, "1"),
						wbxml.Text(wbxml.TagFolderHierarchyParentId, "0"),
						wbxml.Text(wbxml.TagFolderHierarchyDisplayName, "Inbox"),
						wbxml.Text(wbxml.TagFolderHierarchyType, "2"),
					),
				),
			),
		},
		{
			name: "duplicate sibling tags preserve order and count",
			tree: wbxml.Node(wbxml.TagFolderHierarchyChanges,
				wbxml.Text(wbxml.TagFolderHierarchyServerId, "a"),
				wbxml.Text(wbxml.TagFolderHierarchyServerId, "b"),
				wbxml.Text(wbxml.TagFolderHierarchyServerId, "c"),
			),
		},
		{
			name: "utf8 multibyte text",
			tree: wbxml.Text(wbxml.TagFolderHierarchyDisplayName, "Müller — 日本語 café"),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			enc, err := wbxml.Marshal(tc.tree)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			dec, err := wbxml.Unmarshal(enc)
			if err != nil {
				t.Fatalf("Unmarshal: %v (bytes % X)", err, enc)
			}
			if !equalTree(t, tc.tree, dec) {
				t.Fatalf("round-trip mismatch (bytes % X)", enc)
			}
		})
	}
}

// TestRoundTripSpecExampleTree round-trips the whole spec example through the
// codec (Marshal then Unmarshal) and checks structural equality, complementing
// the two byte-exact golden tests.
func TestRoundTripSpecExampleTree(t *testing.T) {
	enc, err := wbxml.Marshal(specExampleTree())
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	dec, err := wbxml.Unmarshal(enc)
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !equalTree(t, specExampleTree(), dec) {
		t.Fatal("spec example did not round-trip structurally")
	}
}

// ---------------------------------------------------------------------------
// SWITCH_PAGE: tags on different code pages round-trip, and the emitted bytes
// contain SWITCH_PAGE (0x00) markers at the boundaries.
// ---------------------------------------------------------------------------

func TestRoundTripMultiCodePage(t *testing.T) {
	// Root on AirSync (page 0), child on AirSyncBase (page 17), grandchild on
	// Contacts (page 1), then back to AirSyncBase — three page switches plus
	// the switch back, exactly the shape the spec example uses.
	tree := wbxml.Node(wbxml.TagAirSyncApplicationData, // page 0
		wbxml.Node(wbxml.TagAirSyncBaseBody, // page 17
			wbxml.Text(wbxml.TagAirSyncBaseType, "2"),
		),
		wbxml.Text(wbxml.TagContactsFirstName, "Ada"),       // page 1
		wbxml.Text(wbxml.TagAirSyncBaseNativeBodyType, "3"), // back to page 17
	)
	enc, err := wbxml.Marshal(tree)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	// SWITCH_PAGE is global token 0x00 per [MS-ASWBXML] page 8. The encoding
	// must contain at least one "00 11" (switch to AirSyncBase, page 17 = 0x11)
	// and one "00 01" (switch to Contacts, page 1).
	if !bytes.Contains(enc, []byte{0x00, 0x11}) {
		t.Errorf("expected a SWITCH_PAGE to AirSyncBase (00 11) in % X", enc)
	}
	if !bytes.Contains(enc, []byte{0x00, 0x01}) {
		t.Errorf("expected a SWITCH_PAGE to Contacts (00 01) in % X", enc)
	}
	dec, err := wbxml.Unmarshal(enc)
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !equalTree(t, tree, dec) {
		t.Fatal("multi-code-page tree did not round-trip")
	}
}

// ---------------------------------------------------------------------------
// Inline string (STR_I) and opaque (OPAQUE) encoding specifics.
// ---------------------------------------------------------------------------

// TestInlineStringIsNulTerminated checks the STR_I framing: token 0x03
// ([MS-ASWBXML] page 8) followed by the UTF-8 bytes and a terminating 0x00.
func TestInlineStringIsNulTerminated(t *testing.T) {
	enc, err := wbxml.Marshal(wbxml.Text(wbxml.TagAirSyncSyncKey, "AB"))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	// header(4) + SyncKey-with-content 0x4B + STR_I 0x03 + "AB" + NUL + END.
	want := []byte{0x03, 0x01, 0x6A, 0x00, 0x4B, 0x03, 'A', 'B', 0x00, 0x01}
	if !bytes.Equal(enc, want) {
		t.Fatalf("STR_I framing\n want % X\n got  % X", want, enc)
	}
}

// TestOpaqueLengthPrefix checks the OPAQUE framing: token 0xC3 ([MS-ASWBXML]
// page 8) followed by an mb_u_int32 length and exactly that many raw bytes.
func TestOpaqueLengthPrefix(t *testing.T) {
	payload := []byte{0xDE, 0xAD, 0xBE, 0xEF}
	enc, err := wbxml.Marshal(wbxml.Opaque(wbxml.TagAirSyncBaseBody, payload))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	// ... 00 11 (switch to AirSyncBase) 4A (Body+content) C3 (OPAQUE) 04 (len)
	// DE AD BE EF 01 (END).
	want := []byte{
		0x03, 0x01, 0x6A, 0x00,
		0x00, 0x11, // SWITCH_PAGE to AirSyncBase (page 17 = 0x11)
		0x4A,       // Body with content
		0xC3, 0x04, // OPAQUE, length 4
		0xDE, 0xAD, 0xBE, 0xEF,
		0x01, // END
	}
	if !bytes.Equal(enc, want) {
		t.Fatalf("OPAQUE framing\n want % X\n got  % X", want, enc)
	}
}

// TestEmptyTextVsAbsentText distinguishes Text(tag,"") (present, empty) from
// Empty(tag) (absent). Empty-string text must encode the content bit + STR_I +
// lone NUL, and must decode back with HasText()==true; an Empty element must
// not carry the content bit and must decode with HasText()==false.
func TestEmptyTextVsAbsentText(t *testing.T) {
	emptyText, err := wbxml.Marshal(wbxml.Text(wbxml.TagAirSyncSyncKey, ""))
	if err != nil {
		t.Fatalf("Marshal empty text: %v", err)
	}
	// SyncKey 0x0B with content -> 0x4B, then STR_I 0x03, NUL 0x00, END 0x01.
	if want := []byte{0x03, 0x01, 0x6A, 0x00, 0x4B, 0x03, 0x00, 0x01}; !bytes.Equal(emptyText, want) {
		t.Fatalf("empty-string text framing\n want % X\n got  % X", want, emptyText)
	}
	decET, err := wbxml.Unmarshal(emptyText)
	if err != nil {
		t.Fatalf("Unmarshal empty text: %v", err)
	}
	if !decET.HasText() || decET.Str() != "" {
		t.Errorf("empty-string text: want HasText=true Str=\"\", got HasText=%v Str=%q", decET.HasText(), decET.Str())
	}

	absent, err := wbxml.Marshal(wbxml.Empty(wbxml.TagAirSyncSyncKey))
	if err != nil {
		t.Fatalf("Marshal empty element: %v", err)
	}
	// SyncKey 0x0B with no content -> bare token 0x0B, no STR_I, no END.
	if want := []byte{0x03, 0x01, 0x6A, 0x00, 0x0B}; !bytes.Equal(absent, want) {
		t.Fatalf("absent-text framing\n want % X\n got  % X", want, absent)
	}
	decA, err := wbxml.Unmarshal(absent)
	if err != nil {
		t.Fatalf("Unmarshal empty element: %v", err)
	}
	if decA.HasText() {
		t.Errorf("absent text: want HasText=false, got true (Str=%q)", decA.Str())
	}
}

// TestMarshalRejectsNulInText: codec.go refuses inline strings containing NUL
// because STR_I is NUL-terminated (the embedded NUL would truncate the string
// on decode). This is a documented codec guard, not a spec quote — STR_I's
// NUL terminator is the [WBXML1.2] inline-string framing referenced on page 8.
func TestMarshalRejectsNulInText(t *testing.T) {
	_, err := wbxml.Marshal(wbxml.Text(wbxml.TagAirSyncSyncKey, "a\x00b"))
	if err == nil {
		t.Fatal("expected error marshaling text with embedded NUL, got nil")
	}
}

// TestOpaquePreservesHostileBytes: OPAQUE carries a length prefix, so it must
// preserve arbitrary bytes including NUL, 0x01 (END), 0xC3 (OPAQUE), and
// invalid UTF-8 without any escaping or truncation.
func TestOpaquePreservesHostileBytes(t *testing.T) {
	payload := []byte{0x00, 0x01, 0xC3, 0x00, 0xFF, 0xFE, 0x40, 0x80, '\n', 0x00}
	enc, err := wbxml.Marshal(wbxml.Opaque(wbxml.TagAirSyncBaseBody, payload))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	dec, err := wbxml.Unmarshal(enc)
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !bytes.Equal(dec.Bytes(), payload) {
		t.Fatalf("opaque bytes not preserved\n want % X\n got  % X", payload, dec.Bytes())
	}
}

// TestInvalidUTF8InText round-trips a STR_I value carrying invalid UTF-8.
// WBXML inline strings are byte sequences terminated by NUL; the codec does
// not validate UTF-8, so any non-NUL bytes must survive unchanged.
func TestInvalidUTF8InText(t *testing.T) {
	s := "valid\xffstill\xfe\xfemore"
	enc, err := wbxml.Marshal(wbxml.Text(wbxml.TagAirSyncSyncKey, s))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	dec, err := wbxml.Unmarshal(enc)
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if dec.Str() != s {
		t.Fatalf("invalid-UTF-8 text not preserved: want %q got %q", s, dec.Str())
	}
}

// ---------------------------------------------------------------------------
// Hostile / malformed input: must return an error, must never panic.
// ---------------------------------------------------------------------------

func mustErr(t *testing.T, name string, data []byte) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("%s: Unmarshal PANICKED on malformed input: %v", name, r)
		}
	}()
	if _, err := wbxml.Unmarshal(data); err == nil {
		t.Fatalf("%s: expected error, got nil", name)
	}
}

func TestMalformedInputs(t *testing.T) {
	// A valid prefix to graft truncations onto: header + Sync-with-content.
	hdr := []byte{0x03, 0x01, 0x6A, 0x00}

	t.Run("empty input", func(t *testing.T) {
		mustErr(t, "empty", []byte{})
	})

	t.Run("nil input", func(t *testing.T) {
		mustErr(t, "nil", nil)
	})

	t.Run("wrong version byte", func(t *testing.T) {
		// Spec page 37: version byte must be 0x03 (WBXML 1.3).
		mustErr(t, "version 0x02", []byte{0x02, 0x01, 0x6A, 0x00, 0x05})
	})

	t.Run("header truncated mid-mb-uint", func(t *testing.T) {
		// publicID encoded as a never-terminating multi-byte int.
		mustErr(t, "header mb truncated", []byte{0x03, 0x80, 0x80})
	})

	t.Run("truncated after header (no root)", func(t *testing.T) {
		mustErr(t, "no root", hdr)
	})

	t.Run("unknown tag token on page 0", func(t *testing.T) {
		// 0x04 is LITERAL globally and not a valid AirSync start tag; with the
		// content bit it is 0x44. tables.go has no token 0x04 on page 0.
		mustErr(t, "unknown tag", append(append([]byte{}, hdr...), 0x44, 0x01))
	})

	t.Run("switch to invalid page then tag", func(t *testing.T) {
		// SWITCH_PAGE to page 200 (no such code page), then token 0x05.
		mustErr(t, "bad page", append(append([]byte{}, hdr...), 0x00, 200, 0x45, 0x01))
	})

	t.Run("END without matching start", func(t *testing.T) {
		// First byte where a root start tag is expected is END (0x01).
		mustErr(t, "lone END", append(append([]byte{}, hdr...), 0x01))
	})

	t.Run("content element missing END (truncated)", func(t *testing.T) {
		// Sync with content (0x45) but the stream ends before END.
		mustErr(t, "missing END", append(append([]byte{}, hdr...), 0x45))
	})

	t.Run("inline string unterminated", func(t *testing.T) {
		// SyncKey+content 0x4B, STR_I 0x03, bytes with no NUL terminator.
		mustErr(t, "unterminated STR_I", append(append([]byte{}, hdr...), 0x4B, 0x03, 'a', 'b'))
	})

	t.Run("truncated mid inline string token", func(t *testing.T) {
		// STR_I token present but no bytes follow at all.
		mustErr(t, "mid STR_I", append(append([]byte{}, hdr...), 0x4B, 0x03))
	})

	t.Run("opaque length exceeds remaining bytes", func(t *testing.T) {
		// Body+content 0x4A (after switch to AirSyncBase), OPAQUE 0xC3,
		// declared length 10, but only 2 bytes follow.
		mustErr(t, "opaque overlong", append(append([]byte{}, hdr...),
			0x00, 0x11, 0x4A, 0xC3, 0x0A, 0x01, 0x02))
	})

	t.Run("truncated mid opaque length", func(t *testing.T) {
		// OPAQUE then a never-terminating mb_u_int32 length.
		mustErr(t, "mid opaque len", append(append([]byte{}, hdr...),
			0x00, 0x11, 0x4A, 0xC3, 0x80, 0x80))
	})

	t.Run("truncated immediately after OPAQUE token", func(t *testing.T) {
		mustErr(t, "after OPAQUE", append(append([]byte{}, hdr...), 0x00, 0x11, 0x4A, 0xC3))
	})

	t.Run("switch page truncated (no page byte)", func(t *testing.T) {
		mustErr(t, "switch no page", append(append([]byte{}, hdr...), 0x00))
	})

	t.Run("oversized mb_u_int32 length (6 bytes, never terminates)", func(t *testing.T) {
		// mb_u_int32 is at most 5 bytes; a 6th continuation byte must error.
		mustErr(t, "oversized mb", append(append([]byte{}, hdr...),
			0x00, 0x11, 0x4A, 0xC3, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80))
	})
}

// ---------------------------------------------------------------------------
// Fuzz-style robustness: random and truncated byte slices must never panic.
// ---------------------------------------------------------------------------

func TestNoPanicOnRandomInput(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Unmarshal PANICKED on random input: %v", r)
		}
	}()
	rng := rand.New(rand.NewSource(0xA5A5A5A5)) //nolint:gosec // deterministic fuzz seed
	for i := range 20000 {
		n := rng.Intn(64)
		b := make([]byte, n)
		_, _ = rng.Read(b)
		// Bias a fraction toward a valid header so the decoder gets past
		// header() and exercises the element/content paths.
		if i%3 == 0 && n >= 4 {
			b[0], b[1], b[2], b[3] = 0x03, 0x01, 0x6A, 0x00
		}
		_, _ = wbxml.Unmarshal(b) // error is fine; a panic is not.
	}
}

// TestNoPanicOnTruncatedValidStream feeds every proper prefix of the spec's
// valid golden stream to Unmarshal. Each must either succeed or return an
// error, but never panic.
func TestNoPanicOnTruncatedValidStream(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("Unmarshal PANICKED on a truncated valid stream: %v", r)
		}
	}()
	for i := range len(specExampleBytes) + 1 {
		_, _ = wbxml.Unmarshal(specExampleBytes[:i])
	}
}

// FuzzUnmarshalNoPanic is the go-native fuzz entry point; it asserts Unmarshal
// never panics and that whatever it accepts re-Marshals to bytes that decode
// to the same structure (no lossy round-trip on accepted inputs).
func FuzzUnmarshalNoPanic(f *testing.F) {
	f.Add(specExampleBytes)
	f.Add([]byte{0x03, 0x01, 0x6A, 0x00, 0x05})
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, data []byte) {
		el, err := wbxml.Unmarshal(data)
		if err != nil {
			return // rejecting malformed input is correct.
		}
		// Accepted input: re-encoding and re-decoding must be stable.
		enc, merr := wbxml.Marshal(el)
		if merr != nil {
			t.Fatalf("Marshal of accepted tree failed: %v", merr)
		}
		again, derr := wbxml.Unmarshal(enc)
		if derr != nil {
			t.Fatalf("re-Unmarshal of own output failed: %v", derr)
		}
		if !equalTree(t, el, again) {
			t.Fatalf("accepted input not stable under Marshal/Unmarshal")
		}
	})
}

// TestMBUintOverflowRejected verifies a 5-byte mb_u_int32 whose value overflows
// 2^32-1 is rejected at the integer layer rather than silently wrapping. Per
// WBXML 1.3 ([WBXML1.2], referenced by [MS-ASWBXML]) the type is a 32-bit
// unsigned integer; a 5-byte encoding that exceeds 32 bits is malformed.
func TestMBUintOverflowRejected(t *testing.T) {
	// hdr + switch to AirSyncBase + Body+content + OPAQUE + an overflowing length
	// (FF FF FF FF 7F encodes 0x7FFFFFFFF, > 2^32-1).
	data := []byte{0x03, 0x01, 0x6A, 0x00, 0x00, 0x11, 0x4A, 0xC3, 0xFF, 0xFF, 0xFF, 0xFF, 0x7F}
	if _, err := wbxml.Unmarshal(data); err == nil {
		t.Fatal("expected an error for an mb_u_int32 that overflows 32 bits")
	}
}

// ---------------------------------------------------------------------------
// Marshal-side guards.
// ---------------------------------------------------------------------------

func TestMarshalNilRoot(t *testing.T) {
	if _, err := wbxml.Marshal(nil); err == nil {
		t.Fatal("expected error marshaling nil root")
	}
}

func TestMarshalUnknownTag(t *testing.T) {
	// 0x00FF is not present in tables.go (no AirSync token 0xFF); Name() is "".
	if _, err := wbxml.Marshal(wbxml.Empty(wbxml.Tag(0x00FF))); err == nil {
		t.Fatal("expected error marshaling unknown tag")
	}
}

// TestMultiByteOpaqueLength forces an mb_u_int32 longer than one byte: an
// opaque payload of 200 bytes (> 0x7F) must encode its length as two
// continuation bytes (0x81 0x48 = 200) per the WBXML 1.3 mb_u_int32 rule (7
// bits/byte, high bit set on all but the last), and round-trip intact.
func TestMultiByteOpaqueLength(t *testing.T) {
	payload := bytes.Repeat([]byte{0xAB}, 200)
	enc, err := wbxml.Marshal(wbxml.Opaque(wbxml.TagAirSyncBaseBody, payload))
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	// 200 = 0b11001000 -> mb_u_int32 0x81 0x48.
	if !bytes.Contains(enc, []byte{0xC3, 0x81, 0x48}) {
		t.Errorf("expected OPAQUE with 2-byte length 0x81 0x48 in encoding")
	}
	dec, err := wbxml.Unmarshal(enc)
	if err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if !bytes.Equal(dec.Bytes(), payload) {
		t.Fatalf("200-byte opaque payload did not round-trip")
	}
}

// TestDOMAccessors exercises the navigation helpers on a decoded tree so the
// public Element API (Append/Child/ChildrenWith/ChildText) is covered against
// a known shape.
func TestDOMAccessors(t *testing.T) {
	root := wbxml.Node(wbxml.TagFolderHierarchyChanges).Append(
		wbxml.Text(wbxml.TagFolderHierarchyServerId, "1"),
		wbxml.Text(wbxml.TagFolderHierarchyServerId, "2"),
		wbxml.Text(wbxml.TagFolderHierarchyDisplayName, "Inbox"),
	)
	if got := root.Child(wbxml.TagFolderHierarchyServerId); got == nil || got.Str() != "1" {
		t.Errorf("Child: want first ServerId=1, got %v", got)
	}
	if got := root.Child(wbxml.TagFolderHierarchyType); got != nil {
		t.Errorf("Child(absent): want nil, got %v", got)
	}
	if got := root.ChildrenWith(wbxml.TagFolderHierarchyServerId); len(got) != 2 {
		t.Errorf("ChildrenWith: want 2 ServerId, got %d", len(got))
	}
	if got := root.ChildText(wbxml.TagFolderHierarchyDisplayName); got != "Inbox" {
		t.Errorf("ChildText: want Inbox, got %q", got)
	}
	if got := root.ChildText(wbxml.TagFolderHierarchyType); got != "" {
		t.Errorf("ChildText(absent): want empty, got %q", got)
	}
}

// TestErrMalformedIsExported confirms malformed-input errors wrap the public
// sentinel so callers can errors.Is them.
func TestErrMalformedIsExported(t *testing.T) {
	_, err := wbxml.Unmarshal([]byte{0x02})
	if err == nil || !errors.Is(err, wbxml.ErrMalformed) {
		t.Fatalf("want ErrMalformed, got %v", err)
	}
}
