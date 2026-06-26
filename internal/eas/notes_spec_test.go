package eas_test

import (
	"regexp"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for the Notes class ([MS-ASNOTE]). The Notes folder is
// IMAP-backed; tests drive the EAS Sync protocol and assert the server's
// responses against the spec.

// notesHarness brings up a daemon with the Notes module enabled and a Notes
// mailbox, returning the harness and the Notes collection's ServerId.
func notesHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t, harnessOpts{
		mailboxes: []string{"Notes"},
		modules:   "  notes: true\n",
	})
	// [MS-ASCMD] 2.2.3.186.2: a Notes folder is advertised with Type 10.
	coll := h.folderOfType("10")
	return h, coll
}

// TestNotes_FolderAdvertisedAsNotesClass verifies that, with the Notes module on,
// FolderSync advertises a Notes-class folder (Type 10) per [MS-ASCMD] FolderSync
// (2.2.1.5) and the Type enumeration (2.2.3.186.2).
func TestNotes_FolderAdvertisedAsNotesClass(t *testing.T) {
	h := newHarness(t, harnessOpts{mailboxes: []string{"Notes"}, modules: "  notes: true\n"})
	var found bool
	for _, f := range h.folderSync() {
		if f.typ == "10" {
			found = true
		}
	}
	if !found {
		t.Fatalf("FolderSync advertised no Type-10 (Notes) folder")
	}
}

// TestNotes_SyncRendersNotesClassElements verifies that a note returned by Sync
// carries the Notes-class elements with the values and formats required by
// [MS-ASNOTE] section 2.2.2.
func TestNotes_SyncRendersNotesClassElements(t *testing.T) {
	h, coll := notesHarness(t)

	// Fixture: a note stored in the Notes folder.
	const subject = "Shopping list"
	const bodyText = "Milk, eggs, bread."
	h.imapAppend("Notes", "Subject: "+subject+"\r\n"+
		"Date: Mon, 01 Jun 2026 12:00:00 +0000\r\n"+
		"Content-Type: text/plain; charset=utf-8\r\n\r\n"+
		bodyText+"\r\n")

	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	adds := rc.Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd)
	if len(adds) != 1 {
		t.Fatalf("expected 1 note Add, got %d", len(adds))
	}
	ad := adds[0].Child(wbxml.TagAirSyncApplicationData)
	if ad == nil {
		t.Fatal("note Add has no ApplicationData")
	}

	// [MS-ASNOTE] 2.2.2.6 Subject: the subject of the note.
	if got := ad.ChildText(wbxml.TagNotesSubject); got != subject {
		t.Errorf("Subject = %q, want %q", got, subject)
	}

	// [MS-ASNOTE] 2.2.2.5 MessageClass: required; MUST be "IPM.StickyNote" or
	// "IPM.StickyNote.*".
	mc := ad.ChildText(wbxml.TagNotesMessageClass)
	if mc != "IPM.StickyNote" && !regexp.MustCompile(`^IPM\.StickyNote\..+$`).MatchString(mc) {
		t.Errorf("MessageClass = %q, want IPM.StickyNote or IPM.StickyNote.* ([MS-ASNOTE] 2.2.2.5)", mc)
	}

	// [MS-ASNOTE] 2.2.2.1 Body: airsyncbase:Body with Type in {1,2,3} and, in a
	// Sync response, a required Data child.
	body := ad.Child(wbxml.TagAirSyncBaseBody)
	if body == nil {
		t.Fatal("note has no airsyncbase:Body ([MS-ASNOTE] 2.2.2.1)")
	}
	switch body.ChildText(wbxml.TagAirSyncBaseType) {
	case "1", "2", "3":
	default:
		t.Errorf("Body Type = %q, want 1, 2 or 3 ([MS-ASNOTE] 2.2.2.1)", body.ChildText(wbxml.TagAirSyncBaseType))
	}
	if body.Child(wbxml.TagAirSyncBaseData) == nil {
		t.Error("Body has no Data child (required in Sync response, [MS-ASNOTE] 2.2.2.1)")
	}

	// [MS-ASNOTE] 2.2.2.4 LastModifiedDate: a Compact DateTime ([MS-ASDTYPE]
	// 2.7.2): year month day "T" hour minute seconds "Z" — i.e. yyyyMMddTHHmmssZ,
	// with no separators and no fractional seconds.
	lmd := ad.ChildText(wbxml.TagNotesLastModifiedDate)
	if lmd == "" {
		t.Error("LastModifiedDate missing ([MS-ASNOTE] 2.2.2.4)")
	} else if !regexp.MustCompile(`^\d{8}T\d{6}Z$`).MatchString(lmd) {
		t.Errorf("LastModifiedDate = %q, want Compact DateTime yyyyMMddTHHmmssZ ([MS-ASDTYPE] 2.7.2)", lmd)
	}
}

