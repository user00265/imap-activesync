package eas

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"time"

	"github.com/emersion/go-ical"

	"imap-activesync/internal/eas/wbxml"
)

// Write-side timezone round-trip: a device sends event times in UTC plus an MS
// TimeZone blob. To keep recurrences from drifting across DST we store the event
// in its local zone. We match the blob to a real IANA zone (so go-ical resolves
// it natively on read and other CalDAV clients understand it), write DTSTART/DTEND
// as local time with that TZID, and embed a generated VTIMEZONE. Zones we can't
// match fall back to UTC storage (absolute-correct, but the named zone is lost).

// ianaCandidates is a representative set of IANA zones covering most populated
// regions; the device blob is matched against each by signature.
var ianaCandidates = []string{
	"America/New_York", "America/Chicago", "America/Denver", "America/Phoenix",
	"America/Los_Angeles", "America/Anchorage", "America/Halifax", "America/St_Johns",
	"America/Sao_Paulo", "America/Mexico_City", "America/Bogota", "America/Santiago",
	"Europe/London", "Europe/Berlin", "Europe/Paris", "Europe/Madrid", "Europe/Rome",
	"Europe/Athens", "Europe/Helsinki", "Europe/Moscow", "Europe/Istanbul", "Atlantic/Reykjavik",
	"Asia/Jerusalem", "Asia/Dubai", "Asia/Tehran", "Asia/Karachi", "Asia/Kolkata",
	"Asia/Kathmandu", "Asia/Dhaka", "Asia/Bangkok", "Asia/Shanghai", "Asia/Hong_Kong",
	"Asia/Singapore", "Asia/Tokyo", "Asia/Seoul",
	"Australia/Perth", "Australia/Adelaide", "Australia/Sydney", "Australia/Brisbane",
	"Pacific/Auckland", "Pacific/Honolulu",
	"Africa/Johannesburg", "Africa/Cairo", "Africa/Nairobi", "Africa/Lagos",
}

// tzSignature is the time-zone identity used to match a device blob against a Go
// location: the standard/daylight bias and the two transition rules (hour ignored,
// since devices vary).
type tzSignature struct {
	bias, dstBias            int32
	stdMonth, stdDow, stdNth uint16
	dstMonth, dstDow, dstNth uint16
}

func (a tzSignature) equal(b tzSignature) bool {
	return a.bias == b.bias && a.dstBias == b.dstBias &&
		a.stdMonth == b.stdMonth && a.stdDow == b.stdDow && a.stdNth == b.stdNth &&
		a.dstMonth == b.dstMonth && a.dstDow == b.dstDow && a.dstNth == b.dstNth
}

func blobSignature(blob string) (tzSignature, bool) {
	buf, err := base64.StdEncoding.DecodeString(blob)
	if err != nil || len(buf) < 172 {
		return tzSignature{}, false
	}
	std := readSystemTime(buf[68:])
	dst := readSystemTime(buf[152:])
	return tzSignature{
		bias:     readInt32(buf[0:]),
		dstBias:  readInt32(buf[168:]),
		stdMonth: std.month, stdDow: std.dayOfWeek, stdNth: std.day,
		dstMonth: dst.month, dstDow: dst.dayOfWeek, dstNth: dst.day,
	}, true
}

// readInt32 reads a signed little-endian bias (the MS wire form is a two's-
// complement uint32).
func readInt32(b []byte) int32 {
	return int32(binary.LittleEndian.Uint32(b)) // #nosec G115 -- signed bias bit pattern
}

func zoneSignature(loc *time.Location, year int) tzSignature {
	std, dst, hasDST, stdDate, dstDate := analyzeZone(loc, year)
	sig := tzSignature{bias: biasInt(-std)}
	if hasDST {
		sig.dstBias = biasInt(-(dst - std))
		sig.stdMonth, sig.stdDow, sig.stdNth = stdDate.month, stdDate.dayOfWeek, stdDate.day
		sig.dstMonth, sig.dstDow, sig.dstNth = dstDate.month, dstDate.dayOfWeek, dstDate.day
	}
	return sig
}

// biasInt is the signed-minute form of an offset in seconds (cf. biasMinutes,
// which yields the uint32 wire form).
func biasInt(seconds int) int32 {
	return int32(seconds / 60) // #nosec G115 -- tz offsets are bounded to ±14h
}

func readSystemTime(b []byte) systemTime {
	return systemTime{
		year:      binary.LittleEndian.Uint16(b[0:]),
		month:     binary.LittleEndian.Uint16(b[2:]),
		dayOfWeek: binary.LittleEndian.Uint16(b[4:]),
		day:       binary.LittleEndian.Uint16(b[6:]),
		hour:      binary.LittleEndian.Uint16(b[8:]),
		minute:    binary.LittleEndian.Uint16(b[10:]),
	}
}

