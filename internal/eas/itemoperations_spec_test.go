package eas_test

import (
	"encoding/base64"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for ItemOperations Fetch ([MS-ASCMD] 2.2.1.10): the
// device retrieves an attachment by the FileReference that Sync advertised.

// attachmentMessage is a multipart/mixed message with one text part and one
// base64 attachment (decoded content == "hello world").
const attachmentMessage = "From: alice@example.com\r\n" +
	"To: bob@example.com\r\n" +
	"Subject: With attachment\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=\"b1\"\r\n" +
	"\r\n" +
	"--b1\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"\r\n" +
	"See attached.\r\n" +
	"--b1\r\n" +
	"Content-Type: application/octet-stream; name=\"data.bin\"\r\n" +
	"Content-Disposition: attachment; filename=\"data.bin\"\r\n" +
	"Content-Transfer-Encoding: base64\r\n" +
	"\r\n" +
	"aGVsbG8gd29ybGQ=\r\n" + // "hello world"
	"--b1--\r\n"

// TestItemOperations_FetchAttachmentReturnsDecodedData verifies that a Sync
// advertises the attachment with a FileReference, and ItemOperations Fetch on
// that reference returns the attachment's content (Status 1, Data base64 of the
// decoded part) and its content type.
func TestItemOperations_FetchAttachmentReturnsDecodedData(t *testing.T) {
	h, inbox := emailHarness(t)
	h.imapAppend("INBOX", attachmentMessage)

	// Sync (with a body preference) to obtain the attachment FileReference.
	key := h.prime(inbox)
	rc := h.syncWith(inbox, key, plainBodyPreference())
	ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	atts := ad.Child(wbxml.TagAirSyncBaseAttachments)
	if atts == nil {
		t.Fatal("Sync did not advertise an Attachments element ([MS-ASAIRS] 2.2.2.6)")
	}
	att := atts.Child(wbxml.TagAirSyncBaseAttachment)
	fileRef := att.ChildText(wbxml.TagAirSyncBaseFileReference)
	if fileRef == "" {
		t.Fatal("attachment has no FileReference")
	}

	// Fetch the attachment by FileReference.
	req := wbxml.Node(wbxml.TagItemOperationsItemOperations,
		wbxml.Node(wbxml.TagItemOperationsFetch,
			wbxml.Text(wbxml.TagItemOperationsStore, "Mailbox"),
			wbxml.Text(wbxml.TagAirSyncBaseFileReference, fileRef)))
	resp := h.post("ItemOperations", req)

	if got := resp.ChildText(wbxml.TagItemOperationsStatus); got != "1" {
		t.Fatalf("ItemOperations Status = %q, want 1", got)
	}
	fetch := resp.Child(wbxml.TagItemOperationsResponse).Child(wbxml.TagItemOperationsFetch)
	if fetch == nil {
		t.Fatal("ItemOperations response has no Fetch")
	}
	if got := fetch.ChildText(wbxml.TagItemOperationsStatus); got != "1" {
		t.Errorf("Fetch Status = %q, want 1", got)
	}
	// The returned FileReference must echo the requested one.
	if got := fetch.ChildText(wbxml.TagAirSyncBaseFileReference); got != fileRef {
		t.Errorf("Fetch FileReference = %q, want %q", got, fileRef)
	}
	props := fetch.Child(wbxml.TagItemOperationsProperties)
	if got := props.ChildText(wbxml.TagAirSyncBaseContentType); got != "application/octet-stream" {
		t.Errorf("ContentType = %q, want application/octet-stream", got)
	}
	// Data is base64 of the decoded part; decoding it yields the original bytes.
	raw, err := base64.StdEncoding.DecodeString(props.ChildText(wbxml.TagItemOperationsData))
	if err != nil {
		t.Fatalf("Data is not valid base64: %v", err)
	}
	if string(raw) != "hello world" {
		t.Errorf("decoded attachment = %q, want %q", string(raw), "hello world")
	}
}

// TestItemOperations_FetchUnknownReferenceFails verifies the fail path: a Fetch
// for a bogus FileReference returns a non-success Status (not Status 1).
func TestItemOperations_FetchUnknownReferenceFails(t *testing.T) {
	h, _ := emailHarness(t)

	req := wbxml.Node(wbxml.TagItemOperationsItemOperations,
		wbxml.Node(wbxml.TagItemOperationsFetch,
			wbxml.Text(wbxml.TagItemOperationsStore, "Mailbox"),
			wbxml.Text(wbxml.TagAirSyncBaseFileReference, "9:999:9")))
	resp := h.post("ItemOperations", req)

	fetch := resp.Child(wbxml.TagItemOperationsResponse).Child(wbxml.TagItemOperationsFetch)
	if fetch == nil {
		t.Fatal("ItemOperations response has no Fetch")
	}
	if got := fetch.ChildText(wbxml.TagItemOperationsStatus); got == "1" {
		t.Errorf("Fetch of unknown FileReference returned Status 1 (success); want a failure status")
	}
}

// TestItemOperations_FetchByLongID verifies that a full-item Fetch using the
// search:LongId returned by Search succeeds with Status 1, echoes search:LongId,
// and returns the message Properties ([MS-ASCMD] 2.2.1.10 / 4.10.3.4).
func TestItemOperations_FetchByLongID(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "Findable needle", "secret body")

	searchResp := h.post("Search", wbxml.Node(wbxml.TagSearchSearch,
		wbxml.Node(wbxml.TagSearchStore,
			wbxml.Text(wbxml.TagSearchName, "Mailbox"),
			wbxml.Node(wbxml.TagSearchQuery,
				wbxml.Node(wbxml.TagSearchAnd,
					wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
					wbxml.Text(wbxml.TagSearchFreeText, "needle"),
				)))))
	storeEl := searchResp.Child(wbxml.TagSearchResponse).Child(wbxml.TagSearchStore)
	res := storeEl.Child(wbxml.TagSearchResult)
	if res == nil {
		t.Fatal("Search returned no Result")
	}
	longID := res.ChildText(wbxml.TagSearchLongId)
	if longID == "" {
		t.Fatal("Search Result had empty LongId")
	}

	req := wbxml.Node(wbxml.TagItemOperationsItemOperations,
		wbxml.Node(wbxml.TagItemOperationsFetch,
			wbxml.Text(wbxml.TagItemOperationsStore, "Mailbox"),
			wbxml.Text(wbxml.TagSearchLongId, longID)))
	resp := h.post("ItemOperations", req)
	if got := resp.ChildText(wbxml.TagItemOperationsStatus); got != "1" {
		t.Fatalf("ItemOperations Status = %q, want 1", got)
	}
	fetch := resp.Child(wbxml.TagItemOperationsResponse).Child(wbxml.TagItemOperationsFetch)
	if fetch == nil {
		t.Fatal("ItemOperations response has no Fetch")
	}
	if got := fetch.ChildText(wbxml.TagItemOperationsStatus); got != "1" {
		t.Fatalf("Fetch(LongId) Status = %q, want 1", got)
	}
	if got := fetch.ChildText(wbxml.TagSearchLongId); got != longID {
		t.Errorf("Fetch(LongId) echoed LongId = %q, want %q", got, longID)
	}
	props := fetch.Child(wbxml.TagItemOperationsProperties)
	if props == nil || props.ChildText(wbxml.TagEmailSubject) != "Findable needle" {
		t.Errorf("Fetch(LongId) Properties missing expected subject")
	}
}

