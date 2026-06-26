package eas

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"strconv"

	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/store"
)

// policyTypeWBXML is the only provisioning policy type EAS clients request.
const policyTypeWBXML = "MS-EAS-Provisioning-WBXML"

// Provision Status values. Success / protocol error are the top-level
// Status (Provision) ([MS-ASPROV] 2.2.2.54.2). UnknownPolicyType (3) is a
// per-Policy Status (Policy) value ([MS-ASPROV] 2.2.2.54.1: "Unknown PolicyType
// value") — emitted on the <Policy> element, not the top-level Status.
const (
	provStatusSuccess  = 1
	provStatusProtocol = 2
	// provStatusServerError is the top-level (Provision-scope) "general server
	// error" ([MS-ASPROV] 2.2.2.54.2). It shares the numeric value 3 with the
	// per-Policy "Unknown PolicyType" below; the two live at different scopes.
	provStatusServerError       = 3
	provStatusUnknownPolicyType = 3 // per-Policy: unsupported PolicyType ([MS-ASPROV] 2.2.2.54.1)
	provStatusKeyMismatch       = 5 // per-Policy: client acknowledged the wrong policy key
)

// handleProvision implements the [MS-ASPROV] two-phase handshake. The daemon is
// an IMAP bridge that cannot enforce device restrictions, so it issues a
// permissive policy and a policy key, letting devices proceed.
//
// Phase detection: the initial request's Policy carries only PolicyType; the
// acknowledgment request's Policy also carries a PolicyKey. The initial
// response includes the policy Data (EASProvisionDoc); the acknowledgment
// response does not.
func (s *Server) handleProvision(_ context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagProvisionProvision {
		return provisionStatus(provStatusProtocol), nil
	}

	hasDeviceInfo := root.Child(wbxml.TagSettingsDeviceInformation) != nil
	policies := root.Child(wbxml.TagProvisionPolicies)
	var policy *wbxml.Element
	if policies != nil {
		policy = policies.Child(wbxml.TagProvisionPolicy)
	}
	if policy == nil {
		return provisionStatus(provStatusProtocol), nil
	}

	policyType := policy.ChildText(wbxml.TagProvisionPolicyType)
	if policyType == "" {
		policyType = policyTypeWBXML
	}
	// [MS-ASPROV] 2.2.2.43: PolicyType must be a supported provisioning format.
	// This daemon emits only MS-EAS-Provisioning-WBXML; reject anything else
	// (including the legacy MS-WAP-Provisioning-XML, which 16.1 clients never
	// request) with Status 3 and issue no policy key — fail closed.
	//
	// Status placement worth revisiting: we set the top-level (global) Status to 1
	// and carry the rejection as the per-policy Status 3. That mirrors Exchange
	// (the command was processed; the individual policy was rejected). A reader
	// could argue the global Status should also be non-1; the spec's Status table
	// scopes "Unknown PolicyType" at the policy level, so the per-policy 3 is the
	// authoritative signal and is what the client keys on.
	if policyType != policyTypeWBXML {
		req.Log.Notice("provision: unsupported PolicyType rejected", "type", policyType)
		return wbxml.Node(wbxml.TagProvisionProvision,
			wbxml.Text(wbxml.TagProvisionStatus, strconv.Itoa(provStatusSuccess)),
			wbxml.Node(wbxml.TagProvisionPolicies,
				wbxml.Node(wbxml.TagProvisionPolicy,
					wbxml.Text(wbxml.TagProvisionPolicyType, policyType),
					wbxml.Text(wbxml.TagProvisionStatus, strconv.Itoa(provStatusUnknownPolicyType)),
				))), nil
	}
	ack := policy.Child(wbxml.TagProvisionPolicyKey) != nil

	// On acknowledgment the client echoes the key issued in phase 1; verify it
	// against the stored key. A mismatch means the client acked the wrong key
	// ([MS-ASPROV] 2.2.2.54.1 Status 5; 3.2.5.1.2.1 requires this check).
	if ack {
		presented := policy.ChildText(wbxml.TagProvisionPolicyKey)
		if acc, ok, _ := s.store.GetAccount(req.Account.Ref); ok && acc.PolicyKey != 0 &&
			presented != strconv.FormatUint(uint64(acc.PolicyKey), 10) {
			req.Log.Notice("provision: acknowledgment presented the wrong policy key")
			return wbxml.Node(wbxml.TagProvisionProvision,
				wbxml.Text(wbxml.TagProvisionStatus, strconv.Itoa(provStatusSuccess)),
				wbxml.Node(wbxml.TagProvisionPolicies,
					wbxml.Node(wbxml.TagProvisionPolicy,
						wbxml.Text(wbxml.TagProvisionPolicyType, policyType),
						wbxml.Text(wbxml.TagProvisionStatus, strconv.Itoa(provStatusKeyMismatch)),
					))), nil
		}
	}

	// Issue and persist a policy key for this (device, account).
	key := newPolicyKey()
	if err := s.setPolicyKey(req.Account.Ref, key); err != nil {
		// A persisted key the client can't rely on is worse than a clean failure:
		// report a server error in-band rather than leaking an HTTP 500.
		req.Log.Error("provision: persisting policy key failed", "err", err)
		return provisionStatus(provStatusServerError), nil
	}
	keyStr := strconv.FormatUint(uint64(key), 10)
	if ack {
		req.Log.Debug("provision: policy acknowledged")
	} else {
		req.Log.Debug("provision: policy issued")
	}

	// Response order ([MS-ASPROV] 2.2.2.44): DeviceInformation, Status, Policies.
	resp := wbxml.Node(wbxml.TagProvisionProvision)
	if hasDeviceInfo {
		resp.Append(wbxml.Node(wbxml.TagSettingsDeviceInformation,
			wbxml.Text(wbxml.TagSettingsStatus, "1"),
		))
	}
	resp.Append(wbxml.Text(wbxml.TagProvisionStatus, strconv.Itoa(provStatusSuccess)))

	policyResp := wbxml.Node(wbxml.TagProvisionPolicy,
		wbxml.Text(wbxml.TagProvisionPolicyType, policyType),
		wbxml.Text(wbxml.TagProvisionStatus, strconv.Itoa(provStatusSuccess)),
		wbxml.Text(wbxml.TagProvisionPolicyKey, keyStr),
	)
	if !ack {
		policyResp.Append(wbxml.Node(wbxml.TagProvisionData, easProvisionDoc()))
	}
	resp.Append(wbxml.Node(wbxml.TagProvisionPolicies, policyResp))
	return resp, nil
}

