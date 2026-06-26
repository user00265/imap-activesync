package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for the Settings command ([MS-ASCMD] 2.2.1.18): the
// per-operation Get/Set blocks for UserInformation, Oof, and DeviceInformation.

func settings(h *harness, op *wbxml.Element) *wbxml.Element {
	return h.post("Settings", wbxml.Node(wbxml.TagSettingsSettings, op))
}

// findFirst returns the first descendant element with the given tag (depth-first).
func findFirst(el *wbxml.Element, tag wbxml.Tag) *wbxml.Element {
	if el == nil {
		return nil
	}
	for _, c := range el.Children {
		if c.Tag == tag {
			return c
		}
		if f := findFirst(c, tag); f != nil {
			return f
		}
	}
	return nil
}

// hasTextValue reports whether any descendant carries the exact text value.
func hasTextValue(el *wbxml.Element, want string) bool {
	if el == nil {
		return false
	}
	for _, c := range el.Children {
		if c.Str() == want || hasTextValue(c, want) {
			return true
		}
	}
	return false
}

// TestSettings_WrongRootIsProtocolError verifies that a Settings command whose
// body is not rooted at <Settings> is rejected with the top-level Status 2
// (protocol error) per [MS-ASCMD] Status (Settings).
func TestSettings_WrongRootIsProtocolError(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	// A valid WBXML document, but a Sync root sent to the Settings command.
	body, err := wbxml.Marshal(wbxml.Node(wbxml.TagAirSyncSync))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	_, raw := h.postBytes("Settings", body)
	resp, err := wbxml.Unmarshal(raw)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got := resp.ChildText(wbxml.TagSettingsStatus); got != "2" {
		t.Errorf("Settings wrong-root Status = %q, want 2 (protocol error)", got)
	}
}

// TestSettings_UserInformationReturnsAccountAddress verifies UserInformation Get
// succeeds (Status 1) and returns the account's own SMTP address ([MS-ASCMD]
// 2.2.1.18, UserInformation).
func TestSettings_UserInformationReturnsAccountAddress(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	resp := settings(h, wbxml.Node(wbxml.TagSettingsUserInformation, wbxml.Node(wbxml.TagSettingsGet)))

	if got := resp.ChildText(wbxml.TagSettingsStatus); got != "1" {
		t.Fatalf("Settings Status = %q, want 1", got)
	}
	ui := resp.Child(wbxml.TagSettingsUserInformation)
	if ui == nil {
		t.Fatal("no UserInformation in response")
	}
	if got := ui.ChildText(wbxml.TagSettingsStatus); got != "1" {
		t.Errorf("UserInformation Status = %q, want 1", got)
	}
	if !hasTextValue(ui, testUser) {
		t.Errorf("UserInformation does not report the account address %q", testUser)
	}
}

// TestSettings_OofGetReturnsState verifies Oof Get succeeds and returns an
// OofState in the spec's enumeration {0 disabled, 1 global, 2 time-based}
// ([MS-ASCMD] 2.2.3.123 OofState).
func TestSettings_OofGetReturnsState(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	get := wbxml.Node(wbxml.TagSettingsGet, wbxml.Text(wbxml.TagSettingsBodyType, "Text"))
	resp := settings(h, wbxml.Node(wbxml.TagSettingsOof, get))

	oof := resp.Child(wbxml.TagSettingsOof)
	if oof == nil {
		t.Fatal("no Oof in response")
	}
	if got := oof.ChildText(wbxml.TagSettingsStatus); got != "1" {
		t.Errorf("Oof Status = %q, want 1", got)
	}
	state := findFirst(oof, wbxml.TagSettingsOofState)
	if state == nil {
		t.Fatal("Oof Get response has no OofState")
	}
	switch got := state.Str(); got {
	case "0", "1", "2":
	default:
		t.Errorf("OofState = %q, want 0, 1 or 2 ([MS-ASCMD] 2.2.3.123)", got)
	}
}

// TestSettings_OofSetAcknowledged verifies an Oof Set request is acknowledged
// with Status 1 ([MS-ASCMD] 2.2.1.18, Oof Set).
func TestSettings_OofSetAcknowledged(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	set := wbxml.Node(wbxml.TagSettingsSet, wbxml.Text(wbxml.TagSettingsOofState, "0"))
	resp := settings(h, wbxml.Node(wbxml.TagSettingsOof, set))

	oof := resp.Child(wbxml.TagSettingsOof)
	if oof == nil {
		t.Fatal("no Oof in response")
	}
	if got := oof.ChildText(wbxml.TagSettingsStatus); got != "1" {
		t.Errorf("Oof Set Status = %q, want 1", got)
	}
}

// TestSettings_DeviceInformationSetAcknowledged verifies a DeviceInformation Set
// is acknowledged with Status 1 ([MS-ASCMD] 2.2.1.18, DeviceInformation).
func TestSettings_DeviceInformationSetAcknowledged(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	set := wbxml.Node(wbxml.TagSettingsSet,
		wbxml.Text(wbxml.TagSettingsModel, "TestPhone"),
		wbxml.Text(wbxml.TagSettingsOS, "TestOS"))
	resp := settings(h, wbxml.Node(wbxml.TagSettingsDeviceInformation, set))

	// Overall Settings Status acks the batch; the DeviceInformation response wraps
	// its operation Status under Set ([MS-ASCMD] 2.2.1.18: Status is a child of the
	// Set element in the response).
	if got := resp.ChildText(wbxml.TagSettingsStatus); got != "1" {
		t.Errorf("Settings Status = %q, want 1", got)
	}
	di := resp.Child(wbxml.TagSettingsDeviceInformation)
	if di == nil {
		t.Fatal("no DeviceInformation in response")
	}
	if got := findFirst(di, wbxml.TagSettingsStatus).Str(); got != "1" {
		t.Errorf("DeviceInformation Set Status = %q, want 1", got)
	}
}
