package wire_test

import (
	"testing"

	"imap-activesync/internal/eas/wire"
)

// TestParseRequest_RejectsControlCharIdentifiers verifies the wire parser refuses
// request identifiers carrying control characters. DeviceId (and the account
// derived from User) become components of NUL-joined bbolt keys; a crafted NUL
// could otherwise forge a key aliasing another account's state.
func TestParseRequest_RejectsControlCharIdentifiers(t *testing.T) {
	cases := []struct {
		name  string
		query string
	}{
		{"NUL in DeviceId", "Cmd=FolderSync&User=u&DeviceId=DEV%001&DeviceType=Phone"},
		{"NUL in DeviceType", "Cmd=FolderSync&User=u&DeviceId=DEV1&DeviceType=Ph%00one"},
		{"newline in User", "Cmd=FolderSync&User=a%0Ab&DeviceId=DEV1&DeviceType=Phone"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := wire.ParseRequest(newPOST(t, tc.query)); err == nil {
				t.Error("ParseRequest accepted a control character in an identifier; want an error")
			}
		})
	}

	// A clean request still parses.
	if _, err := wire.ParseRequest(newPOST(t, "Cmd=FolderSync&User=u&DeviceId=DEV1&DeviceType=Phone")); err != nil {
		t.Errorf("ParseRequest rejected a clean request: %v", err)
	}
}