// matchIANA finds an IANA zone whose rules (in ref's year) match the device blob.
func matchIANA(blob string, ref time.Time) (*time.Location, bool) {
	want, ok := blobSignature(blob)
	if !ok {
		return nil, false
	}
	for _, name := range ianaCandidates {
		loc, err := time.LoadLocation(name)
		if err != nil {
			continue
		}
		if zoneSignature(loc, ref.Year()).equal(want) {
			return loc, true
		}
	}
	return nil, false
}

// resolveWriteZone decides the location an event's times should be stored in. It
// returns nil (store UTC) for all-day events, a missing/UTC/unmatched blob, or a
// ghosted Change with no StartTime; otherwise it matches the blob to an IANA zone
// and ensures the calendar carries that zone's VTIMEZONE.
func resolveWriteZone(cal *ical.Calendar, ad *wbxml.Element) *time.Location {
	if ad.ChildText(wbxml.TagCalendarAllDayEvent) == "1" {
		return nil
	}
	blob := ad.ChildText(wbxml.TagCalendarTimezone)
	if blob == "" {
		return nil
	}
	start, ok := parseCompact(ad.ChildText(wbxml.TagCalendarStartTime))
	if !ok {
		return nil
	}
	loc, ok := matchIANA(blob, start)
	if !ok {
		return nil
	}
	writeVTimezone(cal, loc, start.Year())
	return loc
}

// setZonedTime writes a date-time property as local wall time tagged with TZID.
func setZonedTime(event *ical.Event, prop string, utc time.Time, loc *time.Location) {
	local := utc.In(loc)
	p := ical.NewProp(prop)
	p.SetValueType(ical.ValueDateTime)
	p.Value = local.Format("20060102T150405")
	p.Params.Set(ical.ParamTimezoneID, loc.String())
	event.Props.Set(p)
}

// writeVTimezone appends a VTIMEZONE for loc (idempotent per TZID).
func writeVTimezone(cal *ical.Calendar, loc *time.Location, year int) {
	tzid := loc.String()
	for _, c := range cal.Children {
		if c.Name == ical.CompTimezone && compText(c, ical.PropTimezoneID) == tzid {
			return
		}
	}
	std, dst, hasDST, stdDate, dstDate := analyzeZone(loc, year)
	vt := ical.NewComponent(ical.CompTimezone)
	vt.Props.SetText(ical.PropTimezoneID, tzid)
	if !hasDST {
		vt.Children = append(vt.Children, tzSubComponent(ical.CompTimezoneStandard, std, std, systemTime{month: 1, day: 1}, year))
	} else {
		// STANDARD transitions from the daylight offset back to standard; DAYLIGHT
		// the reverse.
		vt.Children = append(vt.Children, tzSubComponent(ical.CompTimezoneStandard, dst, std, stdDate, year))
		vt.Children = append(vt.Children, tzSubComponent(ical.CompTimezoneDaylight, std, dst, dstDate, year))
	}
	cal.Children = append(cal.Children, vt)
}

func tzSubComponent(name string, fromSec, toSec int, when systemTime, year int) *ical.Component {
	c := ical.NewComponent(name)
	at := when.date(year)
	if at.IsZero() {
		at = time.Date(year, 1, 1, 0, 0, 0, 0, time.UTC)
	}
	c.Props.SetText(ical.PropDateTimeStart, at.Format("20060102T150405"))
	c.Props.SetText(ical.PropTimezoneOffsetFrom, offsetString(fromSec))
	c.Props.SetText(ical.PropTimezoneOffsetTo, offsetString(toSec))
	if when.month != 0 && when.day != 0 {
		c.Props.SetText(ical.PropRecurrenceRule, fmt.Sprintf("FREQ=YEARLY;BYMONTH=%d;BYDAY=%s", when.month, byDay(when)))
	}
	return c
}

// date resolves a rule-based SYSTEMTIME (Year 0, Day = occurrence 1–5) to a
// concrete date in the given year.
func (st systemTime) date(year int) time.Time {
	if st.month == 0 {
		return time.Time{}
	}
	first := time.Date(year, time.Month(st.month), 1, int(st.hour), int(st.minute), 0, 0, time.UTC)
	offset := (int(st.dayOfWeek) - int(first.Weekday()) + 7) % 7
	day := 1 + offset + (int(st.day)-1)*7
	dim := daysInMonth(year, time.Month(st.month))
	if st.day == 5 || day > dim {
		day = 1 + offset + ((dim-1-offset)/7)*7
	}
	return time.Date(year, time.Month(st.month), day, int(st.hour), int(st.minute), 0, 0, time.UTC)
}

func byDay(st systemTime) string {
	days := []string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"}
	wd := days[int(st.dayOfWeek)%7]
	if st.day == 5 {
		return "-1" + wd
	}
	return fmt.Sprintf("%d%s", st.day, wd)
}

func offsetString(seconds int) string {
	sign := "+"
	if seconds < 0 {
		sign, seconds = "-", -seconds
	}
	return fmt.Sprintf("%s%02d%02d", sign, seconds/3600, (seconds%3600)/60)
}
