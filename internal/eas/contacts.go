package eas

import (
	"bytes"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-vcard"

	"imap-activesync/internal/eas/wbxml"
)

// renderContactData maps a vCard to EAS Contacts ApplicationData ([MS-ASCNTC]).
func renderContactData(data []byte) *wbxml.Element {
	ad := wbxml.Node(wbxml.TagAirSyncApplicationData)
	card, err := vcard.NewDecoder(bytes.NewReader(data)).Decode()
	if err != nil {
		return ad
	}

	if n := card.Name(); n != nil {
		appendIf(ad, wbxml.TagContactsLastName, n.FamilyName)
		appendIf(ad, wbxml.TagContactsFirstName, n.GivenName)
		appendIf(ad, wbxml.TagContactsMiddleName, n.AdditionalName)
		appendIf(ad, wbxml.TagContactsTitle, n.HonorificPrefix)
		appendIf(ad, wbxml.TagContactsSuffix, n.HonorificSuffix)
	}
	appendIf(ad, wbxml.TagContactsFileAs, card.Value(vcard.FieldFormattedName))

	emailTags := []wbxml.Tag{
		wbxml.TagContactsEmail1Address,
		wbxml.TagContactsEmail2Address,
		wbxml.TagContactsEmail3Address,
	}
	bySlot := emailsBySlot(card)
	for i, tag := range emailTags {
		if v := bySlot[i+1]; v != "" {
			appendIf(ad, tag, v)
		}
	}

	work, home, cell := phonesByType(card)
	appendIf(ad, wbxml.TagContactsBusinessPhoneNumber, work)
	appendIf(ad, wbxml.TagContactsHomePhoneNumber, home)
	appendIf(ad, wbxml.TagContactsMobilePhoneNumber, cell)

	workAddr, homeAddr := addressesByType(card)
	renderAddress(ad, workAddr, businessAddrTags)
	renderAddress(ad, homeAddr, homeAddrTags)

	if org := card.Value(vcard.FieldOrganization); org != "" {
		parts := strings.Split(org, ";")
		appendIf(ad, wbxml.TagContactsCompanyName, strings.TrimSpace(parts[0]))
		if len(parts) > 1 {
			appendIf(ad, wbxml.TagContactsDepartment, strings.TrimSpace(parts[1]))
		}
	}
	appendIf(ad, wbxml.TagContactsJobTitle, card.Value(vcard.FieldTitle))
	appendIf(ad, wbxml.TagContactsWebPage, card.Value(vcard.FieldURL))
	appendIf(ad, wbxml.TagContactsBirthday, easBirthday(card.Value(vcard.FieldBirthday)))
	appendIf(ad, wbxml.TagContacts2NickName, card.Value(vcard.FieldNickname))
	appendIf(ad, wbxml.TagContactsAnniversary, easBirthday(card.Value(vcard.FieldAnniversary)))
	appendIf(ad, wbxml.TagContacts2IMAddress, card.Value(vcard.FieldIMPP))

	if note := card.Value(vcard.FieldNote); note != "" {
		ad.Append(plainBody(note))
	}
	return ad
}

// encodeContact serializes an EAS Contacts ApplicationData into a new vCard.
// Used for client-created contacts (Sync Add).
func encodeContact(ad *wbxml.Element) ([]byte, error) {
	card := vcard.Card{}
	card.SetValue(vcard.FieldVersion, "3.0")
	applyContactToCard(card, ad)
	ensureFormattedName(card)
	return encodeVCard(card)
}

// mergeContact overlays an EAS Contacts ApplicationData onto an existing vCard
// (Sync Change). Only fields present in the ApplicationData are touched; omitted
// fields are ghosted ([MS-ASCMD] 2.2.3.179 Supported) and retain their stored value, as do
// any vCard properties this bridge does not map.
func mergeContact(existing []byte, ad *wbxml.Element) ([]byte, error) {
	card, err := vcard.NewDecoder(bytes.NewReader(existing)).Decode()
	if err != nil {
		return nil, err
	}
	applyContactToCard(card, ad)
	ensureFormattedName(card)
	return encodeVCard(card)
}

