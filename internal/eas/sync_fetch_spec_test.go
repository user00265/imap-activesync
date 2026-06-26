package eas_test

import (
	"strings"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for the Sync Fetch command ([MS-ASCMD] 2.2.3.63.2): a
// device re-requests the full item for a known ServerId (e.g. to pull a body it
// truncated earlier). The response carries a <Fetch> in <Responses> with Status 1
// and the item's ApplicationData.

// TestSync_FetchReturnsItemData seeds a message, learns its ServerId, then issues
// a Sync containing a Fetch for that ServerId and verifies the full item comes
// back under Responses/Fetch with Status 1.
func TestSync_FetchReturnsItemData(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "boss@example.com", testUser, "Fetch me", "the full body")

	// Initial sync to discover the message's ServerId.
	key := h.prime(inbox)
	rc := h.syncCollection(inbox, key)
	sid := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	if sid == "" {
		t.Fatal("initial Sync did not return the seeded message's ServerId")
	}
	key2 := rc.ChildText(wbxml.TagAirSyncSyncKey)

	// Now Fetch that ServerId by itself.
	fetch := wbxml.Node(wbxml.TagAirSyncFetch, wbxml.Text(wbxml.TagAirSyncServerId, sid))
	rc2 := h.syncCollection(inbox, key2, fetch)

	resp := rc2.Child(wbxml.TagAirSyncResponses)
	if resp == nil {
		t.Fatal("Sync Fetch returned no Responses element")
	}
	fr := resp.Child(wbxml.TagAirSyncFetch)
	if fr == nil {
		t.Fatal("Sync Fetch returned no Fetch response")
	}
	if got := fr.ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Errorf("Fetch Status = %q, want 1 ([MS-ASCMD] 2.2.3.177.17)", got)
	}
	if got := fr.ChildText(wbxml.TagAirSyncServerId); got != sid {
		t.Errorf("Fetch ServerId = %q, want %q", got, sid)
	}
	ad := fr.Child(wbxml.TagAirSyncApplicationData)
	if ad == nil {
		t.Fatal("Fetch response carried no ApplicationData")
	}
	if got := ad.ChildText(wbxml.TagEmailSubject); got != "Fetch me" {
		t.Errorf("fetched Subject = %q, want %q", got, "Fetch me")
	}
}

// TestSync_FetchMIMEBodyIsInlineString verifies that when a device requests the
// full item as MIME (BodyPreference Type 4, [MS-ASAIRS] 2.2.2.22.4), the body
// Data is emitted as a WBXML inline string (STR_I), not OPAQUE. iOS parses an
// OPAQUE body without error but renders it empty; Exchange/Z-Push stream the MIME
// body as a NUL-stripped plain string and that is what iOS displays. Verified
// against the predecessor's working response.
func TestSync_FetchMIMEBodyIsInlineString(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "boss@example.com", testUser, "Open me", "the full body text")

	key := h.prime(inbox)
	rc := h.syncCollection(inbox, key)
	sid := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	key2 := rc.ChildText(wbxml.TagAirSyncSyncKey)

	// Fetch with BodyPreference Type 4 (MIME), as iOS does when opening a message.
	mimeOpts := wbxml.Node(wbxml.TagAirSyncOptions,
		wbxml.Text(wbxml.TagAirSyncMIMESupport, "2"),
		wbxml.Node(wbxml.TagAirSyncBaseBodyPreference,
			wbxml.Text(wbxml.TagAirSyncBaseType, "4")))
	fetch := wbxml.Node(wbxml.TagAirSyncFetch, wbxml.Text(wbxml.TagAirSyncServerId, sid))
	rc2 := h.syncWith(inbox, key2, mimeOpts, fetch)

	fr := rc2.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncFetch)
	if fr == nil {
		t.Fatal("Sync Fetch returned no Fetch response")
	}
	body := fr.Child(wbxml.TagAirSyncApplicationData).Child(wbxml.TagAirSyncBaseBody)
	if body == nil {
		t.Fatal("Fetch response carried no Body")
	}
	if got := body.ChildText(wbxml.TagAirSyncBaseType); got != "4" {
		t.Fatalf("Body Type = %q, want 4 (MIME) for a Type-4 BodyPreference", got)
	}
	data := body.Child(wbxml.TagAirSyncBaseData)
	if data == nil {
		t.Fatal("Body carried no Data element")
	}
	// The crux: Data must be an inline string (STR_I), never OPAQUE bytes.
	if !data.HasText() {
		t.Errorf("MIME Body Data is not a STR_I inline string (emitted as OPAQUE?) — iOS renders this empty")
	}
	if len(data.Bytes()) != 0 {
		t.Errorf("MIME Body Data carries OPAQUE bytes (%d) instead of an inline string", len(data.Bytes()))
	}
	if !strings.Contains(data.Str(), "the full body text") {
		t.Errorf("MIME Body Data missing the message content; got %q", data.Str())
	}
}

// TestSync_FetchUnknownServerId verifies a Fetch for a ServerId that does not
// resolve to a live message does not fabricate item data: the daemon either omits
// the Fetch response or returns a non-success Status, but never a Status 1 with a
// bogus body. (Red/blue: a Fetch must not invent content for a stale ServerId.)
func TestSync_FetchUnknownServerId(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "boss@example.com", testUser, "Real", "body")
	key := h.prime(inbox)
	// Drain the Add so the next Sync is a clean slate.
	rc := h.syncCollection(inbox, key)
	key2 := rc.ChildText(wbxml.TagAirSyncSyncKey)

	// ServerId with a valid collection prefix but a UID that doesn't exist.
	bogus := inbox + ":999999"
	fetch := wbxml.Node(wbxml.TagAirSyncFetch, wbxml.Text(wbxml.TagAirSyncServerId, bogus))
	rc2 := h.syncCollection(inbox, key2, fetch)

	if fr := rc2.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncFetch); fr != nil {
		if got := fr.ChildText(wbxml.TagAirSyncStatus); got == "1" {
			if ad := fr.Child(wbxml.TagAirSyncApplicationData); ad != nil && ad.ChildText(wbxml.TagEmailSubject) != "" {
				t.Errorf("Fetch of an unknown ServerId returned Status 1 with fabricated data")
			}
		}
	}
}
