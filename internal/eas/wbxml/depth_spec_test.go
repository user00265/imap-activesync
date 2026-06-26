package wbxml_test

import (
	"errors"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// TestUnmarshal_DeepNestingRejectedNotCrashed verifies the decoder rejects a
// pathologically deep element tree (from an untrusted device) with a clean error
// rather than recursing into an unrecoverable stack overflow. Regression guard
// for the missing depth bound.
func TestUnmarshal_DeepNestingRejectedNotCrashed(t *testing.T) {
	// Build a tree nested far past the decoder's cap, all under one valid tag.
	root := wbxml.Node(wbxml.TagAirSyncSync)
	cur := root
	for range 5000 {
		child := wbxml.Node(wbxml.TagAirSyncSync)
		cur.Append(child)
		cur = child
	}

	data, err := wbxml.Marshal(root)
	if err != nil {
		t.Fatalf("Marshal deep tree: %v", err)
	}

	// Must return an error, not panic / stack-overflow-crash.
	_, err = wbxml.Unmarshal(data)
	if err == nil {
		t.Fatal("Unmarshal of a pathologically deep document: want an error, got nil")
	}
	if !errors.Is(err, wbxml.ErrMalformed) {
		t.Errorf("deep-nesting error = %v, want it to wrap ErrMalformed", err)
	}
}

// TestUnmarshal_ModestNestingAccepted ensures the cap doesn't reject the modest
// nesting real EAS documents use.
func TestUnmarshal_ModestNestingAccepted(t *testing.T) {
	root := wbxml.Node(wbxml.TagAirSyncSync)
	cur := root
	for range 20 {
		child := wbxml.Node(wbxml.TagAirSyncSync)
		cur.Append(child)
		cur = child
	}
	data, err := wbxml.Marshal(root)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	if _, err := wbxml.Unmarshal(data); err != nil {
		t.Errorf("Unmarshal of a 20-deep document: %v, want success", err)
	}
}
