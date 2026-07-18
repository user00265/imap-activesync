package eas_test

import (
	"regexp"
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Spec-driven conformance for the Contacts class ([MS-ASCNTC]) and the ghosting
// rules of [MS-ASCMD] 2.2.3.179. Backed by an in-memory CardDAV server.

var smtpAddrRe = regexp.MustCompile(`^[^@\s]+@[^@\s]+$`)

func contactsHarness(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t, harnessOpts{modules: "  contacts: true\n", carddav: true})
	// [MS-ASCMD] 2.2.3.186.2: a Contacts folder is advertised with Type 9.
	return h, h.folderOfType("9")
}

// contactAppData builds a Contacts-class ApplicationData from name/value pairs of
// (tag, value).
func contactAppData(fields ...any) *wbxml.Element {
	ad := wbxml.Node(wbxml.TagAirSyncApplicationData)
	for i := 0; i+1 < len(fields); i += 2 {
		ad.Append(wbxml.Text(fields[i].(wbxml.Tag), fields[i+1].(string)))
	}
	return ad
}

// TestContacts_FolderAdvertised verifies a Contacts folder (Type 9) is advertised
// when the module is enabled ([MS-ASCMD] 2.2.1.5, 2.2.3.186.2).
func TestContacts_FolderAdvertised(t *testing.T) {
	h := newHarness(t, harnessOpts{modules: "  contacts: true\n", carddav: true})
	var found bool
	for _, f := range h.folderSync() {
		if f.typ == "9" {
			found = true
		}
	}
	if !found {
		t.Fatal("FolderSync advertised no Type-9 (Contacts) folder")
	}
}

// TestContacts_CreateAndRoundTrip verifies a Sync Add creates a contact (written
// to CardDAV) that round-trips with spec-conformant element formats: Email1Address
// is an e-mail address ([MS-ASDTYPE] 2.7.3) and Birthday is a dateTime
// ([MS-ASCNTC] 2.2.2.6, [MS-ASDTYPE] 2.3).
func TestContacts_CreateAndRoundTrip(t *testing.T) {
	h, coll := contactsHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "c1"),
		contactAppData(
			wbxml.TagContactsFirstName, "Alice",
			wbxml.TagContactsLastName, "Anderson",
			wbxml.TagContactsEmail1Address, "alice@example.com",
			wbxml.TagContactsCompanyName, "Acme",
			wbxml.TagContactsBirthday, "1990-04-01T00:00:00.000Z",
		),
	)
	rc := h.syncCollection(coll, key, add)

	ack := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd)
	if ack.ChildText(wbxml.TagAirSyncStatus) != "1" || ack.ChildText(wbxml.TagAirSyncServerId) == "" {
		t.Fatalf("Add not acknowledged with Status 1 + ServerId (got status=%q id=%q)",
			ack.ChildText(wbxml.TagAirSyncStatus), ack.ChildText(wbxml.TagAirSyncServerId))
	}
	// The daemon must have written the contact to the CardDAV backend.
	if n := h.card.count(); n != 1 {
		t.Fatalf("CardDAV backend holds %d objects after Add, want 1", n)
	}

	// Round-trip: re-read and check the values + formats.
	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	ad := rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)

	if got := ad.ChildText(wbxml.TagContactsFirstName); got != "Alice" {
		t.Errorf("FirstName = %q, want Alice", got)
	}
	if got := ad.ChildText(wbxml.TagContactsLastName); got != "Anderson" {
		t.Errorf("LastName = %q, want Anderson", got)
	}
	if got := ad.ChildText(wbxml.TagContactsCompanyName); got != "Acme" {
		t.Errorf("CompanyName = %q, want Acme", got)
	}
	if got := ad.ChildText(wbxml.TagContactsEmail1Address); !smtpAddrRe.MatchString(got) {
		t.Errorf("Email1Address = %q, want local-part@domain ([MS-ASDTYPE] 2.7.3)", got)
	}
	if got := ad.ChildText(wbxml.TagContactsBirthday); !dateTimeRe.MatchString(got) {
		t.Errorf("Birthday = %q, want dateTime ([MS-ASCNTC] 2.2.2.6, [MS-ASDTYPE] 2.3)", got)
	}
}

// TestContacts_MalformedBirthdayNotEchoed verifies a non-date Birthday is not
// surfaced verbatim: the output is a valid dateTime ([MS-ASCNTC] 2.2.2.6 →
// [MS-ASDTYPE] 2.3) or absent, never the garbage input.
func TestContacts_MalformedBirthdayNotEchoed(t *testing.T) {
	h, coll := contactsHarness(t)
	key := h.prime(coll)
	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "c1"),
		contactAppData(
			wbxml.TagContactsFirstName, "Bad",
			wbxml.TagContactsLastName, "Birthday",
			wbxml.TagContactsBirthday, "not-a-date",
		))
	h.syncCollection(coll, key, add)

	key2 := h.prime(coll)
	ad := h.syncCollection(coll, key2).Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).
		Child(wbxml.TagAirSyncApplicationData)
	if out := ad.ChildText(wbxml.TagContactsBirthday); out != "" && !dateTimeRe.MatchString(out) {
		t.Errorf("server emitted malformed Birthday=%q; want valid dateTime or absent", out)
	}
}