func encodeVCard(card vcard.Card) ([]byte, error) {
	var buf bytes.Buffer
	if err := vcard.NewEncoder(&buf).Encode(card); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// ensureFormattedName guarantees a non-empty FN (required by vCard) by composing
// one from the structured name when the client supplied none.
func ensureFormattedName(card vcard.Card) {
	if card.Value(vcard.FieldFormattedName) != "" {
		return
	}
	if n := card.Name(); n != nil {
		fn := strings.TrimSpace(strings.Join(nonEmpty(n.GivenName, n.AdditionalName, n.FamilyName), " "))
		if fn != "" {
			card.SetValue(vcard.FieldFormattedName, fn)
		}
	}
}

// applyContactToCard writes the present EAS contact fields onto card, leaving
// omitted (ghosted) fields untouched. A present-but-empty field clears its
// mapped vCard property.
func applyContactToCard(card vcard.Card, ad *wbxml.Element) {
	n := card.Name()
	if n == nil {
		n = &vcard.Name{}
	}
	nameTouched := false
	setName := func(tag wbxml.Tag, dst *string) {
		if e := ad.Child(tag); e != nil {
			*dst = e.Str()
			nameTouched = true
		}
	}
	setName(wbxml.TagContactsLastName, &n.FamilyName)
	setName(wbxml.TagContactsFirstName, &n.GivenName)
	setName(wbxml.TagContactsMiddleName, &n.AdditionalName)
	setName(wbxml.TagContactsTitle, &n.HonorificPrefix)
	setName(wbxml.TagContactsSuffix, &n.HonorificSuffix)
	if nameTouched {
		card.SetName(n)
	}

	setField(card, vcard.FieldFormattedName, ad, wbxml.TagContactsFileAs)
	setField(card, vcard.FieldTitle, ad, wbxml.TagContactsJobTitle)
	setField(card, vcard.FieldURL, ad, wbxml.TagContactsWebPage)
	setField(card, vcard.FieldNickname, ad, wbxml.TagContacts2NickName)
	setField(card, vcard.FieldIMPP, ad, wbxml.TagContacts2IMAddress)
	if e := ad.Child(wbxml.TagContactsAnniversary); e != nil {
		card.SetValue(vcard.FieldAnniversary, vcardBirthday(e.Str()))
	}

	setEmails(card, ad)
	setPhone(card, vcard.TypeWork, ad, wbxml.TagContactsBusinessPhoneNumber)
	setPhone(card, vcard.TypeHome, ad, wbxml.TagContactsHomePhoneNumber)
	setPhone(card, vcard.TypeCell, ad, wbxml.TagContactsMobilePhoneNumber)
	setAddress(card, vcard.TypeWork, ad, businessAddrTags)
	setAddress(card, vcard.TypeHome, ad, homeAddrTags)
	setOrganization(card, ad)

	if e := ad.Child(wbxml.TagContactsBirthday); e != nil {
		card.SetValue(vcard.FieldBirthday, vcardBirthday(e.Str()))
	}
	if b := ad.Child(wbxml.TagAirSyncBaseBody); b != nil {
		card.SetValue(vcard.FieldNote, sanitizeText(b.ChildText(wbxml.TagAirSyncBaseData)))
	}
}

// setField sets a single-valued vCard property from a present EAS field.
func setField(card vcard.Card, field string, ad *wbxml.Element, tag wbxml.Tag) {
	if e := ad.Child(tag); e != nil {
		card.SetValue(field, e.Str())
	}
}

// setEmails maps the three positional EAS email slots onto the vCard EMAIL list,
// preserving slots the client did not send.
// emailSlotParam tags a stored vCard EMAIL with its EAS slot (1..3) so an empty
// lower slot does not shift higher addresses down on read-back. A vCard from a
// foreign client carries no such tag and falls back to positional ordering.
const emailSlotParam = "X-EAS-SLOT"

// emailsBySlot returns the contact's emails keyed by EAS slot (1..3). Tagged
// EMAILs claim their slot; untagged ones fill the lowest free slots in order.
func emailsBySlot(card vcard.Card) map[int]string {
	out := map[int]string{}
	used := map[int]bool{}
	var untagged []*vcard.Field
	for _, f := range card[vcard.FieldEmail] {
		if n, err := strconv.Atoi(f.Params.Get(emailSlotParam)); err == nil && n >= 1 && n <= 3 && !used[n] {
			out[n] = f.Value
			used[n] = true
			continue
		}
		untagged = append(untagged, f)
	}
	slot := 1
	for _, f := range untagged {
		for slot <= 3 && used[slot] {
			slot++
		}
		if slot > 3 {
			break
		}
		out[slot], used[slot] = f.Value, true
		slot++
	}
	return out
}

func setEmails(card vcard.Card, ad *wbxml.Element) {
	tags := []wbxml.Tag{
		wbxml.TagContactsEmail1Address,
		wbxml.TagContactsEmail2Address,
		wbxml.TagContactsEmail3Address,
	}
	present := false
	for _, t := range tags {
		if ad.Child(t) != nil {
			present = true
			break
		}
	}
	if !present {
		return
	}
	// Overlay the sent slots onto the existing per-slot emails (ghosting the rest),
	// then rewrite the EMAIL list with each address tagged by its slot.
	bySlot := emailsBySlot(card)
	for i, t := range tags {
		if e := ad.Child(t); e != nil {
			if v := e.Str(); v != "" {
				bySlot[i+1] = v
			} else {
				delete(bySlot, i+1)
			}
		}
	}
	delete(card, vcard.FieldEmail)
	for slot := 1; slot <= 3; slot++ {
		if v := bySlot[slot]; v != "" {
			f := &vcard.Field{Value: v, Params: vcard.Params{}}
			f.Params.Set(emailSlotParam, strconv.Itoa(slot))
			card[vcard.FieldEmail] = append(card[vcard.FieldEmail], f)
		}
	}
}

// setPhone updates the first TEL of the given type in place (or appends/removes
// one), leaving phones of other types untouched.
func setPhone(card vcard.Card, typ string, ad *wbxml.Element, tag wbxml.Tag) {
	e := ad.Child(tag)
	if e == nil {
		return
	}
	val := e.Str()
	flds := card[vcard.FieldTelephone]
	for i, f := range flds {
		if !contains(lowerAll(f.Params[vcard.ParamType]), typ) {
			continue
		}
		if val == "" {
			card[vcard.FieldTelephone] = append(flds[:i:i], flds[i+1:]...)
		} else {
			flds[i].Value = val
		}
		return
	}
	if val != "" {
		card.Add(vcard.FieldTelephone, &vcard.Field{Value: val, Params: vcard.Params{vcard.ParamType: []string{typ}}})
	}
}

// setOrganization composes ORG from the CompanyName;Department pair, preserving
// whichever half the client did not send.
func setOrganization(card vcard.Card, ad *wbxml.Element) {
	company := ad.Child(wbxml.TagContactsCompanyName)
	dept := ad.Child(wbxml.TagContactsDepartment)
	if company == nil && dept == nil {
		return
	}
	parts := strings.Split(card.Value(vcard.FieldOrganization), ";")
	for len(parts) < 2 {
		parts = append(parts, "")
	}
	if company != nil {
		parts[0] = company.Str()
	}
	if dept != nil {
		parts[1] = dept.Str()
	}
	org := strings.TrimRight(strings.Join(parts[:2], ";"), ";")
	if org == "" {
		delete(card, vcard.FieldOrganization)
		return
	}
	card.SetValue(vcard.FieldOrganization, org)
}

// addrTags is the EAS Contacts element set for one postal address (Business,
// Home, or Other) — mapped to a vCard ADR ([MS-ASCNTC] 2.2.2.* ↔ RFC 6350 §6.3.1).
type addrTags struct {
	street, city, state, postal, country wbxml.Tag
}

var (
	businessAddrTags = addrTags{
		street:  wbxml.TagContactsBusinessAddressStreet,
		city:    wbxml.TagContactsBusinessAddressCity,
		state:   wbxml.TagContactsBusinessAddressState,
		postal:  wbxml.TagContactsBusinessAddressPostalCode,
		country: wbxml.TagContactsBusinessAddressCountry,
	}
	homeAddrTags = addrTags{
		street:  wbxml.TagContactsHomeAddressStreet,
		city:    wbxml.TagContactsHomeAddressCity,
		state:   wbxml.TagContactsHomeAddressState,
		postal:  wbxml.TagContactsHomeAddressPostalCode,
		country: wbxml.TagContactsHomeAddressCountry,
	}
)

// addressesByType returns the first work and home postal addresses from the card.
func addressesByType(card vcard.Card) (work, home *vcard.Address) {
	for _, a := range card.Addresses() {
		types := lowerAll(a.Params[vcard.ParamType])
		switch {
		case work == nil && contains(types, vcard.TypeWork):
			work = a
		case home == nil && contains(types, vcard.TypeHome):
			home = a
		}
	}
	return work, home
}

// renderAddress appends an address's components under its EAS tag set.
func renderAddress(ad *wbxml.Element, addr *vcard.Address, tags addrTags) {
	if addr == nil {
		return
	}
	appendIf(ad, tags.street, addr.StreetAddress)
	appendIf(ad, tags.city, addr.Locality)
	appendIf(ad, tags.state, addr.Region)
	appendIf(ad, tags.postal, addr.PostalCode)
	appendIf(ad, tags.country, addr.Country)
}

// setAddress overlays the present EAS address components onto the card's ADR of
// the given type (creating one if absent), preserving addresses of other types.
func setAddress(card vcard.Card, typ string, ad *wbxml.Element, tags addrTags) {
	if ad.Child(tags.street) == nil && ad.Child(tags.city) == nil && ad.Child(tags.state) == nil &&
		ad.Child(tags.postal) == nil && ad.Child(tags.country) == nil {
		return // nothing sent for this address → ghost it
	}
	addrs := card.Addresses()
	var target *vcard.Address
	for _, a := range addrs {
		if contains(lowerAll(a.Params[vcard.ParamType]), typ) {
			target = a
			break
		}
	}
	if target == nil {
		target = &vcard.Address{Field: &vcard.Field{Params: vcard.Params{}}}
		target.Params.Set(vcard.ParamType, typ)
		addrs = append(addrs, target)
	}
	setComp := func(tag wbxml.Tag, dst *string) {
		if e := ad.Child(tag); e != nil {
			*dst = e.Str()
		}
	}
	setComp(tags.street, &target.StreetAddress)
	setComp(tags.city, &target.Locality)
	setComp(tags.state, &target.Region)
	setComp(tags.postal, &target.PostalCode)
	setComp(tags.country, &target.Country)

	// Rebuild the ADR list so the modified/added address replaces only its own
	// type, leaving the others intact.
	delete(card, vcard.FieldAddress)
	for _, a := range addrs {
		card.AddAddress(a)
	}
}

// vcardBirthday converts an EAS DateTime back to a vCard date (or "" if unparsable).
func vcardBirthday(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if t, err := time.Parse(easDateLayout, s); err == nil {
		return t.UTC().Format("2006-01-02")
	}
	return ""
}

func nonEmpty(in ...string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// phonesByType picks the first work/home/cell phone from the vCard's TEL fields.
func phonesByType(card vcard.Card) (work, home, cell string) {
	for _, f := range card[vcard.FieldTelephone] {
		types := lowerAll(f.Params[vcard.ParamType])
		switch {
		case work == "" && contains(types, vcard.TypeWork):
			work = f.Value
		case home == "" && contains(types, vcard.TypeHome):
			home = f.Value
		case cell == "" && contains(types, vcard.TypeCell):
			cell = f.Value
		}
	}
	return work, home, cell
}

// easBirthday converts a vCard date to the EAS DateTime format, or "" if it
// can't be parsed.
func easBirthday(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	for _, layout := range []string{"2006-01-02", "20060102"} {
		if t, err := time.Parse(layout, s); err == nil {
			// Anchor at 11:59 UTC (the Exchange convention) rather than midnight so
			// a client applying a timezone offset can't shift the birthday to the
			// previous day ([MS-ASCNTC] 2.2.2.6).
			return t.UTC().Add(11*time.Hour + 59*time.Minute).Format(easDateLayout)
		}
	}
	return ""
}

// plainBody renders a plain-text AirSyncBase Body (used for contact/calendar
// notes).
func plainBody(text string) *wbxml.Element {
	text = sanitizeText(text)
	return wbxml.Node(wbxml.TagAirSyncBaseBody,
		wbxml.Text(wbxml.TagAirSyncBaseType, strconv.Itoa(bodyTypePlain)),
		wbxml.Text(wbxml.TagAirSyncBaseEstimatedDataSize, strconv.Itoa(len(text))),
		wbxml.Text(wbxml.TagAirSyncBaseData, text),
	)
}

func lowerAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToLower(s)
	}
	return out
}

func contains(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}
