package eas_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"imap-activesync/internal/eas/wbxml"
)

// postBodyless sends a Ping with no request body — iOS's "reuse my previous Ping
// parameters" form ([MS-ASCMD] 2.2.1.13).
func (h *harness) postBodyless(cmd string) (*wbxml.Element, error) {
	url := h.baseURL + "/Microsoft-Server-ActiveSync?User=u&DeviceId=" + h.deviceID + "&DeviceType=SmartPhone&Cmd=" + cmd
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, http.NoBody)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", h.auth)
	req.Header.Set("Content-Type", "application/vnd.ms-sync.wbxml")
	req.Header.Set("MS-ASProtocolVersion", "16.1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		return nil, err
	}
	if buf.Len() == 0 {
		return nil, nil
	}
	return wbxml.Unmarshal(buf.Bytes())
}

// Spec-driven conformance for Ping ([MS-ASCMD] 2.2.1.13): a long-poll that holds
// the response open until a monitored folder changes (Status 2) or the heartbeat
// expires (Status 1). The change path is exercised end-to-end — a message is
// appended through the IMAP pipeline and the open Ping must wake.

// pingFastConfig shortens the heartbeat bounds so the long-poll is test-speed.
const pingFastConfig = "ping:\n  min_heartbeat: 1s\n  max_heartbeat: 30s\n  default_heartbeat: 2s\n"

func pingRequest(folderID, heartbeat string) *wbxml.Element {
	return wbxml.Node(wbxml.TagPingPing,
		wbxml.Text(wbxml.TagPingHeartbeatInterval, heartbeat),
		wbxml.Node(wbxml.TagPingFolders,
			wbxml.Node(wbxml.TagPingFolder,
				wbxml.Text(wbxml.TagPingId, folderID),
				wbxml.Text(wbxml.TagPingClass, "Email"))))
}

// warmUpMonitor performs a first Ping to bring up the IMAP monitor and consume
// the one-time gap-resync hint it emits on connect (a deliberate "resync after
// (re)connect so no change is missed" signal). After this, Pings reflect only
// real folder changes.
func warmUpMonitor(t *testing.T, h *harness, inbox string) {
	t.Helper()
	if _, err := h.postRaw("Ping", pingRequest(inbox, "25")); err != nil {
		t.Fatalf("warm-up Ping: %v", err)
	}
}

// TestPing_HeartbeatExpiresWithNoChanges verifies that with no changes the Ping
// holds for the heartbeat and then returns Status 1 (heartbeat expired)
// ([MS-ASCMD] 2.2.3.177.11 Status (Ping), value 1).
func TestPing_HeartbeatExpiresWithNoChanges(t *testing.T) {
	h := newHarness(t, harnessOpts{extraYAML: pingFastConfig})
	inbox := h.folderOfType("2")
	warmUpMonitor(t, h, inbox)

	start := time.Now()
	resp := h.post("Ping", pingRequest(inbox, "2"))
	elapsed := time.Since(start)

	if got := resp.ChildText(wbxml.TagPingStatus); got != "1" {
		t.Errorf("Ping (no changes) Status = %q, want 1 (heartbeat expired)", got)
	}
	if elapsed < 1*time.Second {
		t.Errorf("Ping returned after %v; expected it to hold for ~the 2s heartbeat", elapsed)
	}
}

// TestPing_DetectsNewMail verifies the change path: an open Ping over the Inbox
// returns Status 2 and names the changed folder when a new message arrives
// ([MS-ASCMD] 2.2.3.177.11 Status (Ping), value 2).
func TestPing_DetectsNewMail(t *testing.T) {
	h := newHarness(t, harnessOpts{extraYAML: pingFastConfig})
	inbox := h.folderOfType("2")
	warmUpMonitor(t, h, inbox)

	type result struct {
		resp *wbxml.Element
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		r, e := h.postRaw("Ping", pingRequest(inbox, "25"))
		ch <- result{r, e}
	}()

	// Let the monitor connect, SELECT the Inbox, and enter IDLE.
	time.Sleep(1500 * time.Millisecond)
	// The poll must still be blocking — nothing has changed yet.
	select {
	case r := <-ch:
		t.Fatalf("Ping returned before any change occurred (Status %q)", r.resp.ChildText(wbxml.TagPingStatus))
	default:
	}

	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "Wake up", "new mail")

	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("Ping: %v", r.err)
		}
		if got := r.resp.ChildText(wbxml.TagPingStatus); got != "2" {
			t.Fatalf("Ping Status = %q, want 2 (changes occurred)", got)
		}
		folder := r.resp.Child(wbxml.TagPingFolders).Child(wbxml.TagPingFolder)
		if folder == nil || folder.Str() != inbox {
			t.Errorf("Ping changed-folder = %q, want %q", folderText(folder), inbox)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Ping did not return after new mail arrived (change not detected within heartbeat)")
	}
}

// TestPing_HeartbeatOutOfRangeRejected verifies a heartbeat below the configured
// minimum is rejected with Status 5 ([MS-ASCMD] Status (Ping) value 5).
func TestPing_HeartbeatOutOfRangeRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{}) // default min heartbeat is 60s
	inbox := h.folderOfType("2")
	resp := h.post("Ping", pingRequest(inbox, "1")) // 1s is below the minimum
	if got := resp.ChildText(wbxml.TagPingStatus); got != "5" {
		t.Errorf("out-of-range heartbeat Status = %q, want 5", got)
	}
}

