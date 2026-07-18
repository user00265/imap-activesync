package eas_test

import (
	"encoding/base64"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance broadening ItemOperations coverage ([MS-ASCMD]
// 2.2.1.10): a quoted-printable attachment Fetch (exercising the transfer-decode
// path), a full-item (ServerId) Fetch, and an EmptyFolderContents request. All
// assertions derive from the spec status model, not from emitted bytes.

// qpAttachmentMessage is a multipart/mixed message whose attachment uses
// Content-Transfer-Encoding: quoted-printable. The decoded payload is the ASCII
// text "café =" (the QP "=C3=A9" is U+00E9, "=3D" is '=').
const qpAttachmentMessage = "From: alice@example.com\r\n" +
	"To: bob@example.com\r\n" +
	"Subject: QP attachment\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: multipart/mixed; boundary=\"qp\"\r\n" +
	"\r\n" +
	"--qp\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"\r\n" +
	"Body.\r\n" +
	"--qp\r\n" +
	"Content-Type: text/plain; name=\"note.txt\"\r\n" +
	"Content-Disposition: attachment; filename=\"note.txt\"\r\n" +
	"Content-Transfer-Encoding: quoted-printable\r\n" +
	"\r\n" +
	"caf=C3=A9 =3D\r\n" +
	"--qp--\r\n"

// TestItemOperations_FetchQuotedPrintableAttachment verifies that a Fetch of a
// quoted-printable attachment returns its transfer-decoded bytes (Status 1, Data
// = base64 of the decoded text). [MS-ASCMD] 2.2.1.10 Fetch returns the item's
// data; the bridge decodes Content-Transfer-Encoding before base64-wrapping it.
// This exercises decodeTransfer's quoted-printable branch.
func TestItemOperations_FetchQuotedPrintableAttachment(t *testing.T) {
	h, inbox := emailHarness(t)
	h.imapAppend("INBOX", qpAttachmentMessage)

	key := h.prime(inbox)
	rc := h.syncWith(inbox, key, plainBodyPreference())
	ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	atts := ad.Child(wbxml.TagAirSyncBaseAttachments)
	if atts == nil {
		t.Fatal("Sync did not advertise an Attachments element ([MS-ASAIRS] 2.2.2.6)")
	}
	fileRef := atts.Child(wbxml.TagAirSyncBaseAttachment).ChildText(wbxml.TagAirSyncBaseFileReference)
	if fileRef == "" {
		t.Fatal("attachment has no FileReference")
	}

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
	props := fetch.Child(wbxml.TagItemOperationsProperties)
	raw, err := base64.StdEncoding.DecodeString(props.ChildText(wbxml.TagItemOperationsData))
	if err != nil {
		t.Fatalf("Data is not valid base64: %v", err)
	}
	// Quoted-printable must be decoded: "caf=C3=A9 =3D" -> "café =".
	if want := "café ="; string(raw) != want {
		t.Errorf("decoded QP attachment = %q, want %q (decodeTransfer must decode quoted-printable)", string(raw), want)
	}
}

// TestItemOperations_FetchByServerIdReturnsItem verifies a full-item Fetch (no
// FileReference, using Store/CollectionId/ServerId) retrieves the message's
// properties — the ItemOperations analogue of a Sync Fetch ([MS-ASCMD] 2.2.1.10).
func TestItemOperations_FetchByServerIdReturnsItem(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "Hello", "Plain body.")

	// Sync to learn a real ServerId for the message.
	key := h.prime(inbox)
	rc := h.syncWith(inbox, key, plainBodyPreference())
	add := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd)
	serverID := add.ChildText(wbxml.TagAirSyncServerId)
	if serverID == "" {
		t.Fatal("Sync Add returned no ServerId")
	}

	req := wbxml.Node(wbxml.TagItemOperationsItemOperations,
		wbxml.Node(wbxml.TagItemOperationsFetch,
			wbxml.Text(wbxml.TagItemOperationsStore, "Mailbox"),
			wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
			wbxml.Text(wbxml.TagAirSyncServerId, serverID)))
	resp := h.post("ItemOperations", req)

	if got := resp.ChildText(wbxml.TagItemOperationsStatus); got != "1" {
		t.Fatalf("ItemOperations Status = %q, want 1", got)
	}
	fetch := resp.Child(wbxml.TagItemOperationsResponse).Child(wbxml.TagItemOperationsFetch)
	if fetch == nil {
		t.Fatal("ItemOperations response has no Fetch element")
	}
	if got := fetch.ChildText(wbxml.TagItemOperationsStatus); got != "1" {
		t.Fatalf("Fetch Status = %q, want 1 (item exists)", got)
	}
	if got := fetch.ChildText(wbxml.TagAirSyncServerId); got != serverID {
		t.Errorf("Fetch ServerId = %q, want %q", got, serverID)
	}
	props := fetch.Child(wbxml.TagItemOperationsProperties)
	if props == nil {
		t.Fatal("full-item Fetch returned no Properties")
	}
	if got := props.ChildText(wbxml.TagEmailSubject); got != "Hello" {
		t.Errorf("fetched Subject = %q, want %q", got, "Hello")
	}
}

