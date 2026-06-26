package eas_test

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	goimap "github.com/emersion/go-imap/v2"

	"imap-activesync/internal/eas/wbxml"
)

// Branch-coverage conformance for the Mail / transport / misc surface: folder
// classification (FolderSync Type), attachment transfer-decoding, SendMail MIME
// framing + Sent-save failure, mail search edge paths, Sync flag toggles, the
// write-side VTIMEZONE (DST), and the HTTP transport (OPTIONS / discovery /
// response framing). Every expectation is cited to spec; failure paths are driven
// by faulting the in-memory backend (test infrastructure), never by stubbing the
// daemon.

// ---- foldersync.go: folderType / hasAttr ----

// TestFolderSync_TypeFromSpecialUseAttrs verifies that FolderSync classifies
// mailboxes by their RFC 6154 SPECIAL-USE attributes (the hasAttr arms of
// folderType): \Sent → Type 5, \Drafts → Type 3, \Trash → Type 4 (Deleted Items),
// \Junk and \Archive → Type 12 (user mail) ([MS-ASCMD] 2.2.3.186.3). The mailbox
// display names here are deliberately NOT the well-known English names, so a match
// can only come from the SPECIAL-USE attribute, not the display-name fallback.
func TestFolderSync_TypeFromSpecialUseAttrs(t *testing.T) {
	h := newHarness(t, harnessOpts{specialMailboxes: map[string]goimap.MailboxAttr{
		"Gesendet":     goimap.MailboxAttrSent,    // German "Sent"
		"Entwuerfe":    goimap.MailboxAttrDrafts,  // German "Drafts"
		"Papierkorb":   goimap.MailboxAttrTrash,   // German "Trash"
		"Unerwuenscht": goimap.MailboxAttrJunk,    // German "Junk"
		"Archiv":       goimap.MailboxAttrArchive, // German "Archive"
	}})

	typeByName := map[string]string{}
	for _, f := range h.folderSync() {
		typeByName[f.display] = f.typ
	}
	want := map[string]string{
		"Gesendet":     "5",  // Sent ([MS-ASCMD] 2.2.3.186.3)
		"Entwuerfe":    "3",  // Drafts (DEFAULT_DRAFTS)
		"Papierkorb":   "4",  // Deleted Items (Trash maps to the Deleted folder type)
		"Unerwuenscht": "12", // user-created mail
		"Archiv":       "12", // user-created mail
	}
	for name, wantType := range want {
		if got := typeByName[name]; got != wantType {
			t.Errorf("SPECIAL-USE folder %q classified as Type %q, want %q", name, got, wantType)
		}
	}
}

// TestFolderSync_TypeFromDisplayNameFallback verifies the display-name fallback
// arms of folderType for servers that do NOT advertise SPECIAL-USE: "Sent Items"
// → 5, "Drafts" → 3, "Trash" → 4 (Deleted), "Junk" → 12 ([MS-ASCMD] 2.2.3.186.3).
// These mailboxes carry no SPECIAL-USE attr, so only the name match can apply.
func TestFolderSync_TypeFromDisplayNameFallback(t *testing.T) {
	h := newHarness(t, harnessOpts{mailboxes: []string{"Sent Items", "Drafts", "Trash", "Junk"}})

	typeByName := map[string]string{}
	for _, f := range h.folderSync() {
		typeByName[f.display] = f.typ
	}
	want := map[string]string{
		"Sent Items": "5",  // Sent
		"Drafts":     "3",  // Drafts
		"Trash":      "4",  // Deleted Items
		"Junk":       "12", // user-created mail
	}
	for name, wantType := range want {
		if got := typeByName[name]; got != wantType {
			t.Errorf("display-name folder %q classified as Type %q, want %q", name, got, wantType)
		}
	}
}

// ---- itemoperations.go: decodeTransfer ----

