package eas_test

import (
	"bytes"
	"context"
	"net/http"
	"testing"

	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/eas/wire"
)

// enforceYAML turns on policy-key enforcement in the harness config.
const enforceYAML = "provisioning:\n  enforce: true\n"

// folderSyncKeyed sends a FolderSync (key 0) with an X-MS-PolicyKey header
// (omitted when empty) and returns the decoded response root — FolderSync is the
// gating command used to exercise provisioning enforcement.
func (h *harness) folderSyncKeyed(policyKey string) *wbxml.Element {
	h.t.Helper()
	body, err := wbxml.Marshal(folderSyncReqKey0())
	if err != nil {
		h.t.Fatalf("marshal: %v", err)
	}
	url := h.baseURL + "/Microsoft-Server-ActiveSync?User=u&DeviceId=" + h.deviceID + "&DeviceType=SmartPhone&Cmd=FolderSync"
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		h.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Authorization", h.auth)
	req.Header.Set("Content-Type", "application/vnd.ms-sync.wbxml")
	req.Header.Set("MS-ASProtocolVersion", "16.1")
	if policyKey != "" {
		req.Header.Set(wire.HeaderPolicyKey, policyKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatalf("FolderSync: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		h.t.Fatalf("FolderSync: HTTP %d", resp.StatusCode)
	}
	buf := new(bytes.Buffer)
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		h.t.Fatalf("read body: %v", err)
	}
	out, err := wbxml.Unmarshal(buf.Bytes())
	if err != nil {
		h.t.Fatalf("decode FolderSync response: %v", err)
	}
	return out
}

// provisionFinalKey runs the two-phase provisioning handshake and returns the
// final policy key the device must present on subsequent commands.
func (h *harness) provisionFinalKey() string {
	h.t.Helper()
	phase1 := h.post("Provision", wbxml.Node(wbxml.TagProvisionProvision,
		wbxml.Node(wbxml.TagProvisionPolicies,
			wbxml.Node(wbxml.TagProvisionPolicy,
				wbxml.Text(wbxml.TagProvisionPolicyType, "MS-EAS-Provisioning-WBXML")))))
	tempKey := phase1.Child(wbxml.TagProvisionPolicies).Child(wbxml.TagProvisionPolicy).
		ChildText(wbxml.TagProvisionPolicyKey)
	if tempKey == "" {
		h.t.Fatal("provision phase 1 returned no PolicyKey")
	}
	phase2 := h.post("Provision", wbxml.Node(wbxml.TagProvisionProvision,
		wbxml.Node(wbxml.TagProvisionPolicies,
			wbxml.Node(wbxml.TagProvisionPolicy,
				wbxml.Text(wbxml.TagProvisionPolicyType, "MS-EAS-Provisioning-WBXML"),
				wbxml.Text(wbxml.TagProvisionPolicyKey, tempKey)))))
	finalKey := phase2.Child(wbxml.TagProvisionPolicies).Child(wbxml.TagProvisionPolicy).
		ChildText(wbxml.TagProvisionPolicyKey)
	if finalKey == "" {
		h.t.Fatal("provision phase 2 returned no PolicyKey")
	}
	return finalKey
}

func folderSyncReqKey0() *wbxml.Element {
	return wbxml.Node(wbxml.TagFolderHierarchyFolderSync,
		wbxml.Text(wbxml.TagFolderHierarchySyncKey, "0"))
}

// TestProvisioning_DisabledByDefaultIsPermissive: with no enforcement configured
// (the default), a command without any policy key still works — the bridge stays
// permissive.
func TestProvisioning_DisabledByDefaultIsPermissive(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	resp := h.folderSyncKeyed("")
	if st := resp.ChildText(wbxml.TagFolderHierarchyStatus); st != "1" {
		t.Errorf("default FolderSync without a key Status = %q, want 1 (permissive)", st)
	}
}

// TestProvisioning_EnforcedRequiresKey: with enforcement on, a FolderSync with no
// policy key is rejected with Status 142 (DeviceNotProvisioned); after the device
// provisions and presents the issued key, the same command succeeds; a wrong key
// is Status 144 (InvalidPolicyKey) ([MS-ASCMD] §2.2.2).
func TestProvisioning_EnforcedRequiresKey(t *testing.T) {
	h := newHarness(t, harnessOpts{extraYAML: enforceYAML})

	// No key → must provision first.
	noKey := h.folderSyncKeyed("")
	if st := noKey.ChildText(wbxml.TagFolderHierarchyStatus); st != "142" {
		t.Errorf("enforced FolderSync without a key Status = %q, want 142 (not provisioned)", st)
	}

	// Provision (exempt from the gate), then present the issued key.
	key := h.provisionFinalKey()
	ok := h.folderSyncKeyed(key)
	if st := ok.ChildText(wbxml.TagFolderHierarchyStatus); st != "1" {
		t.Errorf("enforced FolderSync with the valid key Status = %q, want 1", st)
	}

	// A stale/wrong key → re-provision.
	wrong := h.folderSyncKeyed("987654321")
	if st := wrong.ChildText(wbxml.TagFolderHierarchyStatus); st != "144" {
		t.Errorf("enforced FolderSync with a wrong key Status = %q, want 144 (invalid key)", st)
	}
}

// TestProvision_AckWrongKeyRejected: acknowledging with a policy key that does not
// match the one issued in phase 1 yields per-Policy Status 5 ([MS-ASPROV]
// 2.2.2.54.1).
func TestProvision_AckWrongKeyRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})

	// Phase 1 issues and stores a key.
	_ = h.post("Provision", wbxml.Node(wbxml.TagProvisionProvision,
		wbxml.Node(wbxml.TagProvisionPolicies,
			wbxml.Node(wbxml.TagProvisionPolicy,
				wbxml.Text(wbxml.TagProvisionPolicyType, "MS-EAS-Provisioning-WBXML")))))

	// Acknowledge with the wrong key.
	resp := h.post("Provision", wbxml.Node(wbxml.TagProvisionProvision,
		wbxml.Node(wbxml.TagProvisionPolicies,
			wbxml.Node(wbxml.TagProvisionPolicy,
				wbxml.Text(wbxml.TagProvisionPolicyType, "MS-EAS-Provisioning-WBXML"),
				wbxml.Text(wbxml.TagProvisionPolicyKey, "111111111")))))
	policy := resp.Child(wbxml.TagProvisionPolicies).Child(wbxml.TagProvisionPolicy)
	if st := policy.ChildText(wbxml.TagProvisionStatus); st != "5" {
		t.Errorf("ack with wrong key Policy Status = %q, want 5 (acknowledged wrong policy key)", st)
	}
}

