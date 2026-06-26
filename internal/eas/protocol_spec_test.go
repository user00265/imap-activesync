package eas_test

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// TestProtocol_OptionsAdvertisesSupportedVersions verifies the [MS-ASHTTP] 3.2.5.1
// discovery: an OPTIONS request returns the supported protocol versions (incl.
// 16.1) and the supported commands in the response headers.
func TestProtocol_OptionsAdvertisesSupportedVersions(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodOptions,
		h.baseURL+"/Microsoft-Server-ActiveSync", nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", h.auth)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("OPTIONS: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("OPTIONS HTTP %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("MS-ASProtocolVersions"); !strings.Contains(got, "16.1") {
		t.Errorf("MS-ASProtocolVersions = %q, want it to include 16.1 ([MS-ASHTTP] 3.2.5.2)", got)
	}
	if resp.Header.Get("MS-ASProtocolCommands") == "" {
		t.Errorf("OPTIONS response missing MS-ASProtocolCommands header ([MS-ASHTTP] 3.2.5.2)")
	}
}

// Spec-driven conformance for transport-level error handling ([MS-ASHTTP] /
// [MS-ASCMD]): malformed bodies, wrong root elements, and empty bodies. A
// well-behaved server rejects garbage rather than mis-parsing it.

// rawRequest issues an arbitrary HTTP request to the endpoint and returns the
// status code, optionally with Basic auth.
func (h *harness) rawRequest(method, cmd string, withAuth bool, body []byte) int {
	h.t.Helper()
	url := h.baseURL + "/Microsoft-Server-ActiveSync"
	if cmd != "" {
		url += "?User=u&DeviceId=" + h.deviceID + "&DeviceType=SmartPhone&Cmd=" + cmd
	}
	req, err := http.NewRequestWithContext(context.Background(), method, url, bytes.NewReader(body))
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	if withAuth {
		req.Header.Set("Authorization", h.auth)
	}
	req.Header.Set("Content-Type", "application/vnd.ms-sync.wbxml")
	req.Header.Set("MS-ASProtocolVersion", "16.1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("request: %v", err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// TestProtocol_MissingAuthRejected verifies a request without Basic auth is
// rejected with HTTP 401 ([MS-ASHTTP] 2.2.1.1.1).
func TestProtocol_MissingAuthRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	body, _ := wbxml.Marshal(wbxml.Node(wbxml.TagFolderHierarchyFolderSync,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, "0")))
	if code := h.rawRequest(http.MethodPost, "FolderSync", false, body); code != http.StatusUnauthorized {
		t.Errorf("no-auth request: HTTP %d, want 401", code)
	}
}

// TestProtocol_UnimplementedCommandReturns501 verifies that a recognized EAS
// command this server does not implement returns HTTP 501 (Not Implemented)
// ([MS-ASHTTP]). ValidateCert is a valid command the bridge does not support
// (FolderCreate, formerly used here, is now implemented).
func TestProtocol_UnimplementedCommandReturns501(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	if code := h.rawRequest(http.MethodPost, "ValidateCert", true, []byte{0x03, 0x01, 0x6a, 0x00}); code != http.StatusNotImplemented {
		t.Errorf("unimplemented command: HTTP %d, want 501", code)
	}
}

// TestProtocol_UnknownCommandTokenRejected verifies that a command name that is
// not a valid EAS command token is rejected at the transport with HTTP 400 (the
// request envelope cannot be parsed) rather than 501.
func TestProtocol_UnknownCommandTokenRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	if code := h.rawRequest(http.MethodPost, "NoSuchCommand", true, []byte{0x03, 0x01, 0x6a, 0x00}); code != http.StatusBadRequest {
		t.Errorf("unknown command token: HTTP %d, want 400", code)
	}
}

// TestProtocol_WrongMethodRejected verifies a GET to the endpoint is rejected with
// HTTP 405 (Method Not Allowed).
func TestProtocol_WrongMethodRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	if code := h.rawRequest(http.MethodGet, "", true, nil); code != http.StatusMethodNotAllowed {
		t.Errorf("GET request: HTTP %d, want 405", code)
	}
}

// TestProtocol_MalformedWBXMLRejected verifies a non-WBXML body is rejected at
// the transport with HTTP 400 (bad request), not silently mis-handled.
func TestProtocol_MalformedWBXMLRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	code, _ := h.postBytes("Sync", []byte{0xDE, 0xAD, 0xBE, 0xEF, 0x00, 0x7F})
	if code != http.StatusBadRequest {
		t.Errorf("malformed WBXML body: HTTP %d, want 400", code)
	}
}

// TestProtocol_WrongRootElementIsProtocolError verifies that a body whose root
// element does not match the command is reported as a protocol error in-band
// (Sync Status 4) rather than processed ([MS-ASCMD] Status (Sync) value 4).
func TestProtocol_WrongRootElementIsProtocolError(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	// A valid WBXML document, but a FolderSync root sent to the Sync command.
	wrong := wbxml.Node(wbxml.TagFolderHierarchyFolderSync,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, "0"))
	body, err := wbxml.Marshal(wrong)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	code, raw := h.postBytes("Sync", body)
	if code != http.StatusOK {
		t.Fatalf("HTTP %d, want 200 (in-band status)", code)
	}
	resp, err := wbxml.Unmarshal(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := resp.ChildText(wbxml.TagAirSyncStatus); got != "4" {
		t.Errorf("wrong-root Sync Status = %q, want 4 (Protocol error)", got)
	}
}

// TestProtocol_EmptyBodyForFolderSyncRejected verifies that a FolderSync with an
// empty body (no SyncKey) is rejected with Status 10 (Incorrectly formatted)
// ([MS-ASCMD] Status (FolderSync) value 10).
func TestProtocol_EmptyBodyForFolderSyncRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	code, raw := h.postBytes("FolderSync", nil)
	if code != http.StatusOK {
		t.Fatalf("HTTP %d, want 200 (in-band status)", code)
	}
	resp, err := wbxml.Unmarshal(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := resp.ChildText(wbxml.TagFolderHierarchyStatus); got != "10" {
		t.Errorf("empty-body FolderSync Status = %q, want 10 (Incorrectly formatted)", got)
	}
}
