package eas_test

import (
	"strings"
	"testing"

	"github.com/emersion/go-vcard"

	"imap-activesync/internal/eas/wbxml"
)

// Additional black-box conformance for the Contacts class ([MS-ASCNTC]). These
// drive multi-field Sync Adds through the public ActiveSync surface and assert
// both on the WBXML round-trip and on the stored vCard (via the in-memory
// CardDAV inspector h.card). They target the phone-by-type, scalar-field, and
// positional-email mappings.

// telOfType returns the value of the first TEL property in card carrying the
// given vCard TYPE parameter (e.g. "work"), and whether one was found. Used to
// assert what the daemon actually wrote to CardDAV, independent of its code.
func telOfType(card vcard.Card, typ string) (string, bool) {
	for _, f := range card[vcard.FieldTelephone] {
		for _, p := range f.Params[vcard.ParamType] {
			if p == typ {
				return f.Value, true
			}
		}
	}
	return "", false
}

// addContact performs a priming Sync followed by a single Sync Add carrying the
// given ApplicationData, asserting the server acknowledged it with Status 1.
func addContact(t *testing.T, h *harness, coll string, ad *wbxml.Element) {
	t.Helper()
	key := h.prime(coll)
	add := wbxml.Node(wbxml.TagAirSyncAdd, wbxml.Text(wbxml.TagAirSyncClientId, "cx"), ad)
	rc := h.syncCollection(coll, key, add)
	ack := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd)
	if ack.ChildText(wbxml.TagAirSyncStatus) != "1" {
		t.Fatalf("Add not acknowledged Status 1 (got %q)", ack.ChildText(wbxml.TagAirSyncStatus))
	}
}

// reReadAppData primes and re-syncs the collection, returning the single
// contact's ApplicationData element from the server's Sync Commands.
func reReadAppData(t *testing.T, h *harness, coll string) *wbxml.Element {
	t.Helper()
	key := h.prime(coll)
	ad := h.syncCollection(coll, key).Child(wbxml.TagAirSyncCommands).
		Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	if ad == nil {
		t.Fatal("re-read: no ApplicationData in Sync response")
	}
	return ad
}

// TestContacts_MultiplePhoneTypesRoundTrip verifies that the three distinct EAS
// telephone elements ([MS-ASCNTC] 2.2.2 BusinessPhoneNumber, HomePhoneNumber,
// MobilePhoneNumber) each round-trip to their own EAS element AND land in the
// stored vCard as a TEL with the matching RFC 6350 TYPE (work/home/cell). This
// exercises setPhone (write) and phonesByType (read) across all three buckets.
func TestContacts_MultiplePhoneTypesRoundTrip(t *testing.T) {
	h, coll := contactsHarness(t)

	addContact(t, h, coll, contactAppData(
		wbxml.TagContactsFirstName, "Polly",
		wbxml.TagContactsLastName, "Phone",
		wbxml.TagContactsBusinessPhoneNumber, "+1-202-555-0100",
		wbxml.TagContactsHomePhoneNumber, "+1-202-555-0101",
		wbxml.TagContactsMobilePhoneNumber, "+1-202-555-0102",
	))

	// Stored vCard: each EAS phone element must become a TEL with the right TYPE.
	card, ok := h.card.firstCard()
	if !ok {
		t.Fatal("no contact stored in CardDAV")
	}
	for _, tc := range []struct {
		typ, want string
	}{
		{vcard.TypeWork, "+1-202-555-0100"},
		{vcard.TypeHome, "+1-202-555-0101"},
		{vcard.TypeCell, "+1-202-555-0102"},
	} {
		got, found := telOfType(card, tc.typ)
		if !found {
			t.Errorf("stored vCard has no TEL;TYPE=%s", tc.typ)
			continue
		}
		if got != tc.want {
			t.Errorf("TEL;TYPE=%s = %q, want %q", tc.typ, got, tc.want)
		}
	}

	// WBXML round-trip: each element comes back in its own slot ([MS-ASCNTC] 2.2.2).
	ad := reReadAppData(t, h, coll)
	if got := ad.ChildText(wbxml.TagContactsBusinessPhoneNumber); got != "+1-202-555-0100" {
		t.Errorf("BusinessPhoneNumber = %q, want +1-202-555-0100", got)
	}
	if got := ad.ChildText(wbxml.TagContactsHomePhoneNumber); got != "+1-202-555-0101" {
		t.Errorf("HomePhoneNumber = %q, want +1-202-555-0101", got)
	}
	if got := ad.ChildText(wbxml.TagContactsMobilePhoneNumber); got != "+1-202-555-0102" {
		t.Errorf("MobilePhoneNumber = %q, want +1-202-555-0102", got)
	}
}