// fetchAttachmentData runs a Sync to discover an attachment's FileReference, then
// ItemOperations-Fetches it and returns the decoded attachment bytes.
func fetchAttachmentData(t *testing.T, h *harness, inbox string) []byte {
	t.Helper()
	key := h.prime(inbox)
	rc := h.syncWith(inbox, key, plainBodyPreference())
	ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	atts := ad.Child(wbxml.TagAirSyncBaseAttachments)
	if atts == nil {
		t.Fatal("Sync advertised no Attachments")
	}
	fileRef := atts.Child(wbxml.TagAirSyncBaseAttachment).ChildText(wbxml.TagAirSyncBaseFileReference)
	if fileRef == "" {
		t.Fatal("attachment carried no FileReference")
	}
	req := wbxml.Node(wbxml.TagItemOperationsItemOperations,
		wbxml.Node(wbxml.TagItemOperationsFetch,
			wbxml.Text(wbxml.TagItemOperationsStore, "Mailbox"),
			wbxml.Text(wbxml.TagAirSyncBaseFileReference, fileRef)))
	resp := h.post("ItemOperations", req)
	props := resp.Child(wbxml.TagItemOperationsResponse).Child(wbxml.TagItemOperationsFetch).
		Child(wbxml.TagItemOperationsProperties)
	raw, err := base64.StdEncoding.DecodeString(props.ChildText(wbxml.TagItemOperationsData))
	if err != nil {
		t.Fatalf("Fetch Data not base64: %v", err)
	}
	return raw
}

// TestItemOperations_DecodeTransferEncodings covers decodeTransfer's non-quoted-
// printable arms: a 7bit part (default arm, returned verbatim) and a base64 part
// (decoded). For each, the bytes the device receives must equal the original part
// content ([MS-ASCMD] 2.2.1.10 Fetch; [MS-ASAIRS] attachment data).
func TestItemOperations_DecodeTransferEncodings(t *testing.T) {
	cases := []struct {
		name     string
		encoding string
		partBody string // exact transfer-encoded bytes placed in the part
		want     string // expected decoded bytes
	}{
		{"7bit", "7bit", "plain seven bit text", "plain seven bit text"},
		{"base64", "base64", "aGVsbG8gd29ybGQ=", "hello world"}, // "hello world"
		// Invalid base64 ("@@@@" are not base64 alphabet) cannot be decoded; the
		// daemon falls back to returning the raw bytes verbatim rather than dropping
		// the part (decodeTransfer's base64-error arm).
		{"bad-base64", "base64", "@@@@", "@@@@"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, inbox := emailHarness(t)
			msg := "From: a@example.com\r\nTo: b@example.com\r\nSubject: enc\r\n" +
				"MIME-Version: 1.0\r\n" +
				"Content-Type: multipart/mixed; boundary=\"bb\"\r\n\r\n" +
				"--bb\r\nContent-Type: text/plain\r\n\r\nbody\r\n" +
				"--bb\r\nContent-Type: application/octet-stream; name=\"a.bin\"\r\n" +
				"Content-Disposition: attachment; filename=\"a.bin\"\r\n" +
				"Content-Transfer-Encoding: " + tc.encoding + "\r\n\r\n" +
				tc.partBody + "\r\n--bb--\r\n"
			h.imapAppend("INBOX", msg)

			got := fetchAttachmentData(t, h, inbox)
			if string(got) != tc.want {
				t.Errorf("%s attachment decoded to %q, want %q", tc.encoding, string(got), tc.want)
			}
		})
	}
}

// ---- sendmail.go: mimeBytes / hasPrefixFold / saveToSent ----

