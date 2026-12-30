package eas_test

import (
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for the Email class ([MS-ASEMAIL]) and the mail-related
// commands of [MS-ASCMD] (Sync, MoveItems). Backed by an in-memory IMAP server.

// dateTimeRe matches the [MS-ASDTYPE] 2.3 dateTime form YYYY-MM-DDTHH:MM:SS[.MSS]Z.
var dateTimeRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,3})?Z$`)

func emailHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t, harnessOpts{mailboxes: []string{"Archive"}})
	// [MS-ASCMD] 2.2.3.186.2: the Inbox is advertised with Type 2.
	return h, h.folderOfType("2")
}

func seedEmail(h *harness, mailbox, from, to, subject, body string) {
	hdrs := ""
	if from != "" {
		hdrs += "From: " + from + "\r\n"
	}
	if to != "" {
		hdrs += "To: " + to + "\r\n"
	}
	if subject != "" {
		hdrs += "Subject: " + subject + "\r\n"
	}
	h.imapAppend(mailbox, hdrs+
		"Date: Mon, 01 Jun 2026 12:00:00 +0000\r\n"+
		"Content-Type: text/plain; charset=utf-8\r\n\r\n"+
		body+"\r\n")
}

// TestEmail_InboxAdvertised verifies FolderSync advertises the Inbox as Type 2
// ([MS-ASCMD] 2.2.1.5, 2.2.3.186.2).
func TestEmail_InboxAdvertised(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	var found bool
	for _, f := range h.folderSync() {
		if f.typ == "2" {
			found = true
		}
	}
	if !found {
		t.Fatal("FolderSync advertised no Type-2 (Inbox) folder")
	}
}

// TestEmail_SyncRendersEmailClassElements verifies the Email-class elements
// returned for a message match [MS-ASEMAIL] in value and format.
func TestEmail_SyncRendersEmailClassElements(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "Quarterly report", "See attached numbers.")

	key := h.prime(inbox)
	rc := h.syncWith(inbox, key, plainBodyPreference())
	adds := rc.Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd)
	if len(adds) != 1 {
		t.Fatalf("expected 1 email Add, got %d", len(adds))
	}
	ad := adds[0].Child(wbxml.TagAirSyncApplicationData)

	// [MS-ASEMAIL] 2.2.2.75.1 Subject.
	if got := ad.ChildText(wbxml.TagEmailSubject); got != "Quarterly report" {
		t.Errorf("Subject = %q, want %q", got, "Quarterly report")
	}
	// [MS-ASEMAIL] 2.2.2.28 From / 2.2.2.64 To: RFC 2822 addresses.
	if got := ad.ChildText(wbxml.TagEmailFrom); !strings.Contains(got, "alice@example.com") {
		t.Errorf("From = %q, want it to contain alice@example.com", got)
	}
	if got := ad.ChildText(wbxml.TagEmailTo); !strings.Contains(got, "bob@example.com") {
		t.Errorf("To = %q, want it to contain bob@example.com", got)
	}
	// [MS-ASEMAIL] 2.2.2.24 DateReceived: dateTime ([MS-ASDTYPE] 2.3).
	if got := ad.ChildText(wbxml.TagEmailDateReceived); !dateTimeRe.MatchString(got) {
		t.Errorf("DateReceived = %q, want dateTime YYYY-MM-DDTHH:MM:SS[.MSS]Z ([MS-ASDTYPE] 2.3)", got)
	}
	// [MS-ASEMAIL] 2.2.2.58 Read: boolean 0/1.
	switch got := ad.ChildText(wbxml.TagEmailRead); got {
	case "0", "1":
	default:
		t.Errorf("Read = %q, want 0 or 1 ([MS-ASEMAIL] 2.2.2.56)", got)
	}
	// airsyncbase:Body requested via BodyPreference must be returned with Data
	// ([MS-ASAIRS] 2.2.2.9).
	body := ad.Child(wbxml.TagAirSyncBaseBody)
	if body == nil || body.Child(wbxml.TagAirSyncBaseData) == nil {
		t.Error("requested airsyncbase:Body/Data not returned")
	}
}

// TestEmail_SyncRendersVariedMessages exercises a spread of message shapes —
// well-formed, edge, and questionable — and asserts the per-message rendering the
// spec implies for each. (Per the data-variety rule: not just the happy path.)
func TestEmail_SyncRendersVariedMessages(t *testing.T) {
	cases := []struct {
		name    string
		from    string
		to      string
		subject string
		body    string
		// expectations
		wantSubject string // exact expected Subject value
		wantBody    string // exact expected Body Data
	}{
		{
			name: "plain ascii", from: "alice@example.com", to: "bob@example.com",
			subject: "Hello", body: "Hi there.",
			wantSubject: "Hello", wantBody: "Hi there.",
		},
		{
			name: "missing subject header", from: "alice@example.com", to: "bob@example.com",
			subject: "", body: "No subject here.",
			// [MS-ASEMAIL] 2.2.2.75.1 Subject is optional; absent header -> empty subject.
			wantSubject: "", wantBody: "No subject here.",
		},
		{
			name: "utf8 subject", from: "alice@example.com", to: "bob@example.com",
			subject: "=?utf-8?B?Q2Fmw6k=?=", body: "decoded?",
			// RFC 2047 encoded-word MUST be decoded for display: "Café".
			wantSubject: "Café", wantBody: "decoded?",
		},
		{
			name: "empty body", from: "alice@example.com", to: "bob@example.com",
			subject: "Just a subject", body: "",
			wantSubject: "Just a subject", wantBody: "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, inbox := emailHarness(t)
			seedEmail(h, "INBOX", tc.from, tc.to, tc.subject, tc.body)
			key := h.prime(inbox)
			rc := h.syncWith(inbox, key, plainBodyPreference())
			adds := rc.Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd)
			if len(adds) != 1 {
				t.Fatalf("expected 1 Add, got %d", len(adds))
			}
			ad := adds[0].Child(wbxml.TagAirSyncApplicationData)
			if got := ad.ChildText(wbxml.TagEmailSubject); got != tc.wantSubject {
				t.Errorf("Subject = %q, want %q", got, tc.wantSubject)
			}
			// DateReceived must always be a valid dateTime regardless of the message.
			if got := ad.ChildText(wbxml.TagEmailDateReceived); !dateTimeRe.MatchString(got) {
				t.Errorf("DateReceived = %q, want dateTime ([MS-ASDTYPE] 2.3)", got)
			}
			body := ad.Child(wbxml.TagAirSyncBaseBody)
			if body == nil {
				t.Fatal("no airsyncbase:Body returned")
			}
			if got := body.ChildText(wbxml.TagAirSyncBaseData); !strings.Contains(got, tc.wantBody) {
				t.Errorf("Body = %q, want it to contain %q", got, tc.wantBody)
			}
		})
	}
}

// TestEmail_SyncFromUserCreatedFolder verifies mail renders from any mail folder,
// not only the Inbox: a user-created folder advertises as Type 12 ([MS-ASCMD]
// 2.2.3.186.2) and its messages sync the same Email-class way.
func TestEmail_SyncFromUserCreatedFolder(t *testing.T) {
	h := newHarness(t, harnessOpts{mailboxes: []string{"Archive"}})
	archive := h.folderOfType("12")
	seedEmail(h, "Archive", "alice@example.com", "bob@example.com", "Archived note", "kept")

	key := h.prime(archive)
	rc := h.syncCollection(archive, key)
	adds := rc.Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd)
	if len(adds) != 1 {
		t.Fatalf("expected 1 Add from Archive, got %d", len(adds))
	}
	if got := adds[0].Child(wbxml.TagAirSyncApplicationData).ChildText(wbxml.TagEmailSubject); got != "Archived note" {
		t.Errorf("Subject = %q, want Archived note", got)
	}
}

// TestEmail_SanitizesHostileSubject verifies the daemon sanitizes hostile backend
// data: a Subject carrying a NUL and an invalid UTF-8 byte is rendered as valid,
// NUL-free UTF-8 (so the WBXML stays well-formed and the value is safe). NUL must
// not survive, since a WBXML inline string would otherwise be truncated.
func TestEmail_SanitizesHostileSubject(t *testing.T) {
	h, inbox := emailHarness(t)
	// Subject with an embedded NUL (\x00) and an invalid UTF-8 byte (\xff).
	raw := "From: a@example.com\r\nTo: b@example.com\r\n" +
		"Subject: Bad\x00\xffSubject\r\n" +
		"Date: Mon, 01 Jun 2026 12:00:00 +0000\r\n" +
		"Content-Type: text/plain; charset=utf-8\r\n\r\nbody\r\n"
	h.imapAppend("INBOX", raw)

	key := h.prime(inbox)
	rc := h.syncWith(inbox, key, plainBodyPreference())
	subj := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).
		Child(wbxml.TagAirSyncApplicationData).ChildText(wbxml.TagEmailSubject)

	if strings.ContainsRune(subj, 0) {
		t.Errorf("Subject still contains a NUL: %q", subj)
	}
	if !utf8.ValidString(subj) {
		t.Errorf("Subject is not valid UTF-8: %q", subj)
	}
	// The legible part of the subject must survive (not truncated at the NUL).
	if !strings.Contains(subj, "Bad") || !strings.Contains(subj, "Subject") {
		t.Errorf("Subject lost legible content (truncated?): %q", subj)
	}
}

// TestEmail_InvalidSyncKeyRejected verifies the negative path: a Sync with a
// SyncKey that does not match the collection's state is rejected with Status 3
// (Invalid synchronization key) per [MS-ASCMD] 2.2.3.177.17.
func TestEmail_InvalidSyncKeyRejected(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "x", "y")
	h.prime(inbox) // establishes key "1"; "999" is therefore invalid

	rc := h.syncCollection(inbox, "999")
	if got := rc.ChildText(wbxml.TagAirSyncStatus); got != "3" {
		t.Errorf("Sync with bad SyncKey: Status = %q, want 3 (Invalid synchronization key, [MS-ASCMD] 2.2.3.177.17)", got)
	}
}

// TestEmail_MarkReadViaSyncChange verifies that a client Change setting
// email:Read=1 is honored: a later Sync reports the message as read
// ([MS-ASCMD] 2.2.3.24 Change, [MS-ASEMAIL] 2.2.2.58 Read).
func TestEmail_MarkReadViaSyncChange(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "Unread mail", "hello")

	key := h.prime(inbox)
	rc := h.syncCollection(inbox, key)
	add := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd)
	sid := add.ChildText(wbxml.TagAirSyncServerId)
	if add.Child(wbxml.TagAirSyncApplicationData).ChildText(wbxml.TagEmailRead) != "0" {
		t.Fatalf("precondition: seeded mail should be unread (Read=0)")
	}
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		wbxml.Node(wbxml.TagAirSyncApplicationData, wbxml.Text(wbxml.TagEmailRead, "1")))
	h.syncCollection(inbox, newKey, change)

	// Re-read from scratch; the message must now be Read=1.
	key2 := h.prime(inbox)
	rc2 := h.syncCollection(inbox, key2)
	got := rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).
		Child(wbxml.TagAirSyncApplicationData).ChildText(wbxml.TagEmailRead)
	if got != "1" {
		t.Errorf("after Change Read=1, Sync reports Read=%q, want 1", got)
	}
}

// TestEmail_DeleteViaSyncDelete verifies a client Delete removes the item: it is
// absent from a subsequent Sync ([MS-ASCMD] 2.2.3.25 Delete).
func TestEmail_DeleteViaSyncDelete(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "Delete me", "bye")

	key := h.prime(inbox)
	rc := h.syncCollection(inbox, key)
	sid := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	del := wbxml.Node(wbxml.TagAirSyncDelete, wbxml.Text(wbxml.TagAirSyncServerId, sid))
	h.syncCollection(inbox, newKey, del)

	key2 := h.prime(inbox)
	rc2 := h.syncCollection(inbox, key2)
	if cmds := rc2.Child(wbxml.TagAirSyncCommands); cmds != nil {
		if n := len(cmds.ChildrenWith(wbxml.TagAirSyncAdd)); n != 0 {
			t.Errorf("after Delete, Sync still returns %d item(s), want 0", n)
		}
	}
}

// TestEmail_MoveItems verifies MoveItems moves a message between folders: the
// response carries Status 3 (Success) and the item moves from source to
// destination ([MS-ASCMD] 2.2.1.10, Status (MoveItems) value 3).
func TestEmail_MoveItems(t *testing.T) {
	h, inbox := emailHarness(t)
	archive := h.folderOfType("12") // user-created mail folder
	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "Move me", "relocate")

	key := h.prime(inbox)
	rc := h.syncCollection(inbox, key)
	sid := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	h.prime(archive) // establish destination sync state

	move := wbxml.Node(wbxml.TagMoveMoveItems,
		wbxml.Node(wbxml.TagMoveMove,
			wbxml.Text(wbxml.TagMoveSrcMsgId, sid),
			wbxml.Text(wbxml.TagMoveSrcFldId, inbox),
			wbxml.Text(wbxml.TagMoveDstFldId, archive)))
	resp := h.post("MoveItems", move)
	r := resp.Child(wbxml.TagMoveResponse)
	if got := r.ChildText(wbxml.TagMoveStatus); got != "3" {
		t.Errorf("MoveItems Status = %q, want 3 (Success) ([MS-ASCMD] Status (MoveItems))", got)
	}

	// Source no longer has it.
	srcKey := h.prime(inbox)
	if cmds := h.syncCollection(inbox, srcKey).Child(wbxml.TagAirSyncCommands); cmds != nil {
		if n := len(cmds.ChildrenWith(wbxml.TagAirSyncAdd)); n != 0 {
			t.Errorf("after move, source Inbox still has %d item(s), want 0", n)
		}
	}
	// Destination now has it.
	dstKey := h.prime(archive)
	dstAdds := 0
	if cmds := h.syncCollection(archive, dstKey).Child(wbxml.TagAirSyncCommands); cmds != nil {
		dstAdds = len(cmds.ChildrenWith(wbxml.TagAirSyncAdd))
	}
	if dstAdds != 1 {
		t.Errorf("after move, destination has %d item(s), want 1", dstAdds)
	}
}

// TestEmail_ApplicationDataElementOrder pins the [MS-ASEMAIL] schema element
// order (section 6.1 XSD sequence; section 4 examples). iOS enforces this order
// and re-primes (loops) on an out-of-sequence message, so the emitted order must
// be a subsequence of the canonical schema order — verified here end to end.
func TestEmail_ApplicationDataElementOrder(t *testing.T) {
	h, inbox := emailHarness(t)
	h.imapAppend("INBOX", "From: alice@example.com\r\n"+
		"To: bob@example.com\r\n"+
		"Cc: carol@example.com\r\n"+
		"Reply-To: alice-replies@example.com\r\n"+
		"Subject: Ordered\r\n"+
		"Date: Mon, 01 Jun 2026 12:00:00 +0000\r\n"+
		"Content-Type: text/plain; charset=utf-8\r\n\r\nbody\r\n")

	key := h.prime(inbox)
	rc := h.syncCollection(inbox, key)
	ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	if ad == nil {
		t.Fatal("no ApplicationData in Add")
	}
	got := make([]wbxml.Tag, 0, len(ad.Children))
	for _, c := range ad.Children {
		got = append(got, c.Tag)
	}
	// Canonical Exchange/Z-Push streamer order (what iOS accepts; the [MS-ASEMAIL]
	// XSD and §4 example disagree with each other and with this). Optional elements
	// may be absent → the emitted order must be a subsequence.
	canonical := []wbxml.Tag{
		wbxml.TagEmailTo, wbxml.TagEmailCc, wbxml.TagEmailFrom, wbxml.TagEmailSubject,
		wbxml.TagEmailThreadTopic, wbxml.TagEmailDateReceived, wbxml.TagEmailDisplayTo,
		wbxml.TagEmailImportance, wbxml.TagEmailRead, wbxml.TagEmailMessageClass,
		wbxml.TagEmailReplyTo, wbxml.TagEmailInternetCPID, wbxml.TagAirSyncBaseBody,
		wbxml.TagAirSyncBaseAttachments, wbxml.TagEmailContentClass, wbxml.TagEmailFlag,
		wbxml.TagAirSyncBaseNativeBodyType,
	}
	ci := 0
	for _, g := range got {
		for ci < len(canonical) && canonical[ci] != g {
			ci++
		}
		if ci >= len(canonical) {
			names := make([]string, 0, len(got))
			for _, x := range got {
				names = append(names, x.Name())
			}
			t.Fatalf("ApplicationData element %q is out of [MS-ASEMAIL] schema order; emitted: %s", g.Name(), strings.Join(names, " "))
		}
		ci++
	}
	// The fields that make a mail render must all be present.
	for _, must := range []wbxml.Tag{wbxml.TagEmailTo, wbxml.TagEmailFrom, wbxml.TagEmailSubject, wbxml.TagEmailDateReceived, wbxml.TagEmailMessageClass, wbxml.TagEmailContentClass, wbxml.TagAirSyncBaseBody} {
		if ad.Child(must) == nil {
			t.Errorf("ApplicationData missing required element %q", must.Name())
		}
	}
}

// TestEmail_AttachmentSchema verifies the Attachment element a Sync advertises
// carries only children defined by the [MS-ASAIRS] 2.2.2.7 Attachment type, in
// schema order. ContentType is NOT a child of Attachment (it belongs to Body /
// BodyPart, [MS-ASAIRS] 2.2.2.22); emitting it produces a malformed Attachment
// that iOS rejects, dropping the whole Sync batch and forcing a re-prime.
func TestEmail_AttachmentSchema(t *testing.T) {
	h, inbox := emailHarness(t)
	h.imapAppend("INBOX", attachmentMessage)

	key := h.prime(inbox)
	rc := h.syncWith(inbox, key, plainBodyPreference())
	ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	atts := ad.Child(wbxml.TagAirSyncBaseAttachments)
	if atts == nil {
		t.Fatal("Sync did not advertise an Attachments element ([MS-ASAIRS] 2.2.2.6)")
	}
	att := atts.Child(wbxml.TagAirSyncBaseAttachment)
	if att == nil {
		t.Fatal("Attachments has no Attachment child")
	}

	// [MS-ASAIRS] 2.2.2.7: Attachment children, in schema order. ContentType is
	// deliberately absent from this set.
	allowed := []wbxml.Tag{
		wbxml.TagAirSyncBaseDisplayName, wbxml.TagAirSyncBaseFileReference,
		wbxml.TagAirSyncBaseMethod, wbxml.TagAirSyncBaseEstimatedDataSize,
		wbxml.TagAirSyncBaseContentId, wbxml.TagAirSyncBaseIsInline,
	}
	pos := make(map[wbxml.Tag]int, len(allowed))
	for i, tg := range allowed {
		pos[tg] = i
	}
	last := -1
	for _, c := range att.Children {
		if c.Tag == wbxml.TagAirSyncBaseContentType {
			t.Fatalf("Attachment emits ContentType, which is not an [MS-ASAIRS] 2.2.2.7 Attachment child")
		}
		i, ok := pos[c.Tag]
		if !ok {
			t.Fatalf("Attachment emits %q, not an [MS-ASAIRS] 2.2.2.7 Attachment child", c.Tag.Name())
		}
		if i < last {
			t.Fatalf("Attachment child %q is out of [MS-ASAIRS] schema order", c.Tag.Name())
		}
		last = i
	}
	// The fields a client needs to fetch the attachment must be present.
	for _, must := range []wbxml.Tag{wbxml.TagAirSyncBaseDisplayName, wbxml.TagAirSyncBaseFileReference, wbxml.TagAirSyncBaseMethod, wbxml.TagAirSyncBaseEstimatedDataSize} {
		if att.Child(must) == nil {
			t.Errorf("Attachment missing required element %q", must.Name())
		}
	}
}

// TestEmail_LargeHeaderBlockNeverLeaksIntoSummary verifies that a message whose
// transport headers exceed bodyFetchHeadroom (>32 KiB, e.g. large DKIM/ARC/
// Received chains) still delivers the actual message body as the truncated
// summary instead of leaking "Return-Path: ..." headers.
func TestEmail_LargeHeaderBlockNeverLeaksIntoSummary(t *testing.T) {
	h, inbox := emailHarness(t)
	var b strings.Builder
	b.WriteString("Return-Path: <bounce@example.com>\r\n")
	for range 450 {
		b.WriteString("Received: from mx-relay-01.example.com by mx-edge-02.example.com with ESMTPS; Mon, 01 Jun 2026 12:00:00 +0000\r\n")
	}
	b.WriteString("From: alice@example.com\r\n")
	b.WriteString("To: bob@example.com\r\n")
	b.WriteString("Subject: Huge headers\r\n")
	b.WriteString("Date: Mon, 01 Jun 2026 12:00:00 +0000\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n")
	b.WriteString("Actual message summary text.\r\n")
	h.imapAppend("INBOX", b.String())

	key := h.prime(inbox)
	rc := h.syncRawCollection(wbxml.Node(wbxml.TagAirSyncCollection,
		wbxml.Text(wbxml.TagAirSyncSyncKey, key),
		wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
		wbxml.Node(wbxml.TagAirSyncOptions,
			wbxml.Node(wbxml.TagAirSyncBaseBodyPreference,
				wbxml.Text(wbxml.TagAirSyncBaseType, "1"),
				wbxml.Text(wbxml.TagAirSyncBaseTruncationSize, "512")))))
	ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	data := ad.Child(wbxml.TagAirSyncBaseBody).ChildText(wbxml.TagAirSyncBaseData)
	if strings.Contains(data, "Return-Path") || strings.Contains(data, "Received:") {
		t.Fatalf("summary leaked transport headers: %q", data)
	}
	if !strings.Contains(data, "Actual message summary text.") {
		t.Errorf("summary missing real body text, got: %q", data)
	}
}