// TestProvisioning_EnforcedFindAndResolveRecipientsReturnCommandRoot verifies
// that Find and ResolveRecipients enforce policy keys under their own command
// root elements (142 missing, 144 wrong key, 1 valid key) rather than falling
// back to FolderSync ([MS-ASCMD] §2.2.2).
func TestProvisioning_EnforcedFindAndResolveRecipientsReturnCommandRoot(t *testing.T) {
	h := newHarness(t, harnessOpts{extraYAML: enforceYAML})

	postKeyed := func(cmd string, root *wbxml.Element, policyKey string) *wbxml.Element {
		t.Helper()
		body, err := wbxml.Marshal(root)
		if err != nil {
			t.Fatalf("marshal %s: %v", cmd, err)
		}
		u := h.baseURL + "/Microsoft-Server-ActiveSync?User=u&DeviceId=" + h.deviceID + "&DeviceType=SmartPhone&Cmd=" + cmd
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, u, bytes.NewReader(body))
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		req.Header.Set("Authorization", h.auth)
		req.Header.Set("Content-Type", "application/vnd.ms-sync.wbxml")
		req.Header.Set("MS-ASProtocolVersion", "16.1")
		if policyKey != "" {
			req.Header.Set(wire.HeaderPolicyKey, policyKey)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", cmd, err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: HTTP %d", cmd, resp.StatusCode)
		}
		buf := new(bytes.Buffer)
		if _, err := buf.ReadFrom(resp.Body); err != nil {
			t.Fatalf("read %s body: %v", cmd, err)
		}
		out, err := wbxml.Unmarshal(buf.Bytes())
		if err != nil {
			t.Fatalf("decode %s: %v", cmd, err)
		}
		return out
	}

	// Missing policy key → 142 under each command's own root.
	findNoKey := postKeyed("Find", wbxml.Node(wbxml.TagFindFind), "")
	if findNoKey.Tag != wbxml.TagFindFind || findNoKey.ChildText(wbxml.TagFindStatus) != "142" {
		t.Errorf("unprovisioned Find = (%v, status %q), want (Find, 142)",
			findNoKey.Tag, findNoKey.ChildText(wbxml.TagFindStatus))
	}
	rrNoKey := postKeyed("ResolveRecipients", wbxml.Node(wbxml.TagResolveRecipientsResolveRecipients), "")
	if rrNoKey.Tag != wbxml.TagResolveRecipientsResolveRecipients || rrNoKey.ChildText(wbxml.TagResolveRecipientsStatus) != "142" {
		t.Errorf("unprovisioned ResolveRecipients = (%v, status %q), want (ResolveRecipients, 142)",
			rrNoKey.Tag, rrNoKey.ChildText(wbxml.TagResolveRecipientsStatus))
	}

	// Provision, then verify wrong key → 144 and valid key → 1.
	key := h.provisionFinalKey()

	findWrong := postKeyed("Find", wbxml.Node(wbxml.TagFindFind), "987654321")
	if findWrong.Tag != wbxml.TagFindFind || findWrong.ChildText(wbxml.TagFindStatus) != "144" {
		t.Errorf("wrong-key Find = (%v, status %q), want (Find, 144)",
			findWrong.Tag, findWrong.ChildText(wbxml.TagFindStatus))
	}
	rrWrong := postKeyed("ResolveRecipients", wbxml.Node(wbxml.TagResolveRecipientsResolveRecipients), "987654321")
	if rrWrong.Tag != wbxml.TagResolveRecipientsResolveRecipients || rrWrong.ChildText(wbxml.TagResolveRecipientsStatus) != "144" {
		t.Errorf("wrong-key ResolveRecipients = (%v, status %q), want (ResolveRecipients, 144)",
			rrWrong.Tag, rrWrong.ChildText(wbxml.TagResolveRecipientsStatus))
	}

	rrOK := postKeyed("ResolveRecipients", wbxml.Node(wbxml.TagResolveRecipientsResolveRecipients,
		wbxml.Text(wbxml.TagResolveRecipientsTo, "alice@example.com")), key)
	if rrOK.ChildText(wbxml.TagResolveRecipientsStatus) != "1" {
		t.Errorf("valid-key ResolveRecipients Status = %q, want 1", rrOK.ChildText(wbxml.TagResolveRecipientsStatus))
	}
}