// TestSendMail_InlineMimeIsTransmitted covers mimeBytes' inline-string arm: the
// device sends <Mime> as an inline WBXML string (STR_I) rather than an OPAQUE
// blob. The daemon must still relay the exact message bytes ([MS-ASCMD] 2.2.1.17).
// The message also carries a sub-prefix-length header line ("Cc:") to drive
// hasPrefixFold's short-input arm (len(line) < len("bcc:")).
func TestSendMail_InlineMimeIsTransmitted(t *testing.T) {
	h := newHarness(t, harnessOpts{smtp: true})

	// "Cc:" is shorter than the "bcc:" prefix, exercising hasPrefixFold's length
	// guard; it has no addresses, so it adds no recipients.
	mime := "From: test-user@example.com\r\n" +
		"To: bob@example.com\r\n" +
		"Cc:\r\n" +
		"Subject: Inline\r\n\r\n" +
		"sent as inline string\r\n"

	req := wbxml.Node(wbxml.TagComposeMailSendMail,
		wbxml.Text(wbxml.TagComposeMailClientId, "s1"),
		wbxml.Text(wbxml.TagComposeMailMime, mime)) // inline string, not Opaque
	resp, err := h.postRaw("SendMail", req)
	if err != nil {
		t.Fatalf("SendMail: %v", err)
	}
	if resp != nil {
		t.Errorf("SendMail success must be empty, got <%s>", resp.Tag.Name())
	}
	sink := h.smtp.snapshot()
	if !sink.received {
		t.Fatal("SMTP server received nothing for an inline-Mime SendMail")
	}
	if !strings.Contains(string(sink.data), "sent as inline string") {
		t.Errorf("transmitted body missing the inline message text; got %q", string(sink.data))
	}
	if !sameSet(sink.rcpt, []string{"bob@example.com"}) {
		t.Errorf("RCPT TO = %v, want [bob@example.com] (the empty Cc adds none)", sink.rcpt)
	}
}

// TestSendMail_SaveToSentFailureIsTolerated covers saveToSent's error arm: a Sent
// folder is recorded in the hierarchy (Type 5), but the underlying IMAP mailbox is
// removed before SendMail, so the APPEND fails. Per [MS-ASCMD] 2.2.1.17 the save is
// best-effort: the SMTP relay still succeeds and SendMail returns empty success
// despite the failed Sent copy.
func TestSendMail_SaveToSentFailureIsTolerated(t *testing.T) {
	h := newHarness(t, harnessOpts{mailboxes: []string{"Sent"}, smtp: true})
	_ = h.folderOfType("5") // advertise + record the Sent folder (Type 5) in the store

	// Remove the Sent mailbox on the IMAP backend after it was recorded: the
	// daemon will resolve "Sent" from its hierarchy but the APPEND has no target.
	if err := h.user.Delete("Sent"); err != nil {
		t.Fatalf("delete Sent mailbox: %v", err)
	}

	mime := "From: test-user@example.com\r\nTo: bob@example.com\r\nSubject: x\r\n\r\nbody\r\n"
	req := wbxml.Node(wbxml.TagComposeMailSendMail,
		wbxml.Text(wbxml.TagComposeMailClientId, "s1"),
		wbxml.Empty(wbxml.TagComposeMailSaveInSentItems),
		wbxml.Opaque(wbxml.TagComposeMailMime, []byte(mime)))
	resp, err := h.postRaw("SendMail", req)
	if err != nil {
		t.Fatalf("SendMail: %v", err)
	}
	// The relay itself succeeds and the (failed) Sent save is swallowed.
	if resp != nil {
		t.Errorf("SendMail returned a Status despite a best-effort Sent-save failure; want empty success")
	}
	if !h.smtp.snapshot().received {
		t.Error("SMTP relay did not occur even though only the Sent save should fail")
	}
}

// ---- search.go: imapSearch ----

// TestSearch_MailboxMultiTermAndEmpty exercises additional imapSearch paths: a
// multi-word free-text query (tokenized into several ANDed TEXT keys) that matches,
// and a search over an empty mailbox (zero results). Neither server advertises
// SEARCH=FUZZY, so the unranked path is taken ([MS-ASCMD] 2.2.1.16).
func TestSearch_MailboxMultiTermAndEmpty(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Quarterly budget review", "the numbers look good")
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Lunch", "noon?")

	// Multi-term: both words must match (ANDed TEXT keys).
	total, subjects := mailboxSearch(h, inbox, "budget review")
	if total != 1 || !contains(subjects, "Quarterly budget review") {
		t.Errorf("multi-term search 'budget review' = %d %v, want 1 (Quarterly budget review)", total, subjects)
	}

	// Empty mailbox: a search there returns zero results without error.
	empty := h.folderOfType("12") // the Archive folder (user mail), seeded with nothing
	zeroTotal, _ := mailboxSearch(h, empty, "anything")
	if zeroTotal != 0 {
		t.Errorf("search over an empty mailbox = %d results, want 0", zeroTotal)
	}
}