// TestPing_UnknownFolderRejected verifies that pinging a folder not in the
// hierarchy returns Status 7 (folder hierarchy out of date) ([MS-ASCMD] Status
// (Ping) value 7).
func TestPing_UnknownFolderRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{extraYAML: pingFastConfig})
	resp := h.post("Ping", pingRequest("no-such-collection", "5"))
	if got := resp.ChildText(wbxml.TagPingStatus); got != "7" {
		t.Errorf("unknown-folder Ping Status = %q, want 7 (hierarchy out of date)", got)
	}
}

// TestPing_MissingFolderIdRejected verifies that a Folder with no Id is rejected
// with Status 3 (missing/invalid parameters) ([MS-ASCMD] Status (Ping) value 3).
func TestPing_MissingFolderIdRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{extraYAML: pingFastConfig})
	req := wbxml.Node(wbxml.TagPingPing,
		wbxml.Text(wbxml.TagPingHeartbeatInterval, "5"),
		wbxml.Node(wbxml.TagPingFolders,
			wbxml.Node(wbxml.TagPingFolder, wbxml.Text(wbxml.TagPingClass, "Email")))) // no Id
	resp := h.post("Ping", req)
	if got := resp.ChildText(wbxml.TagPingStatus); got != "3" {
		t.Errorf("missing-Id Ping Status = %q, want 3 (invalid parameters)", got)
	}
}

// TestPing_TooManyFoldersRejected verifies that exceeding the folder limit returns
// Status 6 ([MS-ASCMD] Status (Ping) value 6).
func TestPing_TooManyFoldersRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{
		mailboxes: []string{"Archive"},
		extraYAML: "ping:\n  max_folders: 1\n  min_heartbeat: 1s\n",
	})
	inbox := h.folderOfType("2")
	archive := h.folderOfType("12")
	req := wbxml.Node(wbxml.TagPingPing,
		wbxml.Text(wbxml.TagPingHeartbeatInterval, "5"),
		wbxml.Node(wbxml.TagPingFolders,
			wbxml.Node(wbxml.TagPingFolder, wbxml.Text(wbxml.TagPingId, inbox), wbxml.Text(wbxml.TagPingClass, "Email")),
			wbxml.Node(wbxml.TagPingFolder, wbxml.Text(wbxml.TagPingId, archive), wbxml.Text(wbxml.TagPingClass, "Email"))))
	resp := h.post("Ping", req)
	if got := resp.ChildText(wbxml.TagPingStatus); got != "6" {
		t.Errorf("too-many-folders Ping Status = %q, want 6", got)
	}
}

// TestPing_BodylessReusesParameters verifies the bodyless Ping ([MS-ASCMD]
// 2.2.1.13): with no remembered parameters it asks the client to send them
// (Status 3), and after a full Ping it reuses that folder set + heartbeat to
// long-poll — blocking until new mail arrives and then returning Status 2. (This
// is the path iOS uses for almost every Ping after the first; rejecting it
// silently breaks push.)
func TestPing_BodylessReusesParameters(t *testing.T) {
	h := newHarness(t, harnessOpts{extraYAML: pingFastConfig})
	inbox := h.folderOfType("2")

	// No prior full Ping → the server can't know what to watch → Status 3.
	r0, err := h.postBodyless("Ping")
	if err != nil {
		t.Fatalf("bodyless Ping (no cache): %v", err)
	}
	if got := r0.ChildText(wbxml.TagPingStatus); got != "3" {
		t.Fatalf("bodyless Ping without remembered params: Status = %q, want 3", got)
	}

	// A full Ping brings up the monitor and caches the parameters.
	warmUpMonitor(t, h, inbox)

	// Now a bodyless Ping must reuse them and long-poll: still blocking before any
	// change, then Status 2 naming the Inbox once mail lands.
	type result struct {
		resp *wbxml.Element
		err  error
	}
	ch := make(chan result, 1)
	go func() {
		r, e := h.postBodyless("Ping")
		ch <- result{r, e}
	}()

	time.Sleep(1500 * time.Millisecond)
	select {
	case r := <-ch:
		t.Fatalf("bodyless Ping returned before any change (Status %q) — not long-polling", r.resp.ChildText(wbxml.TagPingStatus))
	default:
	}

	seedEmail(h, "INBOX", "alice@example.com", "bob@example.com", "Wake up", "new mail")

	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("bodyless Ping: %v", r.err)
		}
		if got := r.resp.ChildText(wbxml.TagPingStatus); got != "2" {
			t.Fatalf("bodyless Ping Status = %q, want 2 (changes)", got)
		}
		folder := r.resp.Child(wbxml.TagPingFolders).Child(wbxml.TagPingFolder)
		if folder == nil || folder.Str() != inbox {
			t.Errorf("bodyless Ping changed-folder = %q, want %q", folderText(folder), inbox)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("bodyless Ping did not return after new mail (reuse + long-poll broken)")
	}
}

func folderText(f *wbxml.Element) string {
	if f == nil {
		return "<none>"
	}
	return f.Str()
}
