package eas_test

import (
	"strings"
	"testing"

	"github.com/emersion/go-ical"

	"imap-activesync/internal/eas/wbxml"
)

// Coverage-closing tests for the last reachable branches: the DAV Change-failure
// path, calendar end-time/timezone defaulting, contact note bodies, ItemOperations
// body-preference, and the malformed-root status formatters.

// --- bucket 3: reachable behavior branches ---

// TestSync_CalendarCRLFInjectionNeutralized verifies that a CRLF-injection
// attempt in a calendar Subject is neutralized: the control characters are
// stripped (RFC 5545 §3.1/§3.3.11 — a bare CR/LF would otherwise break the line
// structure), so the injected "ATTENDEE:" can never become a real property on any
// stored event. The Change still succeeds with the sanitized subject (the
// collection isn't failed), and no attacker attendee is persisted.
func TestSync_CalendarCRLFInjectionNeutralized(t *testing.T) {
	h, coll := calendarHarness(t)
	key := h.prime(coll)

	add := wbxml.Node(wbxml.TagAirSyncAdd,
		wbxml.Text(wbxml.TagAirSyncClientId, "e1"),
		calAppData(
			wbxml.TagCalendarTimezone, utcTimezoneBlob(),
			wbxml.TagCalendarSubject, "Original",
			wbxml.TagCalendarStartTime, "20260801T140000Z",
			wbxml.TagCalendarEndTime, "20260801T150000Z",
		))
	rc := h.syncCollection(coll, key, add)
	sid := rc.Child(wbxml.TagAirSyncResponses).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)
	if sid == "" {
		t.Fatal("Add did not return a ServerId")
	}
	key2 := rc.ChildText(wbxml.TagAirSyncSyncKey)

	change := wbxml.Node(wbxml.TagAirSyncChange,
		wbxml.Text(wbxml.TagAirSyncServerId, sid),
		calAppData(wbxml.TagCalendarSubject, "Bad\r\nATTENDEE:mailto:attacker@evil.com"))
	rc2 := h.syncCollection(coll, key2, change)

	if got := rc2.ChildText(wbxml.TagAirSyncStatus); got != "1" {
		t.Errorf("collection Status = %q, want 1 (a sanitized Change must not fail the collection)", got)
	}

	// The injected "ATTENDEE:" must never have become a real property, and no
	// stored event may carry a raw CR/LF in its SUMMARY.
	for _, ev := range h.cal.allEvents() {
		for _, a := range ev.Props[ical.PropAttendee] {
			if strings.Contains(a.Value, "attacker@evil.com") {
				t.Errorf("CRLF injection succeeded: attacker became an ATTENDEE (%q)", a.Value)
			}
		}
		if s := ev.Props.Get(ical.PropSummary); s != nil && strings.ContainsAny(s.Value, "\r\n") {
			t.Errorf("stored SUMMARY retains a raw CR/LF: %q", s.Value)
		}
	}
}

// TestCalendar_EventEndDefaults covers eventEnd's fallbacks: an event with a
// DURATION (no DTEND), an all-day event with no end, and a bare event with
// neither — each must still render a spec-legal EndTime ([MS-ASCAL] 2.2.2.20).
func TestCalendar_EventEndDefaults(t *testing.T) {
	cases := []struct {
		name    string
		vevent  string
		wantEnd string // exact Compact DateTime, or "" to only require a legal value
	}{
		{"duration", "DTSTART:20260801T120000Z\r\nDURATION:PT2H", "20260801T140000Z"},
		{"bare no end", "DTSTART:20260801T120000Z", "20260801T120000Z"},
		{"all-day no end", "DTSTART;VALUE=DATE:20260801", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, coll := calendarHarness(t)
			h.cal.seedRaw("ee", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
				"BEGIN:VEVENT\r\nUID:ee@x\r\nDTSTAMP:20260601T000000Z\r\n"+tc.vevent+
				"\r\nSUMMARY:EndTest\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
			key := h.prime(coll)
			rc := h.syncCollection(coll, key)
			ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
			end := ad.ChildText(wbxml.TagCalendarEndTime)
			if !compactDateTimeRe.MatchString(end) {
				t.Fatalf("EndTime = %q, want a Compact DateTime", end)
			}
			if tc.wantEnd != "" && end != tc.wantEnd {
				t.Errorf("EndTime = %q, want %q", end, tc.wantEnd)
			}
		})
	}
}

