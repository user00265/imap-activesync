package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for the Provision command ([MS-ASPROV]): the two-phase
// download/acknowledge handshake, the PolicyType contract, and the Status
// enumerations (Status (Provision): 1 success; Status (Policy): 1 success,
// 3 unknown PolicyType).

// easPolicyType is the policy format a 14.0+/16.1 client requests ([MS-ASPROV]
// 2.2.2.43 PolicyType).
const easPolicyType = "MS-EAS-Provisioning-WBXML"

// provision sends a Provision request wrapping a single <Policy> and returns the
// Provision response root.
func provision(h *harness, policy *wbxml.Element) *wbxml.Element {
	return h.post("Provision", wbxml.Node(wbxml.TagProvisionProvision,
		wbxml.Node(wbxml.TagProvisionPolicies, policy)))
}

func responsePolicy(resp *wbxml.Element) *wbxml.Element {
	return resp.Child(wbxml.TagProvisionPolicies).Child(wbxml.TagProvisionPolicy)
}

// TestProvision_DownloadPhaseReturnsPolicyAndKey verifies phase 1 (download
// policy settings): the server returns Provision Status 1, Policy Status 1, the
// requested PolicyType, a temporary PolicyKey, and the policy settings in
// Data/EASProvisionDoc ([MS-ASPROV] 3.2.5.1).
func TestProvision_DownloadPhaseReturnsPolicyAndKey(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	resp := provision(h, wbxml.Node(wbxml.TagProvisionPolicy,
		wbxml.Text(wbxml.TagProvisionPolicyType, easPolicyType)))

	if got := resp.ChildText(wbxml.TagProvisionStatus); got != "1" {
		t.Fatalf("Provision Status = %q, want 1 ([MS-ASPROV] Status (Provision))", got)
	}
	policy := responsePolicy(resp)
	if policy == nil {
		t.Fatal("no Policy in Provision response")
	}
	if got := policy.ChildText(wbxml.TagProvisionStatus); got != "1" {
		t.Errorf("Policy Status = %q, want 1 ([MS-ASPROV] Status (Policy))", got)
	}
	if got := policy.ChildText(wbxml.TagProvisionPolicyType); got != easPolicyType {
		t.Errorf("Policy PolicyType = %q, want %q (echoed)", got, easPolicyType)
	}
	if policy.ChildText(wbxml.TagProvisionPolicyKey) == "" {
		t.Error("download phase returned no PolicyKey")
	}
	// Data/EASProvisionDoc carries the policy settings in the download phase.
	data := policy.Child(wbxml.TagProvisionData)
	if data == nil || data.Child(wbxml.TagProvisionEASProvisionDoc) == nil {
		t.Error("download phase returned no Data/EASProvisionDoc ([MS-ASPROV] 2.2.2.24)")
	}
}

// TestProvision_AcknowledgePhaseReturnsFinalKeyNoData verifies phase 2: the
// client acknowledges with the temporary PolicyKey + Status, and the server
// returns Provision Status 1, Policy Status 1, a (final) PolicyKey, and NO Data
// ([MS-ASPROV] 3.2.5.1.1).
func TestProvision_AcknowledgePhaseReturnsFinalKeyNoData(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	// Phase 1.
	first := responsePolicy(provision(h, wbxml.Node(wbxml.TagProvisionPolicy,
		wbxml.Text(wbxml.TagProvisionPolicyType, easPolicyType))))
	tempKey := first.ChildText(wbxml.TagProvisionPolicyKey)
	if tempKey == "" {
		t.Fatal("phase 1 produced no PolicyKey")
	}

	// Phase 2: acknowledge.
	resp := provision(h, wbxml.Node(wbxml.TagProvisionPolicy,
		wbxml.Text(wbxml.TagProvisionPolicyType, easPolicyType),
		wbxml.Text(wbxml.TagProvisionPolicyKey, tempKey),
		wbxml.Text(wbxml.TagProvisionStatus, "1"),
	))
	if got := resp.ChildText(wbxml.TagProvisionStatus); got != "1" {
		t.Fatalf("ack Provision Status = %q, want 1", got)
	}
	policy := responsePolicy(resp)
	if got := policy.ChildText(wbxml.TagProvisionStatus); got != "1" {
		t.Errorf("ack Policy Status = %q, want 1", got)
	}
	if policy.ChildText(wbxml.TagProvisionPolicyKey) == "" {
		t.Error("ack phase returned no (final) PolicyKey")
	}
	if policy.Child(wbxml.TagProvisionData) != nil {
		t.Error("ack phase response must not contain Data ([MS-ASPROV] 3.2.5.1.1)")
	}
}

// TestProvision_UnknownPolicyTypeRejected verifies the negative path: a PolicyType
// that is not one of the spec's two allowed values is rejected with Policy
// Status 3 (Unknown PolicyType value) per [MS-ASPROV] 2.2.2.43 PolicyType /
// 2.2.2.54.1 Status (Policy).
func TestProvision_UnknownPolicyTypeRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})
	resp := provision(h, wbxml.Node(wbxml.TagProvisionPolicy,
		wbxml.Text(wbxml.TagProvisionPolicyType, "Bogus-Provisioning-Format")))

	policy := responsePolicy(resp)
	if policy == nil {
		t.Fatal("no Policy in response")
	}
	if got := policy.ChildText(wbxml.TagProvisionStatus); got != "3" {
		t.Errorf("unknown PolicyType: Policy Status = %q, want 3 (Unknown PolicyType value)", got)
	}
}