// ---- syncwrite.go: applyFlags ----

// TestSync_ToggleReadAndFlag covers applyFlags' remaining arms: clearing Read
// (Read=0 → STORE -\Seen) and both setting and clearing the follow-up Flag
// (\Flagged). The backend flags are read directly over IMAP to confirm the STORE
// the daemon issued ([MS-ASEMAIL] 2.2.2.58 Read; 2.2.2.34 Flag).
func TestSync_ToggleReadAndFlag(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "Toggle", "hello")

	key := h.prime(inbox)
	rc := h.syncCollection(inbox, key)
	add := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd)
	sid := add.ChildText(wbxml.TagAirSyncServerId)
	k := rc.ChildText(wbxml.TagAirSyncSyncKey)

	uid := func() uint32 { // the single message's UID on the backend
		for u := range h.imapFlags("INBOX") {
			return u
		}
		t.Fatal("INBOX has no messages")
		return 0
	}()

	// 1) Mark read (add \Seen), then mark unread (Read=0 → del \Seen).
	k = h.syncCollection(inbox, k,
		wbxml.Node(wbxml.TagAirSyncChange, wbxml.Text(wbxml.TagAirSyncServerId, sid),
			wbxml.Node(wbxml.TagAirSyncApplicationData, wbxml.Text(wbxml.TagEmailRead, "1")))).
		ChildText(wbxml.TagAirSyncSyncKey)
	if !flagsContain(h.imapFlags("INBOX")[uid], goimap.FlagSeen) {
		t.Fatal("after Read=1 the message is not \\Seen on the backend")
	}
	k = h.syncCollection(inbox, k,
		wbxml.Node(wbxml.TagAirSyncChange, wbxml.Text(wbxml.TagAirSyncServerId, sid),
			wbxml.Node(wbxml.TagAirSyncApplicationData, wbxml.Text(wbxml.TagEmailRead, "0")))).
		ChildText(wbxml.TagAirSyncSyncKey)
	if flagsContain(h.imapFlags("INBOX")[uid], goimap.FlagSeen) {
		t.Error("after Read=0 the message is still \\Seen on the backend (clear arm not applied)")
	}

	// 2) Set the follow-up flag (non-empty Flag → add \Flagged).
	k = h.syncCollection(inbox, k,
		wbxml.Node(wbxml.TagAirSyncChange, wbxml.Text(wbxml.TagAirSyncServerId, sid),
			wbxml.Node(wbxml.TagAirSyncApplicationData,
				wbxml.Node(wbxml.TagEmailFlag, wbxml.Text(wbxml.TagEmailStatus, "2"))))).
		ChildText(wbxml.TagAirSyncSyncKey)
	if !flagsContain(h.imapFlags("INBOX")[uid], goimap.FlagFlagged) {
		t.Error("after setting Flag the message is not \\Flagged on the backend")
	}

	// 3) Clear the flag (empty Flag element → del \Flagged).
	h.syncCollection(inbox, k,
		wbxml.Node(wbxml.TagAirSyncChange, wbxml.Text(wbxml.TagAirSyncServerId, sid),
			wbxml.Node(wbxml.TagAirSyncApplicationData, wbxml.Empty(wbxml.TagEmailFlag))))
	if flagsContain(h.imapFlags("INBOX")[uid], goimap.FlagFlagged) {
		t.Error("after clearing Flag the message is still \\Flagged on the backend (clear arm not applied)")
	}
}

// ---- vtimezone.go: writeVTimezone (DST) ----