// easProvisionDoc returns a permissive policy: no device password required, so
// the device is not asked to enforce restrictions the bridge cannot verify.
func easProvisionDoc() *wbxml.Element {
	return wbxml.Node(wbxml.TagProvisionEASProvisionDoc,
		wbxml.Text(wbxml.TagProvisionDevicePasswordEnabled, "0"),
		wbxml.Text(wbxml.TagProvisionAlphanumericDevicePasswordRequired, "0"),
		wbxml.Text(wbxml.TagProvisionPasswordRecoveryEnabled, "0"),
		wbxml.Text(wbxml.TagProvisionAttachmentsEnabled, "1"),
		wbxml.Text(wbxml.TagProvisionAllowSimpleDevicePassword, "1"),
	)
}

// provisionStatus builds a minimal Provision response carrying only a top-level
// status (used for protocol errors).
func provisionStatus(code int) *wbxml.Element {
	return wbxml.Node(wbxml.TagProvisionProvision,
		wbxml.Text(wbxml.TagProvisionStatus, strconv.Itoa(code)),
	)
}

func (s *Server) setPolicyKey(ref store.AccountRef, key uint32) error {
	acc, ok, err := s.store.GetAccount(ref)
	if err != nil {
		return err
	}
	if !ok {
		// Resolve registers the account before any handler runs, so this is a
		// should-never-happen; surface it rather than silently issuing a key the
		// store won't retain.
		s.log.Warn("provision: account absent when persisting policy key", "account", ref.Account, "device", ref.DeviceID)
		return nil
	}
	acc.PolicyKey = key
	return s.store.PutAccount(acc)
}

func newPolicyKey() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	k := binary.BigEndian.Uint32(b[:])
	if k == 0 {
		k = 1 // a policy key of 0 means "no policy" to clients.
	}
	return k
}