// TestItemOperations_FetchMissingItemIsServerMiss verifies a full-item Fetch for a
// ServerId that resolves to no message is a server-side miss (Status 3), not a
// protocol error (Status 2) — the request itself was well-formed.
func TestItemOperations_FetchMissingItemIsServerMiss(t *testing.T) {
	h, inbox := emailHarness(t)
	req := wbxml.Node(wbxml.TagItemOperationsItemOperations,
		wbxml.Node(wbxml.TagItemOperationsFetch,
			wbxml.Text(wbxml.TagItemOperationsStore, "Mailbox"),
			wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
			wbxml.Text(wbxml.TagAirSyncServerId, inbox+":999999")))
	resp := h.post("ItemOperations", req)
	fetch := resp.Child(wbxml.TagItemOperationsResponse).Child(wbxml.TagItemOperationsFetch)
	if fetch == nil {
		t.Fatal("no Fetch element")
	}
	if got := fetch.ChildText(wbxml.TagItemOperationsStatus); got != "3" {
		t.Errorf("missing-item Fetch Status = %q, want 3 (server miss, not protocol error)", got)
	}
}

// TestItemOperations_EmptyFolderContentsDeletesAll verifies EmptyFolderContents
// actually removes every message from the folder and reports per-op Status 1
// ([MS-ASCMD] 2.2.1.10). Returning Status 1 without deleting would be a false
// success.
func TestItemOperations_EmptyFolderContentsDeletesAll(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "bob@example.com", "One", "Body.")
	seedEmail(h, "INBOX", "b@example.com", "bob@example.com", "Two", "Body.")
	if n := len(h.imapMessages("INBOX")); n != 2 {
		t.Fatalf("precondition: Inbox has %d messages, want 2", n)
	}

	req := wbxml.Node(wbxml.TagItemOperationsItemOperations,
		wbxml.Node(wbxml.TagItemOperationsEmptyFolderContents,
			wbxml.Text(wbxml.TagItemOperationsStore, "Mailbox"),
			wbxml.Text(wbxml.TagAirSyncCollectionId, inbox)))
	resp := h.post("ItemOperations", req)

	if got := resp.ChildText(wbxml.TagItemOperationsStatus); got != "1" {
		t.Errorf("top-level Status = %q, want 1", got)
	}
	ef := resp.Child(wbxml.TagItemOperationsResponse).Child(wbxml.TagItemOperationsEmptyFolderContents)
	if ef == nil {
		t.Fatal("no EmptyFolderContents response element")
	}
	if got := ef.ChildText(wbxml.TagItemOperationsStatus); got != "1" {
		t.Errorf("EmptyFolderContents Status = %q, want 1", got)
	}
	if n := len(h.imapMessages("INBOX")); n != 0 {
		t.Errorf("Inbox still has %d messages after EmptyFolderContents; want 0 (false success otherwise)", n)
	}
}

// TestItemOperations_EmptyFolderDeleteSubFoldersRejected verifies the unsupported
// DeleteSubFolders option is rejected (Status 3) rather than silently ignored
// while reporting success. Status 3 (server error) is more accurate than Status 2
// (protocol error) for a valid spec option that the backend cannot fulfil
// ([MS-ASCMD] 2.2.3.177.8).
func TestItemOperations_EmptyFolderDeleteSubFoldersRejected(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "bob@example.com", "Keep", "Body.")

	req := wbxml.Node(wbxml.TagItemOperationsItemOperations,
		wbxml.Node(wbxml.TagItemOperationsEmptyFolderContents,
			wbxml.Text(wbxml.TagItemOperationsStore, "Mailbox"),
			wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
			wbxml.Node(wbxml.TagItemOperationsOptions,
				wbxml.Node(wbxml.TagItemOperationsDeleteSubFolders))))
	resp := h.post("ItemOperations", req)

	ef := resp.Child(wbxml.TagItemOperationsResponse).Child(wbxml.TagItemOperationsEmptyFolderContents)
	if ef == nil {
		t.Fatal("no EmptyFolderContents response element")
	}
	if got := ef.ChildText(wbxml.TagItemOperationsStatus); got != "3" {
		t.Errorf("DeleteSubFolders Status = %q, want 3 (server error — unsupported option)", got)
	}
	if n := len(h.imapMessages("INBOX")); n != 1 {
		t.Errorf("Inbox lost messages on a rejected request: have %d, want 1 preserved", n)
	}
}
