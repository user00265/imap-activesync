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

// postRawAs posts a request as a specific device (its own DeviceId), so multiple
// devices of the same user can drive one account concurrently.
func (h *harness) postRawAs(deviceID, cmd string, root *wbxml.Element) (*wbxml.Element, error) {
	body, err := wbxml.Marshal(root)
	if err != nil {
		return nil, err
	}
	url := h.baseURL + "/Microsoft-Server-ActiveSync?User=u&DeviceId=" + deviceID + "&DeviceType=SmartPhone&Cmd=" + cmd
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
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

// inboxFor FolderSyncs as deviceID (populating its per-device store hierarchy) and
// returns its INBOX collection id.
func (h *harness) inboxFor(deviceID string) string {
	h.t.Helper()
	resp, err := h.postRawAs(deviceID, "FolderSync",
		wbxml.Node(wbxml.TagFolderHierarchyFolderSync, wbxml.Text(wbxml.TagFolderHierarchySyncKey, "0")))
	if err != nil {
		h.t.Fatalf("FolderSync %s: %v", deviceID, err)
	}
	for _, a := range resp.Child(wbxml.TagFolderHierarchyChanges).ChildrenWith(wbxml.TagFolderHierarchyAdd) {
		if a.ChildText(wbxml.TagFolderHierarchyType) == "2" {
			return a.ChildText(wbxml.TagFolderHierarchyServerId)
		}
	}
	h.t.Fatalf("FolderSync %s: no INBOX advertised", deviceID)
	return ""
}

// TestPing_MultiDevice_BothGetPush pins the end-to-end consolidation guarantee:
// two devices of the SAME user share one live account (one monitor connection),
// and a single change to the shared INBOX wakes BOTH devices' Pings. Each device
// must first warm up (its first subscribe returns a catch-up resync) so the
// measured Ping is a real long-poll woken by the change, not the initial resync.
func TestPing_MultiDevice_BothGetPush(t *testing.T) {
	h := newHarness(t, harnessOpts{extraYAML: pingFastConfig})
	const devA, devB = "MULTI-A", "MULTI-B"
	inboxA := h.inboxFor(devA)
	inboxB := h.inboxFor(devB)

	// Warm each device's subscription (drain its initial catch-up resync).
	if _, err := h.postRawAs(devA, "Ping", pingRequest(inboxA, "25")); err != nil {
		t.Fatalf("warm A: %v", err)
	}
	if _, err := h.postRawAs(devB, "Ping", pingRequest(inboxB, "25")); err != nil {
		t.Fatalf("warm B: %v", err)
	}

	type res struct {
		resp *wbxml.Element
		err  error
	}
	chA, chB := make(chan res, 1), make(chan res, 1)
	go func() { r, e := h.postRawAs(devA, "Ping", pingRequest(inboxA, "20")); chA <- res{r, e} }()
	go func() { r, e := h.postRawAs(devB, "Ping", pingRequest(inboxB, "20")); chB <- res{r, e} }()

	time.Sleep(1500 * time.Millisecond) // let both enter the long-poll

	// One change to the shared INBOX must wake BOTH devices.
	seedEmail(h, "INBOX", "x@example.com", testUser, "wake both", "body")

	for _, d := range []struct {
		name string
		ch   chan res
	}{{"A", chA}, {"B", chB}} {
		select {
		case r := <-d.ch:
			if r.err != nil {
				t.Fatalf("device %s ping: %v", d.name, r.err)
			}
			if got := r.resp.ChildText(wbxml.TagPingStatus); got != "2" {
				t.Errorf("device %s Status = %q, want 2 (shared INBOX changed)", d.name, got)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("device %s did not wake on the shared INBOX change (push not delivered)", d.name)
		}
	}
}
