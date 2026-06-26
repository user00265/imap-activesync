package imap_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"testing"

	goimap "github.com/emersion/go-imap/v2"

	"imap-activesync/internal/imap"
)

// The connection layer must classify failures at the source so the EAS transport
// can answer the device correctly: an unreachable backend is transient (→ HTTP
// 503, back off) while a rejected credential is not (→ HTTP 401, re-authenticate).
// These assert the exported predicates imap.IsUnavailable / imap.IsAuth that the
// whole error contract keys off. (The existing TestDialRefused / TestLoginWrongPassword
// pin that an error occurs; these pin which KIND it is.)

// TestDialRefusedIsUnavailable: a refused dial is transient, never an auth fault.
func TestDialRefusedIsUnavailable(t *testing.T) {
	t.Parallel()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "localhost:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	_, err = imap.Dial(imap.DialConfig{Address: addr, TLSConfig: insecureTLS()}, discardLogger())
	if err == nil {
		t.Fatal("Dial to refused address: want error, got nil")
	}
	if !imap.IsUnavailable(err) {
		t.Errorf("refused dial: IsUnavailable = false, want true (err=%v)", err)
	}
	if imap.IsAuth(err) {
		t.Errorf("refused dial classified as an auth failure; want transient (err=%v)", err)
	}
}

// TestWrongPasswordIsAuth: a rejected LOGIN is an auth fault, never transient —
// so the device is told to re-authenticate, not to back off and retry the same
// rejected password.
func TestWrongPasswordIsAuth(t *testing.T) {
	t.Parallel()
	srv := startServer(t, capSet(goimap.CapIMAP4rev1, goimap.CapIdle))
	cn, err := imap.Dial(imap.DialConfig{Address: srv.addr, TLSConfig: insecureTLS()}, discardLogger())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { _ = cn.Close() })

	err = cn.Login(testUser, sealPass(t, "wrong-pass"))
	if err == nil {
		t.Fatal("Login with wrong password: want error, got nil")
	}
	if !imap.IsAuth(err) {
		t.Errorf("rejected login: IsAuth = false, want true (err=%v)", err)
	}
	if imap.IsUnavailable(err) {
		t.Errorf("rejected login classified as transient; want auth (err=%v)", err)
	}
}

// TestIsOverQuota classifies the IMAP "mailbox full" response codes (RFC 5530
// [OVERQUOTA] / [LIMIT]) so the EAS layer can answer HTTP 507; nothing else
// qualifies.
func TestIsOverQuota(t *testing.T) {
	t.Parallel()
	if !imap.IsOverQuota(&goimap.Error{Code: goimap.ResponseCodeOverQuota}) {
		t.Error("OVERQUOTA: IsOverQuota = false, want true")
	}
	if !imap.IsOverQuota(fmt.Errorf("append: %w", &goimap.Error{Code: goimap.ResponseCodeLimit})) {
		t.Error("wrapped LIMIT: IsOverQuota = false, want true")
	}
	if imap.IsOverQuota(&goimap.Error{Code: goimap.ResponseCodeAuthenticationFailed}) {
		t.Error("AUTHENTICATIONFAILED classified as over-quota; want false")
	}
	if imap.IsOverQuota(errors.New("plain error")) {
		t.Error("plain error classified as over-quota; want false")
	}
}