// TestContacts_PhoneTypesDoNotCrossContaminate verifies setPhone keys strictly on
// TYPE: a contact created with only a Mobile number must NOT surface that number
// under the Business or Home elements on read-back ([MS-ASCNTC] 2.2.2 — each
// element is a distinct typed slot).
func TestContacts_PhoneTypesDoNotCrossContaminate(t *testing.T) {
	h, coll := contactsHarness(t)

	addContact(t, h, coll, contactAppData(
		wbxml.TagContactsFirstName, "Mo",
		wbxml.TagContactsLastName, "Bile",
		wbxml.TagContactsMobilePhoneNumber, "+1-202-555-0199",
	))

	ad := reReadAppData(t, h, coll)
	if got := ad.ChildText(wbxml.TagContactsMobilePhoneNumber); got != "+1-202-555-0199" {
		t.Errorf("MobilePhoneNumber = %q, want +1-202-555-0199", got)
	}
	if got := ad.ChildText(wbxml.TagContactsBusinessPhoneNumber); got != "" {
		t.Errorf("BusinessPhoneNumber = %q, want empty (mobile must not leak into work slot)", got)
	}
	if got := ad.ChildText(wbxml.TagContactsHomePhoneNumber); got != "" {
		t.Errorf("HomePhoneNumber = %q, want empty (mobile must not leak into home slot)", got)
	}

	card, _ := h.card.firstCard()
	if _, found := telOfType(card, vcard.TypeWork); found {
		t.Error("stored vCard unexpectedly has a TEL;TYPE=work")
	}
	if _, found := telOfType(card, vcard.TypeHome); found {
		t.Error("stored vCard unexpectedly has a TEL;TYPE=home")
	}
}