// TestNotes_MultipleNotesEachConform verifies that across a spread of notes —
// normal, empty-subject, and long-body — every returned item carries a
// spec-valid MessageClass and a Body ([MS-ASNOTE] 2.2.2.1, 2.2.2.5).
func TestNotes_MultipleNotesEachConform(t *testing.T) {
	h, coll := notesHarness(t)
	notes := []struct{ subject, body string }{
		{"Groceries", "Milk and eggs"},
		{"", "A note with no subject"},
		{"Long", "x x x x x x x x x x x x x x x x x x x x x x x x x x"},
	}
	for _, n := range notes {
		h.imapAppend("Notes", "Subject: "+n.subject+"\r\n"+
			"Date: Mon, 01 Jun 2026 12:00:00 +0000\r\n"+
			"Content-Type: text/plain; charset=utf-8\r\n\r\n"+n.body+"\r\n")
	}

	key := h.prime(coll)
	adds := h.syncCollection(coll, key).Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd)
	if len(adds) != len(notes) {
		t.Fatalf("got %d note Adds, want %d", len(adds), len(notes))
	}
	mcRe := regexp.MustCompile(`^IPM\.StickyNote(\..+)?$`)
	for _, a := range adds {
		ad := a.Child(wbxml.TagAirSyncApplicationData)
		if mc := ad.ChildText(wbxml.TagNotesMessageClass); !mcRe.MatchString(mc) {
			t.Errorf("MessageClass = %q, want IPM.StickyNote[.*] ([MS-ASNOTE] 2.2.2.5)", mc)
		}
		if ad.Child(wbxml.TagAirSyncBaseBody) == nil {
			t.Error("note Add missing airsyncbase:Body")
		}
	}
}

// TestNotes_InvalidMessageClassNormalized verifies that a note created with a
// MessageClass outside the spec's allowed set is still reported with a legal
// MessageClass ("IPM.StickyNote" or "IPM.StickyNote.*") on read — the server must
// not surface an illegal MessageClass ([MS-ASNOTE] 2.2.2.5).
func TestNotes_InvalidMessageClassNormalized(t *testing.T) {
	h, coll := notesHarness(t)
	key := h.prime(coll)
	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "n1"),
		wbxml.Node(wbxml.TagAirSyncApplicationData,
			wbxml.Text(wbxml.TagNotesSubject, "Bad class"),
			wbxml.Text(wbxml.TagNotesMessageClass, "IPM.Note.NotAStickyNote"),
			wbxml.Node(wbxml.TagAirSyncBaseBody,
				wbxml.Text(wbxml.TagAirSyncBaseType, "1"),
				wbxml.Text(wbxml.TagAirSyncBaseData, "body"))))
	h.syncCollection(coll, key, add)

	key2 := h.prime(coll)
	mc := h.syncCollection(coll, key2).Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).
		Child(wbxml.TagAirSyncApplicationData).ChildText(wbxml.TagNotesMessageClass)
	if mc != "IPM.StickyNote" && !regexp.MustCompile(`^IPM\.StickyNote\..+$`).MatchString(mc) {
		t.Errorf("MessageClass = %q, want IPM.StickyNote[.*] ([MS-ASNOTE] 2.2.2.5)", mc)
	}
}

// TestNotes_CreateViaSyncAdd verifies the client-create flow: a Sync Add with a
// Notes-class ApplicationData is acknowledged with a ServerId + Status 1
// ([MS-ASCMD] 2.2.1.21, [MS-ASNOTE] 3.1.5.3) and the note is then retrievable.
func TestNotes_CreateViaSyncAdd(t *testing.T) {
	h, coll := notesHarness(t)
	key := h.prime(coll)

	const subject = "Call dentist"
	const bodyText = "Book a cleaning."
	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "client-1"),
		wbxml.Node(wbxml.TagAirSyncApplicationData,
			wbxml.Text(wbxml.TagNotesSubject, subject),
			wbxml.Text(wbxml.TagNotesMessageClass, "IPM.StickyNote"),
			wbxml.Node(wbxml.TagAirSyncBaseBody,
				wbxml.Text(wbxml.TagAirSyncBaseType, "1"),
				wbxml.Text(wbxml.TagAirSyncBaseData, bodyText),
			),
		),
	)
	rc := h.syncCollection(coll, key, add)

	// [MS-ASCMD] 2.2.1.21: a client Add is acknowledged in Responses with the
	// ClientId echoed, Status 1, and a server-assigned ServerId.
	resp := rc.Child(wbxml.TagAirSyncResponses)
	if resp == nil {
		t.Fatal("Sync Add produced no Responses element")
	}
	ackAdd := resp.Child(wbxml.TagAirSyncAdd)
	if got := ackAdd.ChildText(wbxml.TagAirSyncClientId); got != "client-1" {
		t.Errorf("Add Response ClientId = %q, want client-1", got)
	}
	if got := ackAdd.ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Errorf("Add Response Status = %q, want 1", got)
	}
	if ackAdd.ChildText(wbxml.TagAirSyncServerId) == "" {
		t.Error("Add Response has no ServerId")
	}

	// The created note must now be retrievable with the same subject/body.
	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	var foundSubject string
	for _, a := range rc2.Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd) {
		ad := a.Child(wbxml.TagAirSyncApplicationData)
		if ad.ChildText(wbxml.TagNotesSubject) == subject {
			foundSubject = subject
			if got := ad.Child(wbxml.TagAirSyncBaseBody).ChildText(wbxml.TagAirSyncBaseData); got != bodyText {
				t.Errorf("created note Body = %q, want %q", got, bodyText)
			}
		}
	}
	if foundSubject == "" {
		t.Errorf("created note %q not returned by a subsequent Sync", subject)
	}
}
