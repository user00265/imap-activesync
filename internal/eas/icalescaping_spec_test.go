package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// TestCalendar_TextPropertiesUnescapedOnRead verifies the CalDAV→EAS read path
// unescapes RFC 5545 §3.3.11 TEXT sequences: a stored SUMMARY/LOCATION carrying
// escaped commas, semicolons, and backslashes must reach the device as the real
// characters, not with literal backslashes (which would also compound on every
// round-trip).
func TestCalendar_TextPropertiesUnescapedOnRead(t *testing.T) {
	h, coll := calendarHarness(t)

	// Stored (escaped) iCalendar, exactly as a conformant CalDAV server holds it.
	h.cal.seedRaw("esc1", "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//x//EN\r\n"+
		"BEGIN:VEVENT\r\nUID:esc1@x\r\nDTSTAMP:20260601T000000Z\r\n"+
		"DTSTART:20260801T120000Z\r\nDTEND:20260801T130000Z\r\n"+
		"SUMMARY:Lunch\\, drinks\\; and a backslash\\\\ here\r\n"+
		"END:VEVENT\r\nEND:VCALENDAR\r\n")

	key := h.prime(coll)
	rc := h.syncCollection(coll, key)
	ad := rc.Child(wbxml.TagAirSyncCommands).Child(wbxml.TagAirSyncAdd).Child(wbxml.TagAirSyncApplicationData)

	if got, want := ad.ChildText(wbxml.TagCalendarSubject), `Lunch, drinks; and a backslash\ here`; got != want {
		t.Errorf("Subject = %q, want %q (RFC 5545 §3.3.11 unescaped)", got, want)
	}
}