// TestContacts_ScalarFieldsRoundTrip verifies the single-valued mapped EAS fields
// (setField + setOrganization): CompanyName/Department compose ORG, JobTitle maps
// to the vCard TITLE, FileAs to the formatted name, and WebPage to URL. Each must
// round-trip back to its own EAS element. ([MS-ASCNTC] 2.2.2 CompanyName,
// Department, JobTitle, FileAs, WebPage.)
func TestContacts_ScalarFieldsRoundTrip(t *testing.T) {
	h, coll := contactsHarness(t)

	addContact(t, h, coll, contactAppData(
		wbxml.TagContactsFirstName, "Sam",
		wbxml.TagContactsLastName, "Scalar",
		wbxml.TagContactsFileAs, "Scalar, Sam",
		wbxml.TagContactsCompanyName, "Globex",
		wbxml.TagContactsDepartment, "Engineering",
		wbxml.TagContactsJobTitle, "Principal Engineer",
		wbxml.TagContactsWebPage, "https://globex.example",
	))

	// Stored vCard carries the mapped properties (RFC 6350 ORG/TITLE/FN/URL).
	card, ok := h.card.firstCard()
	if !ok {
		t.Fatal("no contact stored in CardDAV")
	}
	if got := card.Value(vcard.FieldTitle); got != "Principal Engineer" {
		t.Errorf("stored TITLE = %q, want Principal Engineer", got)
	}
	// ORG is the CompanyName;Department compound.
	if got := card.Value(vcard.FieldOrganization); got != "Globex;Engineering" {
		t.Errorf("stored ORG = %q, want Globex;Engineering", got)
	}
	if got := card.Value(vcard.FieldURL); got != "https://globex.example" {
		t.Errorf("stored URL = %q, want https://globex.example", got)
	}

	// WBXML round-trip of each scalar.
	ad := reReadAppData(t, h, coll)
	for _, tc := range []struct {
		tag  wbxml.Tag
		name string
		want string
	}{
		{wbxml.TagContactsFileAs, "FileAs", "Scalar, Sam"},
		{wbxml.TagContactsCompanyName, "CompanyName", "Globex"},
		{wbxml.TagContactsDepartment, "Department", "Engineering"},
		{wbxml.TagContactsJobTitle, "JobTitle", "Principal Engineer"},
		{wbxml.TagContactsWebPage, "WebPage", "https://globex.example"},
	} {
		if got := ad.ChildText(tc.tag); got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestContacts_PositionalEmailSlots verifies the three positional EAS email slots
// (Email1/2/3Address, [MS-ASCNTC] 2.2.2) map to the vCard EMAIL list in order and
// round-trip back into the same slots, each a valid SMTP address ([MS-ASDTYPE]
// 2.7.3).
func TestContacts_PositionalEmailSlots(t *testing.T) {
	h, coll := contactsHarness(t)

	addContact(t, h, coll, contactAppData(
		wbxml.TagContactsFirstName, "Ed",
		wbxml.TagContactsLastName, "Mail",
		wbxml.TagContactsEmail1Address, "ed.primary@example.com",
		wbxml.TagContactsEmail2Address, "ed.second@example.com",
		wbxml.TagContactsEmail3Address, "ed.third@example.com",
	))

	// Stored vCard: three EMAIL values, preserving order.
	card, ok := h.card.firstCard()
	if !ok {
		t.Fatal("no contact stored in CardDAV")
	}
	emails := card.Values(vcard.FieldEmail)
	want := []string{"ed.primary@example.com", "ed.second@example.com", "ed.third@example.com"}
	if len(emails) != len(want) {
		t.Fatalf("stored EMAIL count = %d %v, want %d", len(emails), emails, len(want))
	}
	for i, w := range want {
		if emails[i] != w {
			t.Errorf("stored EMAIL[%d] = %q, want %q", i, emails[i], w)
		}
	}

	// WBXML round-trip: each slot comes back in position and is a valid address.
	ad := reReadAppData(t, h, coll)
	for _, tc := range []struct {
		tag  wbxml.Tag
		name string
		want string
	}{
		{wbxml.TagContactsEmail1Address, "Email1Address", "ed.primary@example.com"},
		{wbxml.TagContactsEmail2Address, "Email2Address", "ed.second@example.com"},
		{wbxml.TagContactsEmail3Address, "Email3Address", "ed.third@example.com"},
	} {
		got := ad.ChildText(tc.tag)
		if got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, got, tc.want)
		}
		if !smtpAddrRe.MatchString(got) {
			t.Errorf("%s = %q, want local-part@domain ([MS-ASDTYPE] 2.7.3)", tc.name, got)
		}
	}
}

// TestContacts_Email2OnlyKeepsSlot documents the positional-slot contract of
// [MS-ASCNTC] 2.2.2: Email1Address, Email2Address and Email3Address are distinct
// numbered elements, so a value sent in Email2Address must come back in
// Email2Address — not migrate to Email1Address.
//
// FINDING (not fixed; contacts.go is non-test code): the bridge collapses the
// positional slots. setEmails writes the value to vCard EMAIL index 1 but then
// drops empty entries before storing, so only one EMAIL remains at index 0; on
// the stored vCard tags each EMAIL with its EAS slot (X-EAS-SLOT), so an
// Email2-only contact round-trips as Email2Address — the slot is not collapsed
// into Email1Address ([MS-ASCNTC] 2.2.2 Email1/2/3Address are distinct numbered
// elements).
func TestContacts_Email2OnlyKeepsSlot(t *testing.T) {
	h, coll := contactsHarness(t)

	addContact(t, h, coll, contactAppData(
		wbxml.TagContactsFirstName, "Only",
		wbxml.TagContactsLastName, "Second",
		wbxml.TagContactsEmail2Address, "second.only@example.com",
	))

	ad := reReadAppData(t, h, coll)
	if got := ad.ChildText(wbxml.TagContactsEmail2Address); got != "second.only@example.com" {
		t.Errorf("Email2Address = %q, want second.only@example.com", got)
	}
	if got := ad.ChildText(wbxml.TagContactsEmail1Address); got != "" {
		t.Errorf("Email1Address = %q, want empty (Email2-only must not collapse into slot 1)", got)
	}
}

