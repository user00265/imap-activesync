package eas_test

import (
	"strconv"
	"strings"
	"testing"

	goimap "github.com/emersion/go-imap/v2"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for SmartReply / SmartForward ([MS-ASCMD] 2.2.1.20 /
// 2.2.1.19). Both relay the device's MIME like SendMail and additionally flag the
// referenced original message: SmartReply marks it \Answered, SmartForward marks
// it $Forwarded. The flags are verified by reading them back over IMAP.

const flagForwarded goimap.Flag = "$Forwarded"

func uidOf(t *testing.T, serverID string) uint32 {
	t.Helper()
	i := strings.LastIndex(serverID, ":")
	if i < 0 {
		t.Fatalf("ServerId %q has no UID segment", serverID)
	}
	n, err := strconv.Atoi(serverID[i+1:])
	if err != nil {
		t.Fatalf("ServerId %q UID not numeric: %v", serverID, err)
	}
	return uint32(n) // #nosec G115 -- test ServerId UIDs are small positive ints
}

// smartCompose issues a SmartReply or SmartForward referencing a Source, with an
// optional MIME body.
func smartCompose(h *harness, cmd, srcColl, srcItem, mime string) (*wbxml.Element, error) {
	tag := wbxml.TagComposeMailSmartReply
	if cmd == "SmartForward" {
		tag = wbxml.TagComposeMailSmartForward
	}
	root := wbxml.Node(tag, wbxml.Text(wbxml.TagComposeMailClientId, "sc1"))
	if srcColl != "" {
		root.Append(wbxml.Node(wbxml.TagComposeMailSource,
			wbxml.Text(wbxml.TagComposeMailFolderId, srcColl),
			wbxml.Text(wbxml.TagComposeMailItemId, srcItem)))
	}
	if mime != "" {
		root.Append(wbxml.Opaque(wbxml.TagComposeMailMime, []byte(mime)))
	}
	return h.postRaw(cmd, root)
}

const replyMime = "From: test-user@example.com\r\nTo: alice@example.com\r\nSubject: Re: hi\r\n\r\nreplying\r\n"

// TestSmartReply_RelaysAndMarksSourceAnswered verifies a SmartReply relays the
// message and sets \Answered on the original ([MS-ASCMD] 2.2.1.20).
func TestSmartReply_RelaysAndMarksSourceAnswered(t *testing.T) {
	h := newHarness(t, harnessOpts{smtp: true})
	inbox := h.folderOfType("2")
	sid := seedAndGetServerID(t, h, inbox, "Original")

	resp, err := smartCompose(h, "SmartReply", inbox, sid, replyMime)
	if err != nil {
		t.Fatalf("SmartReply: %v", err)
	}
	if resp != nil {
		t.Errorf("SmartReply success must be empty, got <%s>", resp.Tag.Name())
	}
	if !h.smtp.snapshot().received {
		t.Error("SmartReply did not relay the message to SMTP")
	}
	flags := h.imapFlags("INBOX")[uidOf(t, sid)]
	if !flagsContain(flags, goimap.FlagAnswered) {
		t.Errorf("source flags = %v, want it to contain \\Answered after SmartReply", flags)
	}
}

// TestSmartForward_RelaysAndMarksSourceForwarded verifies a SmartForward relays
// the message and sets $Forwarded on the original ([MS-ASCMD] 2.2.1.19).
func TestSmartForward_RelaysAndMarksSourceForwarded(t *testing.T) {
	h := newHarness(t, harnessOpts{smtp: true})
	inbox := h.folderOfType("2")
	sid := seedAndGetServerID(t, h, inbox, "Original")

	resp, err := smartCompose(h, "SmartForward", inbox, sid, replyMime)
	if err != nil {
		t.Fatalf("SmartForward: %v", err)
	}
	if resp != nil {
		t.Errorf("SmartForward success must be empty, got <%s>", resp.Tag.Name())
	}
	if !h.smtp.snapshot().received {
		t.Error("SmartForward did not relay the message to SMTP")
	}
	flags := h.imapFlags("INBOX")[uidOf(t, sid)]
	if !flagsContain(flags, flagForwarded) {
		t.Errorf("source flags = %v, want it to contain $Forwarded after SmartForward", flags)
	}
}

// TestSmartReply_FlagsOnlyTheReferencedMessage verifies selectivity: only the
// Source message is flagged, not its neighbors.
func TestSmartReply_FlagsOnlyTheReferencedMessage(t *testing.T) {
	h := newHarness(t, harnessOpts{smtp: true})
	inbox := h.folderOfType("2")
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "First", "1")
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Second", "2")

	key := h.prime(inbox)
	adds := h.syncCollection(inbox, key).Child(wbxml.TagAirSyncCommands).ChildrenWith(wbxml.TagAirSyncAdd)
	if len(adds) != 2 {
		t.Fatalf("expected 2 seeded messages, got %d", len(adds))
	}
	target := adds[0].ChildText(wbxml.TagAirSyncServerId)
	other := adds[1].ChildText(wbxml.TagAirSyncServerId)

	if _, err := smartCompose(h, "SmartReply", inbox, target, replyMime); err != nil {
		t.Fatalf("SmartReply: %v", err)
	}

	flags := h.imapFlags("INBOX")
	if !flagsContain(flags[uidOf(t, target)], goimap.FlagAnswered) {
		t.Errorf("targeted message not marked \\Answered (flags %v)", flags[uidOf(t, target)])
	}
	if flagsContain(flags[uidOf(t, other)], goimap.FlagAnswered) {
		t.Errorf("non-referenced message was wrongly marked \\Answered (flags %v)", flags[uidOf(t, other)])
	}
}

// TestSmartReply_FlagsSourceInUserFolder verifies the flag is set on the source
// regardless of which folder it lives in (varying the source folder, not just the
// Inbox).
func TestSmartReply_FlagsSourceInUserFolder(t *testing.T) {
	h := newHarness(t, harnessOpts{mailboxes: []string{"Archive"}, smtp: true})
	archive := h.folderOfType("12")
	seedEmail(h, "Archive", "a@example.com", "b@example.com", "Archived original", "x")
	key := h.prime(archive)
	sid := h.syncCollection(archive, key).Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).
		ChildText(wbxml.TagAirSyncServerId)

	if _, err := smartCompose(h, "SmartReply", archive, sid, replyMime); err != nil {
		t.Fatalf("SmartReply: %v", err)
	}
	if !flagsContain(h.imapFlags("Archive")[uidOf(t, sid)], goimap.FlagAnswered) {
		t.Errorf("source in Archive not marked \\Answered")
	}
}

