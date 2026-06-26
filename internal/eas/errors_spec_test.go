package eas_test

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"imap-activesync/internal/eas/wbxml"
)

// Conformance for how the daemon reports backend trouble to the device, keyed off
// the IMAP backend's actual condition ([MS-ASHTTP] 2.2.2.1.1 status codes;
// 3.1.5.2.1 auth; 3.1.5.2.3 503/Retry-After; [MS-ASCMD] FolderSync Status 6).
// The rule the daemon must honor: a refused credential → HTTP 401 (re-auth); a
// transiently-unreachable backend → graceful, prompt in-band "retry" Status (NOT
// a hang, NOT a 500); a healthy backend → none of those signals; a malformed
// request → 400. Each failure is driven by faulting the real backend (a closed
// port) or sending real wrong credentials — never by stubbing the daemon.

// deadAddr returns a host:port that refuses connections: a listener opened to
// claim the port, then immediately closed.
func deadAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func folderSyncReq() *wbxml.Element {
	return wbxml.Node(wbxml.TagFolderHierarchyFolderSync,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, "0"))
}

// TestErrors_BadCredentialsAre401 verifies the auth arm: when the IMAP backend
// refuses the LOGIN (the device presents a wrong password), the daemon answers
// HTTP 401 with a WWW-Authenticate challenge so the device re-authenticates
// ([MS-ASHTTP] 3.1.5.2.1) — instead of FolderSync Status 6, which would loop the
// device retrying a credential the backend has already rejected. FolderSync is
// the gate every device passes before any Sync, so this is where a bad password
// first bites.
func TestErrors_BadCredentialsAre401(t *testing.T) {
	h := newHarness(t, harnessOpts{}) // live backend, real testPass

	status, hdr := h.postStatus("FolderSync", folderSyncReq(), "definitely-not-the-password")
	if status != http.StatusUnauthorized {
		t.Fatalf("FolderSync with a rejected password = HTTP %d, want 401", status)
	}
	if hdr.Get("WWW-Authenticate") == "" {
		t.Error("401 from a rejected credential is missing the WWW-Authenticate challenge ([MS-ASHTTP] 3.1.5.2.1)")
	}
	// Negative: a refused credential must NOT be reported as a transient backoff
	// (503) — backing off does not fix a wrong password, it just delays the lockout.
	if status == http.StatusServiceUnavailable {
		t.Error("a rejected credential was reported as 503 (back off); want 401 (re-auth)")
	}
}

// TestErrors_BackendDownIsTransientAndPrompt verifies the transient arm: when the
// IMAP backend is unreachable, FolderSync degrades gracefully to its spec in-band
// "retry" Status 6 ([MS-ASCMD] 2.2.3.177.5) — HTTP 200, returned PROMPTLY. The
// promptness is the regression guard for the pool death-loop: a connect failure
// must fail the queued job at once, not spin workers while the request hangs.
func TestErrors_BackendDownIsTransientAndPrompt(t *testing.T) {
	h := newHarness(t, harnessOpts{imapAddrOverride: deadAddr(t)})

	type result struct {
		status int
		hdr    http.Header
	}
	done := make(chan result, 1)
	go func() {
		s, hd := h.postStatus("FolderSync", folderSyncReq(), testPass)
		done <- result{s, hd}
	}()

	var got result
	select {
	case got = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("FolderSync against a dead backend did not return within 5s — the pool is hanging the request (death-loop regression)")
	}

	if got.status != http.StatusOK {
		t.Fatalf("FolderSync against a dead backend = HTTP %d, want 200 with an in-band transient Status", got.status)
	}
	// The transient signal is in-band Status 6, NOT a transport 503: FolderSync has
	// its own spec-defined "retry" status, so no Retry-After header is expected.
	if ra := got.hdr.Get("Retry-After"); ra != "" {
		t.Errorf("FolderSync carried Retry-After=%q; the transient signal belongs in the in-band Status, not a 503", ra)
	}

	// Confirm the in-band Status is the transient "server error / retry" code.
	resp := h.post("FolderSync", folderSyncReq())
	if st := resp.ChildText(wbxml.TagFolderHierarchyStatus); st != "6" {
		t.Errorf("FolderSync Status against a dead backend = %q, want 6 (transient, retry the FolderSync) [MS-ASCMD] 2.2.3.177.5", st)
	}
}

// TestErrors_HealthyBackendRaisesNoErrorSignals is the negative control: against a
// healthy backend with correct credentials, FolderSync and Sync return 200 and
// carry NONE of the error signals — no 401 challenge, no 503, no Retry-After, and
// a success in-band Status. This guards against the error codes firing when they
// must not.
func TestErrors_HealthyBackendRaisesNoErrorSignals(t *testing.T) {
	h := newHarness(t, harnessOpts{})

	status, hdr := h.postStatus("FolderSync", folderSyncReq(), testPass)
	if status != http.StatusOK {
		t.Fatalf("healthy FolderSync = HTTP %d, want 200", status)
	}
	if ra := hdr.Get("Retry-After"); ra != "" {
		t.Errorf("healthy FolderSync carried Retry-After=%q, want none", ra)
	}
	if ch := hdr.Get("WWW-Authenticate"); ch != "" {
		t.Errorf("healthy FolderSync issued an auth challenge %q, want none", ch)
	}

	resp := h.post("FolderSync", folderSyncReq())
	if st := resp.ChildText(wbxml.TagFolderHierarchyStatus); st != "1" {
		t.Errorf("healthy FolderSync Status = %q, want 1 (success)", st)
	}

	// A primed Sync over the healthy backend must also stay 200 with no error code.
	inbox := h.folderOfType("2") // Inbox
	sc, shdr := h.postStatus("Sync", wbxml.Node(wbxml.TagAirSyncSync,
		wbxml.Node(wbxml.TagAirSyncCollections,
			wbxml.Node(wbxml.TagAirSyncCollection,
				wbxml.Text(wbxml.TagAirSyncSyncKey, "0"),
				wbxml.Text(wbxml.TagAirSyncCollectionId, inbox)))), testPass)
	if sc != http.StatusOK {
		t.Errorf("healthy Sync = HTTP %d, want 200", sc)
	}
	if ra := shdr.Get("Retry-After"); ra != "" {
		t.Errorf("healthy Sync carried Retry-After=%q, want none", ra)
	}
}

// TestErrors_MalformedBodyIs400NotBackendCode verifies a client-side fault is not
// laundered into a backend status: a request with valid credentials but an
// undecodable WBXML body is 400 Bad Request ([MS-ASHTTP] 2.2.2.1.1), never a 401
// (the credential was fine) nor a 503 (the backend was never the problem).
func TestErrors_MalformedBodyIs400NotBackendCode(t *testing.T) {
	h := newHarness(t, harnessOpts{})

	status, _ := h.postBytes("FolderSync", []byte{0xff, 0x00, 0x13, 0x37})
	if status != http.StatusBadRequest {
		t.Fatalf("malformed FolderSync body = HTTP %d, want 400", status)
	}
	if status == http.StatusUnauthorized || status == http.StatusServiceUnavailable {
		t.Errorf("a malformed body was mapped to a backend status (%d); want 400", status)
	}
}