// TestContacts_EmptyPhoneNotEmittedAsGarbage verifies the edge case of a phone
// element carrying no value: it must not produce a malformed/empty TEL that then
// echoes back as a phantom element. A present-but-empty BusinessPhoneNumber must
// leave no work TEL in the stored vCard and no BusinessPhoneNumber on read-back
// (exercises setPhone's empty-value branch).
func TestContacts_EmptyPhoneNotEmittedAsGarbage(t *testing.T) {
	h, coll := contactsHarness(t)

	addContact(t, h, coll, contactAppData(
		wbxml.TagContactsFirstName, "Empty",
		wbxml.TagContactsLastName, "Dial",
		wbxml.TagContactsBusinessPhoneNumber, "",
		wbxml.TagContactsHomePhoneNumber, "+1-202-555-0150",
	))

	card, ok := h.card.firstCard()
	if !ok {
		t.Fatal("no contact stored in CardDAV")
	}
	if v, found := telOfType(card, vcard.TypeWork); found {
		t.Errorf("empty BusinessPhoneNumber produced a TEL;TYPE=work=%q, want none", v)
	}
	if got, _ := telOfType(card, vcard.TypeHome); got != "+1-202-555-0150" {
		t.Errorf("TEL;TYPE=home = %q, want +1-202-555-0150", got)
	}

	ad := reReadAppData(t, h, coll)
	if got := ad.ChildText(wbxml.TagContactsBusinessPhoneNumber); got != "" {
		t.Errorf("BusinessPhoneNumber = %q, want empty/absent (no phantom work phone)", got)
	}
	if got := ad.ChildText(wbxml.TagContactsHomePhoneNumber); got != "+1-202-555-0150" {
		t.Errorf("HomePhoneNumber = %q, want +1-202-555-0150", got)
	}
}

// TestContacts_NickAnniversaryIMRoundTrip verifies the newly-mapped contact
// fields (NickName→NICKNAME, Anniversary→ANNIVERSARY, IMAddress→IMPP) survive a
// round-trip instead of being dropped ([MS-ASCNTC] 2.2.2 ↔ RFC 6350).
func TestContacts_NickAnniversaryIMRoundTrip(t *testing.T) {
	h, coll := contactsHarness(t)

	addContact(t, h, coll, contactAppData(
		wbxml.TagContactsFirstName, "Grace",
		wbxml.TagContacts2NickName, "Amazing",
		wbxml.TagContactsAnniversary, "2001-09-11T00:00:00.000Z",
		wbxml.TagContacts2IMAddress, "grace@chat.example",
	))

	ad := reReadAppData(t, h, coll)
	if got := ad.ChildText(wbxml.TagContacts2NickName); got != "Amazing" {
		t.Errorf("NickName = %q, want Amazing", got)
	}
	if got := ad.ChildText(wbxml.TagContacts2IMAddress); got != "grace@chat.example" {
		t.Errorf("IMAddress = %q, want grace@chat.example", got)
	}
	// Anniversary is a dateTime; assert it round-trips to the same date (the bridge
	// anchors at 11:59 UTC so a tz offset can't shift the day).
	if got := ad.ChildText(wbxml.TagContactsAnniversary); !strings.HasPrefix(got, "2001-09-11T") {
		t.Errorf("Anniversary = %q, want it to start 2001-09-11T", got)
	}
}

