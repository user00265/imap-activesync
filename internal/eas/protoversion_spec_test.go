package eas_test

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// TestTransport_UnsupportedProtocolVersionRejected verifies a device announcing a
// version the server doesn't speak (e.g. 14.1) is rejected and told the supported
// set via MS-ASProtocolVersions ([MS-ASHTTP] 2.2.2.1.2.8), rather than being served
// a 16.1 body it cannot parse. The supported version still works.
func TestTransport_UnsupportedProtocolVersionRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	body, _ := wbxml.Marshal(wbxml.Node(wbxml.TagFolderHierarchyFolderSync,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, "0")))
	url := h.baseURL + "/Microsoft-Server-ActiveSync?User=u&DeviceId=DEV1&DeviceType=SmartPhone&Cmd=FolderSync"

	post := func(ver string) *http.Response {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", h.auth)
		req.Header.Set("Content-Type", "application/vnd.ms-sync.wbxml")
		req.Header.Set("MS-ASProtocolVersion", ver)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post: %v", err)
		}
		return resp
	}

	bad := post("14.1")
	defer func() { _ = bad.Body.Close() }()
	if bad.StatusCode != http.StatusBadRequest {
		t.Errorf("unsupported version 14.1 = HTTP %d, want 400", bad.StatusCode)
	}
	if bad.Header.Get("MS-ASProtocolVersions") == "" {
		t.Error("rejection missing MS-ASProtocolVersions re-init header ([MS-ASHTTP] 2.2.2.1.2.8)")
	}

	ok := post("16.1")
	defer func() { _ = ok.Body.Close() }()
	if ok.StatusCode != http.StatusOK {
		t.Errorf("supported version 16.1 = HTTP %d, want 200", ok.StatusCode)
	}
}