// TestCalendar_DSTTimezoneRoundTrip seeds an event anchored in a DST zone
// (America/New_York). Rendering it builds an EAS TimeZone blob with both standard
// and daylight transition records (exercising putSystemTime) ([MS-ASDTYPE] 2.7.6).
func TestCalendar_DSTTimezoneRoundTrip(t *testing.T) {
	h, coll := calendarHarness(t)
	h.cal.seedRaw("ny", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:ny@x\r\nDTSTAMP:20260601T000000Z\r\n"+
		"DTSTART;TZID=America/New_York:20260801T120000\r\n"+
		"DTEND;TZID=America/New_York:20260801T130000\r\nSUMMARY:NYC mtg\r\n"+
		"END:VEVENT\r\nEND:VCALENDAR\r\n")
	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	if got := ad.ChildText(wbxml.TagCalendarSubject); got != "NYC mtg" {
		t.Errorf("Subject = %q, want NYC mtg", got)
	}
	if got := ad.ChildText(wbxml.TagCalendarTimezone); got == "" {
		t.Error("no TimeZone blob emitted for a DST-zoned event")
	}
}

// TestContacts_NoteRendersBody covers plainBody: a contact carrying a vCard NOTE
// renders an airsyncbase:Body with the note text.
func TestContacts_NoteRendersBody(t *testing.T) {
	h, coll := contactsHarness(t)
	h.card.seed("noted", "FN:Has Note\r\nNOTE:Call before noon")
	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)
	body := ad.Child(wbxml.TagAirSyncBaseBody)
	if body == nil {
		t.Fatal("contact with a NOTE rendered no airsyncbase:Body")
	}
	if got := body.ChildText(wbxml.TagAirSyncBaseData); got != "Call before noon" {
		t.Errorf("Body Data = %q, want %q", got, "Call before noon")
	}
}

// TestItemOperations_FullItemFetchHonorsBodyPreference covers itemOpBodyPref: a
// full-item Fetch carrying an Options/BodyPreference returns a Body of the
// requested type.
func TestItemOperations_FullItemFetchHonorsBodyPreference(t *testing.T) {
	h, inbox := emailHarness(t)
	seedEmail(h, "INBOX", "a@example.com", "b@example.com", "Pref", "the body text")
	key := h.prime(inbox)
	rc := h.syncWith(inbox, key, plainBodyPreference())
	sid := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).ChildText(wbxml.TagAirSyncServerId)

	req := wbxml.Node(wbxml.TagItemOperationsItemOperations,
		wbxml.Node(wbxml.TagItemOperationsFetch,
			wbxml.Text(wbxml.TagItemOperationsStore, "Mailbox"),
			wbxml.Text(wbxml.TagAirSyncCollectionId, inbox),
			wbxml.Text(wbxml.TagAirSyncServerId, sid),
			wbxml.Node(wbxml.TagItemOperationsOptions,
				wbxml.Node(wbxml.TagAirSyncBaseBodyPreference,
					wbxml.Text(wbxml.TagAirSyncBaseType, "1")))))
	resp := h.post("ItemOperations", req)
	fetch := resp.Child(wbxml.TagItemOperationsResponse).Child(wbxml.TagItemOperationsFetch)
	if fetch == nil || fetch.ChildText(wbxml.TagItemOperationsStatus) != "1" {
		t.Fatal("full-item Fetch with BodyPreference did not succeed")
	}
	body := fetch.Child(wbxml.TagItemOperationsProperties).Child(wbxml.TagAirSyncBaseBody)
	if body == nil {
		t.Fatal("no Body in Properties")
	}
	if got := body.ChildText(wbxml.TagAirSyncBaseType); got != "1" {
		t.Errorf("Body Type = %q, want 1 (plain, as requested)", got)
	}
}

// --- bucket 2: malformed-root status formatters ---

// TestItemOperations_WrongRootRejected covers ioGlobalStatus: a body not rooted at
// <ItemOperations> is a protocol error (Status 2).
func TestItemOperations_WrongRootRejected(t *testing.T) {
	h, _ := emailHarness(t)
	resp := h.post("ItemOperations", wbxml.Node(wbxml.TagAirSyncSync))
	if got := resp.ChildText(wbxml.TagItemOperationsStatus); got != "2" {
		t.Errorf("wrong-root ItemOperations Status = %q, want 2", got)
	}
}

// TestProvision_MalformedRequestsRejected covers provisionStatus: a wrong root and
// a Provision with no Policy both yield a protocol error (Status 2).
func TestProvision_MalformedRequestsRejected(t *testing.T) {
	h := newHarness(t, harnessOpts{})

	wrongRoot := h.post("Provision", wbxml.Node(wbxml.TagAirSyncSync))
	if got := wrongRoot.ChildText(wbxml.TagProvisionStatus); got != "2" {
		t.Errorf("wrong-root Provision Status = %q, want 2", got)
	}

	noPolicy := h.post("Provision", wbxml.Node(wbxml.TagProvisionProvision))
	if got := noPolicy.ChildText(wbxml.TagProvisionStatus); got != "2" {
		t.Errorf("no-Policy Provision Status = %q, want 2", got)
	}
}