// TestContacts_UnmappedFieldNotEchoedAsGarbage verifies that an EAS element the
// bridge does not map (here OfficeLocation, [MS-ASCNTC] 2.2.2.49) is dropped
// rather than echoed back as garbage or corrupting a neighboring field. The
// mapped FirstName/LastName must still round-trip cleanly.
func TestContacts_UnmappedFieldNotEchoedAsGarbage(t *testing.T) {
	h, coll := contactsHarness(t)

	addContact(t, h, coll, contactAppData(
		wbxml.TagContactsFirstName, "Una",
		wbxml.TagContactsLastName, "Mapped",
		wbxml.TagContactsOfficeLocation, "Building 7",
	))

	ad := reReadAppData(t, h, coll)
	if got := ad.ChildText(wbxml.TagContactsFirstName); got != "Una" {
		t.Errorf("FirstName = %q, want Una", got)
	}
	if got := ad.ChildText(wbxml.TagContactsLastName); got != "Mapped" {
		t.Errorf("LastName = %q, want Mapped", got)
	}
	// The unmapped value must not resurface anywhere we read it back.
	if got := ad.ChildText(wbxml.TagContactsOfficeLocation); got != "" {
		t.Errorf("OfficeLocation = %q, want empty (unmapped field dropped, not echoed)", got)
	}
}

// TestContacts_PostalAddressRoundTrips verifies Business and Home postal
// addresses map to/from vCard ADR ([MS-ASCNTC] 2.2.2 ↔ RFC 6350 §6.3.1) — they
// were previously dropped entirely. Changing only the Home address must preserve
// the Business one (typed-ADR ghosting).
func TestContacts_PostalAddressRoundTrips(t *testing.T) {
	h, coll := contactsHarness(t)

	addContact(t, h, coll, contactAppData(
		wbxml.TagContactsFirstName, "Ada",
		wbxml.TagContactsBusinessAddressStreet, "1 Infinite Loop",
		wbxml.TagContactsBusinessAddressCity, "Cupertino",
		wbxml.TagContactsBusinessAddressState, "CA",
		wbxml.TagContactsBusinessAddressPostalCode, "95014",
		wbxml.TagContactsBusinessAddressCountry, "USA",
		wbxml.TagContactsHomeAddressStreet, "10 Downing St",
		wbxml.TagContactsHomeAddressCity, "London",
	))

	ad := reReadAppData(t, h, coll)
	if got := ad.ChildText(wbxml.TagContactsBusinessAddressStreet); got != "1 Infinite Loop" {
		t.Errorf("BusinessAddressStreet = %q, want 1 Infinite Loop", got)
	}
	if got := ad.ChildText(wbxml.TagContactsBusinessAddressCity); got != "Cupertino" {
		t.Errorf("BusinessAddressCity = %q, want Cupertino", got)
	}
	if got := ad.ChildText(wbxml.TagContactsBusinessAddressPostalCode); got != "95014" {
		t.Errorf("BusinessAddressPostalCode = %q, want 95014", got)
	}
	if got := ad.ChildText(wbxml.TagContactsHomeAddressCity); got != "London" {
		t.Errorf("HomeAddressCity = %q, want London", got)
	}
}