// TestSmartReply_MissingMimeReturnsStatus verifies the fail path: a SmartReply
// with no MIME body is rejected in-band with a Status (not an empty success).
func TestSmartReply_MissingMimeReturnsStatus(t *testing.T) {
	h := newHarness(t, harnessOpts{smtp: true})
	inbox := h.folderOfType("2")
	sid := seedAndGetServerID(t, h, inbox, "Original")

	resp, err := smartCompose(h, "SmartReply", inbox, sid, "")
	if err != nil {
		t.Fatalf("SmartReply: %v", err)
	}
	if resp == nil || resp.ChildText(wbxml.TagComposeMailStatus) == "" {
		t.Errorf("SmartReply with no Mime should return a failure Status, got %v", resp)
	}
	// A failed relay must not flag the source.
	if flagsContain(h.imapFlags("INBOX")[uidOf(t, sid)], goimap.FlagAnswered) {
		t.Error("source was marked \\Answered despite the SmartReply failing")
	}
}

// TestSmartForward_NoSubmissionEndpointReturnsStatus verifies the fail path: with
// no SMTP endpoint, SmartForward fails in-band and does not flag the source.
func TestSmartForward_NoSubmissionEndpointReturnsStatus(t *testing.T) {
	h := newHarness(t, harnessOpts{}) // no smtp_address
	inbox := h.folderOfType("2")
	sid := seedAndGetServerID(t, h, inbox, "Original")

	resp, err := smartCompose(h, "SmartForward", inbox, sid, replyMime)
	if err != nil {
		t.Fatalf("SmartForward: %v", err)
	}
	if resp == nil || resp.ChildText(wbxml.TagComposeMailStatus) == "" {
		t.Errorf("SmartForward with no SMTP should return a failure Status, got %v", resp)
	}
	if flagsContain(h.imapFlags("INBOX")[uidOf(t, sid)], flagForwarded) {
		t.Error("source was marked $Forwarded despite the SmartForward failing")
	}
}