// TestItemOperations_FetchByLongID_RejectsMalformedAndMissing verifies the
// reject paths for search:LongId Fetch ([MS-ASCMD] 2.2.3.177.8): malformed
// LongIds return Status 2 (protocol error) and unknown collections or missing
// UIDs return Status 3 (server miss), echoing search:LongId cleanly.
func TestItemOperations_FetchByLongID_RejectsMalformedAndMissing(t *testing.T) {
	h, inbox := emailHarness(t)

	cases := []struct {
		name       string
		longID     string
		wantStatus string
	}{
		{"no_colon", "notalongid", "2"},
		{"empty_collection", ":42", "2"},
		{"non_numeric_uid", inbox + ":notanumber", "2"},
		{"zero_uid", inbox + ":0", "2"},
		{"unknown_collection", "9999:1", "3"},
		{"missing_uid", inbox + ":99999", "3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := wbxml.Node(wbxml.TagItemOperationsItemOperations,
				wbxml.Node(wbxml.TagItemOperationsFetch,
					wbxml.Text(wbxml.TagItemOperationsStore, "Mailbox"),
					wbxml.Text(wbxml.TagSearchLongId, tc.longID)))
			resp := h.post("ItemOperations", req)
			fetch := resp.Child(wbxml.TagItemOperationsResponse).Child(wbxml.TagItemOperationsFetch)
			if fetch == nil {
				t.Fatal("ItemOperations response has no Fetch")
			}
			if got := fetch.ChildText(wbxml.TagItemOperationsStatus); got != tc.wantStatus {
				t.Errorf("Fetch(LongId=%q) Status = %q, want %s", tc.longID, got, tc.wantStatus)
			}
			if got := fetch.ChildText(wbxml.TagSearchLongId); got != tc.longID {
				t.Errorf("Fetch(LongId=%q) echoed LongId = %q", tc.longID, got)
			}
		})
	}
}