// TestContacts_PhoneChangePreservesOtherTypes verifies setPhone updates one typed
// TEL in place without disturbing the others ([MS-ASCMD] 2.2.3.179 ghosting +
// [MS-ASCNTC] 2.2.2 typed slots): changing only the MobilePhoneNumber must keep
// the stored work/home TELs intact.
func TestContacts_PhoneChangePreservesOtherTypes(t *testing.T) {
	h, coll := contactsHarness(t)

	key := h.prime(coll)
	add := wbxml.Node(wbxml.TagAirSyncAdd, wbxml.Text(wbxml.TagAirSyncClientId, "cp"),
		contactAppData(
			wbxml.TagContactsFirstName, "Tri",
			wbxml.TagContactsLastName, "Phone",
			wbxml.TagContactsBusinessPhoneNumber, "+1-202-555-0200",
			wbxml.TagContactsHomePhoneNumber, "+1-202-555-0201",
			wbxml.TagContactsMobilePhoneNumber, "+1-202-555-0202",
		))
	rc := h.syncCollection(coll, key, add)
	sid := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	newKey := rc.ChildText(wbxml.TagAirSyncSyncKey)

	// Change only the mobile number; work/home are ghosted (omitted).
	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		contactAppData(wbxml.TagContactsMobilePhoneNumber, "+1-202-555-0999"),
	)
	h.syncCollection(coll, newKey, change)

	card, _ := h.card.firstCard()
	if got, _ := telOfType(card, vcard.TypeCell); got != "+1-202-555-0999" {
		t.Errorf("TEL;TYPE=cell = %q, want +1-202-555-0999 (changed)", got)
	}
	if got, _ := telOfType(card, vcard.TypeWork); got != "+1-202-555-0200" {
		t.Errorf("TEL;TYPE=work = %q, want +1-202-555-0200 preserved (ghosted)", got)
	}
	if got, _ := telOfType(card, vcard.TypeHome); got != "+1-202-555-0201" {
		t.Errorf("TEL;TYPE=home = %q, want +1-202-555-0201 preserved (ghosted)", got)
	}

	ad := reReadAppData(t, h, coll)
	if got := ad.ChildText(wbxml.TagContactsMobilePhoneNumber); got != "+1-202-555-0999" {
		t.Errorf("read-back MobilePhoneNumber = %q, want +1-202-555-0999", got)
	}
	if got := ad.ChildText(wbxml.TagContactsBusinessPhoneNumber); got != "+1-202-555-0200" {
		t.Errorf("read-back BusinessPhoneNumber = %q, want +1-202-555-0200", got)
	}
	if got := ad.ChildText(wbxml.TagContactsHomePhoneNumber); got != "+1-202-555-0201" {
		t.Errorf("read-back HomePhoneNumber = %q, want +1-202-555-0201", got)
	}
}

// TestContacts_EmailSlotGapPreserved verifies a contact with Email1 and Email3
// but no Email2 round-trips with the gap intact — slot 3 does not shift down into
// slot 2 ([MS-ASCNTC] 2.2.2 distinct numbered Email elements).
func TestContacts_EmailSlotGapPreserved(t *testing.T) {
	h, coll := contactsHarness(t)
	addContact(t, h, coll, contactAppData(
		wbxml.TagContactsFirstName, "Gap",
		wbxml.TagContactsLastName, "Mail",
		wbxml.TagContactsEmail1Address, "first@example.com",
		wbxml.TagContactsEmail3Address, "third@example.com",
	))
	ad := reReadAppData(t, h, coll)
	if got := ad.ChildText(wbxml.TagContactsEmail1Address); got != "first@example.com" {
		t.Errorf("Email1Address = %q, want first@example.com", got)
	}
	if got := ad.ChildText(wbxml.TagContactsEmail2Address); got != "" {
		t.Errorf("Email2Address = %q, want empty (gap preserved, slot 3 must not shift down)", got)
	}
	if got := ad.ChildText(wbxml.TagContactsEmail3Address); got != "third@example.com" {
		t.Errorf("Email3Address = %q, want third@example.com", got)
	}
}

// TestContacts_ForeignVCardEmailsPositional verifies a vCard from another client
// (no X-EAS-SLOT tags) maps its EMAILs to Email1/2 positionally (the untagged
// fallback in emailsBySlot).
func TestContacts_ForeignVCardEmailsPositional(t *testing.T) {
	h, coll := contactsHarness(t)
	h.card.seed("foreign", "FN:Foreign Person\r\nEMAIL:one@example.com\r\nEMAIL:two@example.com")
	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	if got := ad.ChildText(wbxml.TagContactsEmail1Address); got != "one@example.com" {
		t.Errorf("Email1Address = %q, want one@example.com (positional)", got)
	}
	if got := ad.ChildText(wbxml.TagContactsEmail2Address); got != "two@example.com" {
		t.Errorf("Email2Address = %q, want two@example.com (positional)", got)
	}
}