// TestCalendar_WriteVTimezoneEmitsDST covers writeVTimezone's DST arm: an event
// created via Sync with a DST-zone TimeZone blob (America/New_York) must be stored
// in CalDAV with a VTIMEZONE that carries BOTH a STANDARD and a DAYLIGHT
// subcomponent ([MS-ASCAL] 2.2.2.44 Timezone; RFC 5545 VTIMEZONE).
//
// The NY TimeZone blob is captured from the daemon's own read-side rendering of a
// NY-anchored event (a self-consistent black-box round-trip), then replayed on the
// write side.
func TestCalendar_WriteVTimezoneEmitsDST(t *testing.T) {
	h, coll := calendarHarness(t)

	// Capture the EAS TimeZone blob the daemon emits for a New_York event.
	h.cal.seedRaw("seed", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:seed@x\r\nDTSTAMP:20260601T000000Z\r\n"+
		"DTSTART;TZID=America/New_York:20260801T120000\r\n"+
		"DTEND;TZID=America/New_York:20260801T130000\r\nSUMMARY:Seed\r\n"+
		"END:VEVENT\r\nEND:VCALENDAR\r\n")
	seedKey := h.prime(coll)
	seedRC := h.syncCollection(coll, seedKey)
	seedAD := seedRC.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	nyBlob := seedAD.ChildText(wbxml.TagCalendarTimezone)
	if nyBlob == "" || nyBlob == utcTimezoneBlob() {
		t.Fatalf("did not capture a DST TimeZone blob from the NY seed event (got %q)", nyBlob)
	}

	// Create a NEW event carrying that NY blob; the daemon must store a VTIMEZONE
	// with DST.
	key := h.prime(coll)
	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "ny1"),
		calAppData(
			wbxml.TagCalendarTimezone, nyBlob,
			wbxml.TagCalendarSubject, "NY write",
			wbxml.TagCalendarStartTime, "20260801T160000Z", // noon EDT
			wbxml.TagCalendarEndTime, "20260801T170000Z",
		))
	rc := h.syncCollection(coll, key, add)
	if got := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Fatalf("Add Status = %q, want 1", got)
	}

	ev, ok := h.cal.findComp("NY write")
	if !ok {
		t.Fatal("stored CalDAV holds no 'NY write' event")
	}
	// DTSTART must be tagged with the America/New_York TZID (local storage).
	if tzid := ev.Props.Get("DTSTART").Params.Get("TZID"); tzid != "America/New_York" {
		t.Errorf("DTSTART TZID = %q, want America/New_York", tzid)
	}
	// The calendar object must carry a VTIMEZONE for that zone with STANDARD + DAYLIGHT.
	var std, day bool
	for _, obj := range h.cal.all() {
		for _, c := range obj.Data.Children {
			if c.Name != "VTIMEZONE" {
				continue
			}
			if p := c.Props.Get("TZID"); p == nil || p.Value != "America/New_York" {
				continue
			}
			for _, sub := range c.Children {
				switch sub.Name {
				case "STANDARD":
					std = true
				case "DAYLIGHT":
					day = true
				}
			}
		}
	}
	if !std || !day {
		t.Errorf("VTIMEZONE(America/New_York) STANDARD=%v DAYLIGHT=%v, want both true (DST arm)", std, day)
	}
}

// ---- server.go: handleOptions / Handler / writeWBXML ----

// TestTransport_OptionsWithoutAuthIs401 covers handleOptions' unauthenticated arm:
// an OPTIONS request with no Authorization is challenged with 401 + WWW-Authenticate
// ([MS-ASHTTP] 2.2.1.1.2).
func TestTransport_OptionsWithoutAuthIs401(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodOptions,
		h.baseURL+"/Microsoft-Server-ActiveSync", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("OPTIONS: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("unauthenticated OPTIONS = HTTP %d, want 401", resp.StatusCode)
	}
	if resp.Header.Get("WWW-Authenticate") == "" {
		t.Error("401 OPTIONS missing WWW-Authenticate challenge ([MS-ASHTTP] 2.2.1.1.2)")
	}
}

// TestTransport_HealthEndpoint covers the /health mux arm of Handler: a plain GET
// returns 200 with the JSON status document (used by liveness probes).
func TestTransport_HealthEndpoint(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, h.baseURL+"/health", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /health: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/health = HTTP %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Errorf("/health Content-Type = %q, want application/json", ct)
	}
}