// TestContacts_DeleteRemovesObject verifies a Sync Delete removes the contact
// from the CardDAV backend and from subsequent syncs ([MS-ASCMD] 2.2.3.25).
func TestContacts_DeleteRemovesObject(t *testing.T) {
	h, coll := contactsHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "c1"),
		contactAppData(wbxml.TagContactsFirstName, "Temp", wbxml.TagContactsLastName, "Orary"))
	rc := h.syncCollection(coll, key, add)
	sid := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	if h.card.count() != 1 {
		t.Fatalf("precondition: want 1 contact after Add")
	}
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	del := wbxml.Node(wbxml.TagAirSyncDelete, wbxml.Text(wbxml.TagAirSyncServerId, sid))
	h.syncCollection(coll, newKey, del)

	if h.card.count() != 0 {
		t.Errorf("after Delete, CardDAV holds %d objects, want 0", h.card.count())
	}
	key2 := h.prime(coll)
	if cmds := h.syncCollection(coll, key2).Child(wbxml.TagAirSyncCommands); cmds != nil {
		if n := len(cmds.ChildrenWith(wbxml.TagAirSyncAdd)); n != 0 {
			t.Errorf("after Delete, Sync still returns %d contact(s), want 0", n)
		}
	}
}

// TestContacts_ChangeGhostsOmittedFields verifies [MS-ASCMD] 2.2.3.179: an
// element absent from a Sync Change is "ghosted" — the server preserves its
// existing value rather than deleting it.
func TestContacts_ChangeGhostsOmittedFields(t *testing.T) {
	h, coll := contactsHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "c1"),
		contactAppData(
			wbxml.TagContactsFirstName, "Alice",
			wbxml.TagContactsLastName, "Anderson",
			wbxml.TagContactsEmail1Address, "alice@example.com",
			wbxml.TagContactsCompanyName, "Acme",
		),
	)
	rc := h.syncCollection(coll, key, add)
	sid := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	// Change only FirstName; everything else is ghosted (omitted).
	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		contactAppData(wbxml.TagContactsFirstName, "Alicia"),
	)
	h.syncCollection(coll, newKey, change)

	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	ad := rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)

	if got := ad.ChildText(wbxml.TagContactsFirstName); got != "Alicia" {
		t.Errorf("FirstName = %q, want Alicia (changed)", got)
	}
	if got := ad.ChildText(wbxml.TagContactsLastName); got != "Anderson" {
		t.Errorf("LastName = %q, want Anderson preserved (ghosted, [MS-ASCMD] 2.2.3.179)", got)
	}
	if got := ad.ChildText(wbxml.TagContactsCompanyName); got != "Acme" {
		t.Errorf("CompanyName = %q, want Acme preserved (ghosted)", got)
	}
	if got := ad.ChildText(wbxml.TagContactsEmail1Address); got != "alice@example.com" {
		t.Errorf("Email1Address = %q, want alice@example.com preserved (ghosted)", got)
	}
}

// TestContacts_SupportedFieldClears verifies [MS-ASCMD] 2.2.3.182: when a
// <Supported> block declares which fields the client manages, absent fields NOT
// listed in <Supported> are cleared on a Change — not ghosted.
func TestContacts_SupportedFieldClears(t *testing.T) {
	h, coll := contactsHarness(t)
	key := h.prime(coll)

	// Add a contact with FirstName, LastName, and CompanyName.
	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "c1"),
		contactAppData(
			wbxml.TagContactsFirstName, "Alice",
			wbxml.TagContactsLastName, "Anderson",
			wbxml.TagContactsCompanyName, "Acme",
		),
	)
	rc := h.syncCollection(coll, key, add)
	sid := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	// Send a Change with <Supported> declaring only FirstName.
	// CompanyName is absent from <Supported> and absent from the Change data,
	// so the server must clear it ([MS-ASCMD] 2.2.3.182).
	supported := wbxml.Node(wbxml.TagAirSyncSupported,
		wbxml.Node(wbxml.TagContactsFirstName),
	)
	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		contactAppData(wbxml.TagContactsFirstName, "Alicia"),
	)
	h.syncWithSupported(coll, newKey, supported, change)

	// Re-prime and fetch to inspect the stored contact.
	key2 := h.prime(coll)
	rc2 := h.syncCollection(coll, key2)
	ad := rc2.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)

	if got := ad.ChildText(wbxml.TagContactsFirstName); got != "Alicia" {
		t.Errorf("FirstName = %q, want Alicia (changed)", got)
	}
	if got := ad.ChildText(wbxml.TagContactsCompanyName); got != "" {
		t.Errorf("CompanyName = %q, want empty (not in <Supported> and absent from Change → must be cleared)", got)
	}
}
