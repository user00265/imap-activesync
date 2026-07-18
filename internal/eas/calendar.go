package eas

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/emersion/go-ical"
	"github.com/teambition/rrule-go"

	"imap-activesync/internal/eas/wbxml"
)

// easCompactLayout is [MS-ASDTYPE] Compact DateTime (yyyyMMddTHHmmssZ), used by
// the Calendar class for StartTime/EndTime/DtStamp/Until.
const easCompactLayout = "20060102T150405Z"

// utcTimezoneBlob is a base64 [MS-ASCAL] Timezone for UTC: a 172-byte
// TIME_ZONE_INFORMATION of all zeros (bias 0, no DST). We normalize every event
// to UTC, so a UTC blob is always correct.
var utcTimezoneBlob = base64.StdEncoding.EncodeToString(make([]byte, 172))

// EAS weekday bitmask ([MS-ASCAL] 2.2.2.15): Sunday=1 … Saturday=64.

// renderCalendarData maps an iCalendar VEVENT to EAS Calendar ApplicationData
// ([MS-ASCAL]). Times are normalized to UTC.
func renderCalendarData(data []byte) *wbxml.Element {
	ad := wbxml.Node(wbxml.TagAirSyncApplicationData)
	cal, err := ical.NewDecoder(bytes.NewReader(data)).Decode()
	if err != nil {
		return ad
	}
	event := masterEvent(cal)
	if event == nil {
		return ad
	}

	ad.Append(wbxml.Text(wbxml.TagCalendarTimezone, eventTimezone(event)))
	appendEventBody(ad, event)
	appendIf(ad, wbxml.TagCalendarUID, icalText(event, ical.PropUID))
	if rec := recurrenceElement(event); rec != nil {
		ad.Append(rec)
	}
	appendExceptions(ad, cal, event)
	return ad
}

// appendEventBody renders the per-instance event fields (shared by the master
// event and each modified recurrence exception): times, subject, status,
// location, reminder, organizer, attendees, categories, body. It omits the
// master-only Timezone/UID/Recurrence/Exceptions.
func appendEventBody(parent *wbxml.Element, event *ical.Event) {
	allDay := isAllDay(event)
	start, _ := event.DateTimeStart(time.UTC)
	start = start.UTC()
	end := eventEnd(event, start, allDay).UTC()

	parent.Append(wbxml.Text(wbxml.TagCalendarAllDayEvent, boolStr(allDay)))
	parent.Append(wbxml.Text(wbxml.TagCalendarBusyStatus, strconv.Itoa(busyStatus(event))))
	parent.Append(wbxml.Text(wbxml.TagCalendarDtStamp, dtStamp(event, start).Format(easCompactLayout)))
	if !start.IsZero() {
		parent.Append(wbxml.Text(wbxml.TagCalendarStartTime, start.Format(easCompactLayout)))
	}
	if !end.IsZero() {
		parent.Append(wbxml.Text(wbxml.TagCalendarEndTime, end.Format(easCompactLayout)))
	}
	appendIf(parent, wbxml.TagCalendarSubject, icalText(event, ical.PropSummary))
	parent.Append(wbxml.Text(wbxml.TagCalendarSensitivity, strconv.Itoa(sensitivity(event))))
	parent.Append(wbxml.Text(wbxml.TagCalendarMeetingStatus, strconv.Itoa(meetingStatus(event))))

	if loc := icalText(event, ical.PropLocation); loc != "" {
		parent.Append(wbxml.Node(wbxml.TagAirSyncBaseLocation, wbxml.Text(wbxml.TagAirSyncBaseDisplayName, sanitizeText(loc))))
	}
	if mins, ok := reminderMinutes(event); ok {
		parent.Append(wbxml.Text(wbxml.TagCalendarReminder, strconv.Itoa(mins)))
	}
	if org := event.Props.Get(ical.PropOrganizer); org != nil {
		appendIf(parent, wbxml.TagCalendarOrganizerEmail, mailAddr(org.Value))
		appendIf(parent, wbxml.TagCalendarOrganizerName, org.Params.Get(ical.ParamCommonName))
	}
	if att := attendeesElement(event); att != nil {
		parent.Append(att)
	}
	if cats := categories(event); len(cats) > 0 {
		c := wbxml.Node(wbxml.TagCalendarCategories)
		for _, cat := range cats {
			c.Append(wbxml.Text(wbxml.TagCalendarCategory, cat))
		}
		parent.Append(c)
	}
	if desc := icalText(event, ical.PropDescription); desc != "" {
		parent.Append(plainBody(desc))
	}
}

// appendExceptions renders the recurrence exceptions of a recurring master:
// override VEVENTs (same UID + RECURRENCE-ID) become modified Exceptions; EXDATEs
// become deleted Exceptions ([MS-ASCAL] 2.2.2.22).
func appendExceptions(ad *wbxml.Element, cal *ical.Calendar, master *ical.Event) {
	uid := icalText(master, ical.PropUID)
	cont := wbxml.Node(wbxml.TagCalendarExceptions)

	events := cal.Events()
	for i := range events {
		ov := &events[i]
		if ov.Props.Get(ical.PropRecurrenceID) == nil {
			continue // the master itself
		}
		if uid != "" && icalText(ov, ical.PropUID) != uid {
			continue
		}
		rid, ok := propTime(ov.Component, ical.PropRecurrenceID)
		if !ok {
			continue
		}
		ex := wbxml.Node(wbxml.TagCalendarException,
			wbxml.Text(wbxml.TagCalendarDeleted, "0"),
			wbxml.Text(wbxml.TagCalendarExceptionStartTime, rid.Format(easCompactLayout)),
		)
		appendEventBody(ex, ov)
		cont.Append(ex)
	}

	for _, t := range exceptionDates(master) {
		cont.Append(wbxml.Node(wbxml.TagCalendarException,
			wbxml.Text(wbxml.TagCalendarDeleted, "1"),
			wbxml.Text(wbxml.TagCalendarExceptionStartTime, t.Format(easCompactLayout)),
		))
	}

	if len(cont.Children) > 0 {
		ad.Append(cont)
	}
}

// exceptionDates parses the master's EXDATE values (deleted occurrences).
func exceptionDates(master *ical.Event) []time.Time {
	var out []time.Time
	for _, p := range master.Props[ical.PropExceptionDates] {
		for _, v := range strings.Split(p.Value, ",") {
			if t, ok := parseCompact(v); ok {
				out = append(out, t)
			}
		}
	}
	return out
}

// encodeCalendar serializes an EAS Calendar ApplicationData into a new VCALENDAR
// (Sync Add).
func encodeCalendar(ad *wbxml.Element) ([]byte, error) {
	cal := newCalendar()
	event := ical.NewEvent()
	applyCalendarToEvent(event, ad, resolveWriteZone(cal, ad), nil)
	ensureEventDefaults(event)
	cal.Children = append(cal.Children, event.Component)
	applyExceptions(cal, event, ad)
	return encodeICal(cal)
}

// mergeCalendar overlays an EAS Calendar ApplicationData onto an existing
// VCALENDAR (Sync Change). Fields in `supported` that are absent from `ad` are
// ghosted; absent fields NOT in `supported` (when non-empty) are cleared
// ([MS-ASCMD] 2.2.3.182). When supported is empty all absent fields are ghosted.
func mergeCalendar(existing []byte, ad *wbxml.Element, supported []string) ([]byte, error) {
	cal, err := ical.NewDecoder(bytes.NewReader(existing)).Decode()
	if err != nil {
		return nil, err
	}
	event := masterEvent(cal)
	if event == nil {
		ev := ical.NewEvent()
		cal.Children = append(cal.Children, ev.Component)
		event = ev
	}
	applyCalendarToEvent(event, ad, resolveWriteZone(cal, ad), makeSupportedSet(supported))
	ensureEventDefaults(event)
	applyExceptions(cal, event, ad)
	return encodeICal(cal)
}

// applyExceptions rebuilds a recurring master's exceptions from the EAS
// Exceptions element: deleted Exceptions become EXDATEs, modified Exceptions
// become override VEVENTs (same UID + RECURRENCE-ID). Absent Exceptions are
// ghosted — existing overrides/EXDATEs are left intact.
func applyExceptions(cal *ical.Calendar, master *ical.Event, ad *wbxml.Element) {
	exs := ad.Child(wbxml.TagCalendarExceptions)
	if exs == nil {
		return
	}
	uid := icalText(master, ical.PropUID)
	allDay := isAllDay(master)

	// The Exceptions element, when present, is the authoritative full set: drop
	// existing overrides for this UID and all EXDATEs, then rebuild.
	kept := cal.Children[:0:0]
	for _, c := range cal.Children {
		if c.Name == ical.CompEvent && c.Props.Get(ical.PropRecurrenceID) != nil && (uid == "" || compText(c, ical.PropUID) == uid) {
			continue
		}
		kept = append(kept, c)
	}
	cal.Children = kept
	master.Props.Del(ical.PropExceptionDates)

	for _, ex := range exs.ChildrenWith(wbxml.TagCalendarException) {
		est, ok := parseCompact(ex.ChildText(wbxml.TagCalendarExceptionStartTime))
		if !ok {
			continue
		}
		if ex.ChildText(wbxml.TagCalendarDeleted) == "1" {
			p := ical.NewProp(ical.PropExceptionDates)
			setPropDate(p, est, allDay)
			master.Props.Add(p)
			continue
		}
		ov := ical.NewEvent()
		ov.Props.SetText(ical.PropUID, uid)
		setRecurrenceID(ov, est, allDay)
		applyCalendarToEvent(ov, ex, nil, nil)
		ensureEventDefaults(ov)
		cal.Children = append(cal.Children, ov.Component)
	}
}

func setPropDate(p *ical.Prop, t time.Time, allDay bool) {
	if allDay {
		p.SetDate(t)
	} else {
		p.SetDateTime(t.UTC())
	}
}

func setRecurrenceID(ov *ical.Event, t time.Time, allDay bool) {
	if allDay {
		ov.Props.SetDate(ical.PropRecurrenceID, t)
	} else {
		ov.Props.SetDateTime(ical.PropRecurrenceID, t.UTC())
	}
}

func newCalendar() *ical.Calendar {
	cal := ical.NewCalendar()
	cal.Props.SetText(ical.PropProductID, "-//imap-activesync//EAS//EN")
	cal.Props.SetText(ical.PropVersion, "2.0")
	return cal
}

func encodeICal(cal *ical.Calendar) ([]byte, error) {
	var buf bytes.Buffer
	if err := ical.NewEncoder(&buf).Encode(cal); err != nil {
		return nil, err
	}
	// go-ical emits each property on one physical line with no folding; fold to
	// RFC 5545 §3.1 (≤75 octets per content line) so strict CalDAV servers and
	// parsers accept long SUMMARY/DESCRIPTION/ATTENDEE lines.
	return foldICal(buf.Bytes()), nil
}

// foldICal folds content lines to ≤75 octets per RFC 5545 §3.1, inserting CRLF
// followed by a single space and never splitting a multi-byte UTF-8 sequence.
func foldICal(data []byte) []byte {
	const maxOctets = 75
	var out bytes.Buffer
	out.Grow(len(data) + len(data)/maxOctets)
	for _, line := range bytes.Split(data, []byte("\r\n")) {
		if len(line) <= maxOctets {
			out.Write(line)
			out.WriteString("\r\n")
			continue
		}
		col := 0
		for i := 0; i < len(line); {
			// Advance by one rune so we never split mid-character.
			_, size := utf8.DecodeRune(line[i:])
			if size == 0 {
				size = 1
			}
			if col+size > maxOctets {
				out.WriteString("\r\n ") // continuation: CRLF + leading space
				col = 1                  // the leading space counts toward the next line
			}
			out.Write(line[i : i+size])
			col += size
			i += size
		}
		out.WriteString("\r\n")
	}
	// Split on "\r\n" leaves a trailing empty segment (data ends with CRLF); the
	// loop already re-added a CRLF for it, so trim the doubled final CRLF.
	b := out.Bytes()
	if bytes.HasSuffix(b, []byte("\r\n\r\n")) {
		b = b[:len(b)-2]
	}
	return b
}

// ensureEventDefaults guarantees the VEVENT properties go-ical requires on
// encode (exactly one UID and DTSTAMP).
func ensureEventDefaults(event *ical.Event) {
	if event.Props.Get(ical.PropUID) == nil {
		event.Props.SetText(ical.PropUID, newUID())
	}
	if event.Props.Get(ical.PropDateTimeStamp) == nil {
		event.Props.SetDateTime(ical.PropDateTimeStamp, time.Now().UTC())
	}
}

// applyCalendarToEvent writes the present EAS calendar fields onto event,
// leaving omitted (ghosted) fields untouched. When supported is non-nil, absent
// fields NOT in supported are cleared ([MS-ASCMD] 2.2.3.182). Time fields
// (StartTime, EndTime) are always ghosted since clearing them produces an
// invalid VEVENT.
func applyCalendarToEvent(event *ical.Event, ad *wbxml.Element, loc *time.Location, supported map[string]bool) {
	if uid := firstNonEmpty(ad.ChildText(wbxml.TagCalendarUID), ad.ChildText(wbxml.TagCalendarClientUid)); uid != "" {
		event.Props.SetText(ical.PropUID, uid)
	}

	allDay := ad.ChildText(wbxml.TagCalendarAllDayEvent) == "1"
	setEventTime(event, ical.PropDateTimeStart, ad, wbxml.TagCalendarStartTime, allDay, loc)
	setEventTime(event, ical.PropDateTimeEnd, ad, wbxml.TagCalendarEndTime, allDay, loc)

	setICalText(event, ical.PropSummary, ad, wbxml.TagCalendarSubject, supported)

	if loc := ad.Child(wbxml.TagAirSyncBaseLocation); loc != nil {
		setOrDel(event, ical.PropLocation, sanitizeText(loc.ChildText(wbxml.TagAirSyncBaseDisplayName)))
	} else if shouldClear(wbxml.TagAirSyncBaseLocation, supported) {
		event.Props.Del(ical.PropLocation)
	}
	if e := ad.Child(wbxml.TagCalendarBusyStatus); e != nil {
		if e.Str() == "0" {
			event.Props.SetText(ical.PropTransparency, "TRANSPARENT")
		} else {
			event.Props.SetText(ical.PropTransparency, "OPAQUE")
		}
	} else if shouldClear(wbxml.TagCalendarBusyStatus, supported) {
		event.Props.Del(ical.PropTransparency)
	}
	if e := ad.Child(wbxml.TagCalendarSensitivity); e != nil {
		event.Props.SetText(ical.PropClass, classFromSensitivity(e.Str()))
	} else if shouldClear(wbxml.TagCalendarSensitivity, supported) {
		event.Props.Del(ical.PropClass)
	}
	if b := ad.Child(wbxml.TagAirSyncBaseBody); b != nil {
		setOrDel(event, ical.PropDescription, sanitizeText(b.ChildText(wbxml.TagAirSyncBaseData)))
	} else if shouldClear(wbxml.TagAirSyncBaseBody, supported) {
		event.Props.Del(ical.PropDescription)
	}
	if c := ad.Child(wbxml.TagCalendarCategories); c != nil {
		var cats []string
		for _, cat := range c.ChildrenWith(wbxml.TagCalendarCategory) {
			if cat.Str() != "" {
				cats = append(cats, cat.Str())
			}
		}
		setOrDel(event, ical.PropCategories, strings.Join(cats, ","))
	} else if shouldClear(wbxml.TagCalendarCategories, supported) {
		event.Props.Del(ical.PropCategories)
	}
	if e := ad.Child(wbxml.TagCalendarReminder); e != nil {
		setReminder(event, e.Str())
	} else if shouldClear(wbxml.TagCalendarReminder, supported) {
		removeReminder(event)
	}
	if e := ad.Child(wbxml.TagCalendarOrganizerEmail); e != nil {
		setOrganizer(event, e.Str(), ad.ChildText(wbxml.TagCalendarOrganizerName))
	}
	if atts := ad.Child(wbxml.TagCalendarAttendees); atts != nil {
		setAttendees(event, atts)
	}
	if rec := ad.Child(wbxml.TagCalendarRecurrence); rec != nil {
		setRecurrence(event, rec)
	}
}

// --- read helpers ---------------------------------------------------------

// masterEvent returns the recurrence master (the VEVENT without a
// RECURRENCE-ID), falling back to the first event.
func masterEvent(cal *ical.Calendar) *ical.Event {
	events := cal.Events()
	for i := range events {
		if events[i].Props.Get(ical.PropRecurrenceID) == nil {
			return &events[i]
		}
	}
	if len(events) > 0 {
		return &events[0]
	}
	return nil
}

func isAllDay(event *ical.Event) bool {
	p := event.Props.Get(ical.PropDateTimeStart)
	return p != nil && p.ValueType() == ical.ValueDate
}

// eventTimezone derives the EAS TimeZone for the master event. All-day events
// keep the UTC blob so their midnight stays on the right date; timed events use
// the zone named by DTSTART's TZID (falling back to UTC for floating, UTC, or
// non-IANA zones).
func eventTimezone(event *ical.Event) string {
	if isAllDay(event) {
		return utcTimezoneBlob
	}
	loc := eventLocation(event)
	start, _ := event.DateTimeStart(time.UTC)
	return easTimezone(loc, start)
}

func eventLocation(event *ical.Event) *time.Location {
	p := event.Props.Get(ical.PropDateTimeStart)
	if p == nil {
		return time.UTC
	}
	tzid := p.Params.Get(ical.ParamTimezoneID)
	if tzid == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(tzid)
	if err != nil {
		return time.UTC
	}
	return loc
}

// eventEnd resolves the event end from DTEND or DURATION, defaulting to the
// start (or start+1 day for an all-day event).
func eventEnd(event *ical.Event, start time.Time, allDay bool) time.Time {
	if end, err := event.DateTimeEnd(time.UTC); err == nil && !end.IsZero() {
		return end
	}
	if p := event.Props.Get(ical.PropDuration); p != nil {
		if d, err := p.Duration(); err == nil {
			return start.Add(d)
		}
	}
	if allDay {
		return start.AddDate(0, 0, 1)
	}
	return start
}

func dtStamp(event *ical.Event, fallback time.Time) time.Time {
	if p := event.Props.Get(ical.PropDateTimeStamp); p != nil {
		if t, err := p.DateTime(time.UTC); err == nil {
			return t
		}
	}
	return fallback
}

// busyStatus maps TRANSP/STATUS to [MS-ASCAL] BusyStatus
// (0 Free, 1 Tentative, 2 Busy).
func busyStatus(event *ical.Event) int {
	if st, _ := event.Status(); st == ical.EventTentative {
		return 1
	}
	if strings.EqualFold(icalText(event, ical.PropTransparency), "TRANSPARENT") {
		return 0
	}
	return 2
}

// sensitivity maps CLASS to [MS-ASCAL] Sensitivity
// (0 Normal, 2 Private, 3 Confidential).
func sensitivity(event *ical.Event) int {
	return easSensitivity(icalText(event, ical.PropClass))
}

// easSensitivity maps an iCalendar CLASS to the EAS Sensitivity enum, shared by
// Calendar and Tasks.
func easSensitivity(class string) int {
	switch strings.ToUpper(class) {
	case "PRIVATE":
		return 2
	case "CONFIDENTIAL":
		return 3
	default:
		return 0
	}
}

func classFromSensitivity(s string) string {
	switch s {
	case "2":
		return "PRIVATE"
	case "3":
		return "CONFIDENTIAL"
	default:
		return "PUBLIC"
	}
}

// meetingStatus is 1 when the event has attendees, else 0 ([MS-ASCAL] 2.2.2.28).
func meetingStatus(event *ical.Event) int {
	if len(event.Props[ical.PropAttendee]) > 0 {
		return 1
	}
	return 0
}

func reminderMinutes(event *ical.Event) (int, bool) {
	for _, child := range event.Children {
		if child.Name != ical.CompAlarm {
			continue
		}
		trig := child.Props.Get(ical.PropTrigger)
		if trig == nil {
			continue
		}
		d, err := trig.Duration()
		if err != nil {
			continue
		}
		mins := int(-d / time.Minute)
		if mins < 0 {
			mins = 0
		}
		return mins, true
	}
	return 0, false
}

func attendeesElement(event *ical.Event) *wbxml.Element {
	props := event.Props[ical.PropAttendee]
	if len(props) == 0 {
		return nil
	}
	cont := wbxml.Node(wbxml.TagCalendarAttendees)
	for i := range props {
		a := &props[i]
		email := mailAddr(a.Value)
		if email == "" {
			continue
		}
		name := a.Params.Get(ical.ParamCommonName)
		if name == "" {
			name = email
		}
		cont.Append(wbxml.Node(wbxml.TagCalendarAttendee,
			wbxml.Text(wbxml.TagCalendarEmail, email),
			wbxml.Text(wbxml.TagCalendarName, name),
			wbxml.Text(wbxml.TagCalendarAttendeeStatus, strconv.Itoa(attendeeStatus(a))),
			wbxml.Text(wbxml.TagCalendarAttendeeType, strconv.Itoa(attendeeType(a))),
		))
	}
	if len(cont.Children) == 0 {
		return nil
	}
	return cont
}

func attendeeType(a *ical.Prop) int {
	switch strings.ToUpper(a.Params.Get(ical.ParamRole)) {
	case "OPT-PARTICIPANT":
		return 2
	case "NON-PARTICIPANT":
		return 3
	default:
		return 1
	}
}

func attendeeStatus(a *ical.Prop) int {
	switch strings.ToUpper(a.Params.Get(ical.ParamParticipationStatus)) {
	case "TENTATIVE":
		return 2
	case "ACCEPTED":
		return 3
	case "DECLINED":
		return 4
	case "NEEDS-ACTION":
		return 5
	default:
		return 0
	}
}

func categories(event *ical.Event) []string {
	return collectCategories(event.Props)
}

// collectCategories splits the (possibly multiple, comma-separated) CATEGORIES
// properties into a flat list, shared by Calendar and Tasks.
func collectCategories(props ical.Props) []string {
	var out []string
	for _, p := range props[ical.PropCategories] {
		// TextList splits on UNESCAPED commas and unescapes each value, so a
		// category containing an escaped comma isn't mis-split (RFC 5545 §3.3.11).
		vals, err := p.TextList()
		if err != nil {
			vals = strings.Split(p.Value, ",")
		}
		for _, c := range vals {
			if c = strings.TrimSpace(c); c != "" {
				out = append(out, c)
			}
		}
	}
	return out
}

// recurrenceElement maps an RRULE to an [MS-ASCAL] Recurrence element. Children
// follow the schema order: Type, Occurrences, Interval, WeekOfMonth, DayOfWeek,
// MonthOfYear, Until, DayOfMonth, CalendarType.
func recurrenceElement(event *ical.Event) *wbxml.Element {
	opt, err := event.Props.RecurrenceRule()
	if err != nil || opt == nil {
		return nil
	}
	typ, ok := easRecurrenceType(opt)
	if !ok {
		return nil
	}
	interval := opt.Interval
	if interval <= 0 {
		interval = 1
	}
	rec := wbxml.Node(wbxml.TagCalendarRecurrence)
	rec.Append(wbxml.Text(wbxml.TagCalendarType, strconv.Itoa(typ)))
	if opt.Count > 0 {
		rec.Append(wbxml.Text(wbxml.TagCalendarOccurrences, strconv.Itoa(opt.Count)))
	}
	rec.Append(wbxml.Text(wbxml.TagCalendarInterval, strconv.Itoa(interval)))
	if typ == 3 || typ == 6 {
		if w := weekOfMonth(opt); w != 0 {
			rec.Append(wbxml.Text(wbxml.TagCalendarWeekOfMonth, strconv.Itoa(w)))
		}
	}
	if typ == 1 || typ == 3 || typ == 6 {
		if mask := weekdayMask(opt.Byweekday); mask != 0 {
			rec.Append(wbxml.Text(wbxml.TagCalendarDayOfWeek, strconv.Itoa(mask)))
		}
	}
	if (typ == 5 || typ == 6) && len(opt.Bymonth) > 0 {
		rec.Append(wbxml.Text(wbxml.TagCalendarMonthOfYear, strconv.Itoa(opt.Bymonth[0])))
	}
	if opt.Count == 0 && !opt.Until.IsZero() {
		rec.Append(wbxml.Text(wbxml.TagCalendarUntil, opt.Until.UTC().Format(easCompactLayout)))
	}
	if (typ == 2 || typ == 5) && len(opt.Bymonthday) > 0 {
		rec.Append(wbxml.Text(wbxml.TagCalendarDayOfMonth, strconv.Itoa(opt.Bymonthday[0])))
	}
	if typ == 2 || typ == 3 || typ == 5 || typ == 6 {
		rec.Append(wbxml.Text(wbxml.TagCalendarCalendarType, "0"))
	}
	return rec
}

func easRecurrenceType(opt *rrule.ROption) (int, bool) {
	switch opt.Freq {
	case rrule.DAILY:
		return 0, true
	case rrule.WEEKLY:
		return 1, true
	case rrule.MONTHLY:
		if len(opt.Byweekday) > 0 {
			return 3, true
		}
		return 2, true
	case rrule.YEARLY:
		if len(opt.Byweekday) > 0 {
			return 6, true
		}
		return 5, true
	default:
		return 0, false
	}
}

// weekdayMask builds the EAS DayOfWeek bitmask (Sun=1 … Sat=64) from RRULE
// weekdays (rrule Monday=0 … Sunday=6).
func weekdayMask(wdays []rrule.Weekday) int {
	mask := 0
	for i := range wdays {
		mask |= 1 << uint((wdays[i].Day()+1)%7)
	}
	return mask
}

// weekOfMonth derives the EAS WeekOfMonth (1–5, 5=last) from a positional RRULE.
func weekOfMonth(opt *rrule.ROption) int {
	n := 0
	for i := range opt.Byweekday {
		if opt.Byweekday[i].N() != 0 {
			n = opt.Byweekday[i].N()
			break
		}
	}
	if n == 0 && len(opt.Bysetpos) > 0 {
		n = opt.Bysetpos[0]
	}
	if n < 0 {
		return 5
	}
	if n >= 1 && n <= 5 {
		return n
	}
	return 0
}

// --- write helpers --------------------------------------------------------

func setEventTime(event *ical.Event, prop string, ad *wbxml.Element, tag wbxml.Tag, allDay bool, loc *time.Location) {
	e := ad.Child(tag)
	if e == nil {
		return
	}
	t, ok := parseCompact(e.Str())
	if !ok {
		return
	}
	switch {
	case allDay:
		event.Props.SetDate(prop, t)
	case loc != nil:
		setZonedTime(event, prop, t.UTC(), loc)
	default:
		event.Props.SetDateTime(prop, t.UTC())
	}
}

func setReminder(event *ical.Event, mins string) {
	kept := event.Children[:0:0]
	for _, c := range event.Children {
		if c.Name != ical.CompAlarm {
			kept = append(kept, c)
		}
	}
	event.Children = kept
	if mins == "" {
		return
	}
	m, err := strconv.Atoi(mins)
	if err != nil {
		return
	}
	alarm := ical.NewComponent(ical.CompAlarm)
	alarm.Props.SetText(ical.PropAction, "DISPLAY")
	alarm.Props.SetText(ical.PropDescription, "Reminder")
	trig := ical.NewProp(ical.PropTrigger)
	trig.SetDuration(-time.Duration(m) * time.Minute)
	alarm.Props.Set(trig)
	event.Children = append(event.Children, alarm)
}

func setOrganizer(event *ical.Event, email, name string) {
	if email == "" {
		event.Props.Del(ical.PropOrganizer)
		return
	}
	p := ical.NewProp(ical.PropOrganizer)
	p.Value = "mailto:" + email
	if name != "" {
		p.Params.Set(ical.ParamCommonName, name)
	}
	event.Props.Set(p)
}

func setAttendees(event *ical.Event, atts *wbxml.Element) {
	delete(event.Props, ical.PropAttendee)
	for _, a := range atts.ChildrenWith(wbxml.TagCalendarAttendee) {
		email := a.ChildText(wbxml.TagCalendarEmail)
		if email == "" {
			continue
		}
		p := ical.NewProp(ical.PropAttendee)
		p.Value = "mailto:" + email
		if name := a.ChildText(wbxml.TagCalendarName); name != "" {
			p.Params.Set(ical.ParamCommonName, name)
		}
		p.Params.Set(ical.ParamRole, roleFromAttendeeType(a.ChildText(wbxml.TagCalendarAttendeeType)))
		if ps := partStatFromStatus(a.ChildText(wbxml.TagCalendarAttendeeStatus)); ps != "" {
			p.Params.Set(ical.ParamParticipationStatus, ps)
		}
		event.Props.Add(p)
	}
}

func roleFromAttendeeType(t string) string {
	switch t {
	case "2":
		return "OPT-PARTICIPANT"
	case "3":
		return "NON-PARTICIPANT"
	default:
		return "REQ-PARTICIPANT"
	}
}

func partStatFromStatus(s string) string {
	switch s {
	case "2":
		return "TENTATIVE"
	case "3":
		return "ACCEPTED"
	case "4":
		return "DECLINED"
	case "5":
		return "NEEDS-ACTION"
	default:
		return ""
	}
}

// setRecurrence maps an [MS-ASCAL] Recurrence element back to an RRULE.
func setRecurrence(event *ical.Event, rec *wbxml.Element) {
	opt := &rrule.ROption{Interval: 1}
	if iv := atoiOr(rec.ChildText(wbxml.TagCalendarInterval)); iv > 0 {
		opt.Interval = iv
	}
	switch rec.ChildText(wbxml.TagCalendarType) {
	case "0":
		opt.Freq = rrule.DAILY
	case "1":
		opt.Freq = rrule.WEEKLY
		opt.Byweekday = weekdaysFromMask(rec.ChildText(wbxml.TagCalendarDayOfWeek), 0)
	case "2":
		opt.Freq = rrule.MONTHLY
		if d := atoiOr(rec.ChildText(wbxml.TagCalendarDayOfMonth)); d != 0 {
			opt.Bymonthday = []int{d}
		}
	case "3":
		opt.Freq = rrule.MONTHLY
		opt.Byweekday = weekdaysFromMask(rec.ChildText(wbxml.TagCalendarDayOfWeek), nthWeek(rec))
	case "5":
		opt.Freq = rrule.YEARLY
		if d := atoiOr(rec.ChildText(wbxml.TagCalendarDayOfMonth)); d != 0 {
			opt.Bymonthday = []int{d}
		}
		if m := atoiOr(rec.ChildText(wbxml.TagCalendarMonthOfYear)); m != 0 {
			opt.Bymonth = []int{m}
		}
	case "6":
		opt.Freq = rrule.YEARLY
		opt.Byweekday = weekdaysFromMask(rec.ChildText(wbxml.TagCalendarDayOfWeek), nthWeek(rec))
		if m := atoiOr(rec.ChildText(wbxml.TagCalendarMonthOfYear)); m != 0 {
			opt.Bymonth = []int{m}
		}
	default:
		return
	}
	if occ := atoiOr(rec.ChildText(wbxml.TagCalendarOccurrences)); occ > 0 {
		opt.Count = occ
	} else if until := rec.ChildText(wbxml.TagCalendarUntil); until != "" {
		if t, ok := parseCompact(until); ok {
			opt.Until = t
		}
	}
	event.Props.SetRecurrenceRule(opt)
}

// nthWeek returns the RRULE BYDAY ordinal for an EAS WeekOfMonth (5=last → -1).
func nthWeek(rec *wbxml.Element) int {
	w := atoiOr(rec.ChildText(wbxml.TagCalendarWeekOfMonth))
	if w == 5 {
		return -1
	}
	return w
}

// weekdaysFromMask turns the EAS DayOfWeek bitmask into RRULE weekdays, applying
// nth (for monthly/yearly nth-weekday rules; 0 = no ordinal).
func weekdaysFromMask(mask string, nth int) []rrule.Weekday {
	m := atoiOr(mask)
	if m == 0 {
		return nil
	}
	// EAS bit → rrule.Weekday. Sunday=1<<0 … Saturday=1<<6.
	order := []rrule.Weekday{rrule.SU, rrule.MO, rrule.TU, rrule.WE, rrule.TH, rrule.FR, rrule.SA}
	var out []rrule.Weekday
	for i := range 7 {
		if m&(1<<uint(i)) != 0 {
			w := order[i]
			if nth != 0 {
				w = w.Nth(nth)
			}
			out = append(out, w)
		}
	}
	return out
}

// --- small shared helpers -------------------------------------------------

func icalText(event *ical.Event, name string) string {
	if p := event.Props.Get(name); p != nil {
		// Text() unescapes RFC 5545 §3.3.11 sequences (\\ \, \; \n); .Value is the
		// raw escaped form. Returning .Value would leak backslashes to the device
		// and compound them on every round-trip.
		if s, err := p.Text(); err == nil {
			return s
		}
		return p.Value
	}
	return ""
}

func setICalText(event *ical.Event, prop string, ad *wbxml.Element, tag wbxml.Tag, supported map[string]bool) {
	if e := ad.Child(tag); e != nil {
		setOrDel(event, prop, e.Str())
	} else if shouldClear(tag, supported) {
		event.Props.Del(prop)
	}
}

// removeReminder removes any VALARM components from the event.
func removeReminder(event *ical.Event) {
	kept := event.Children[:0:0]
	for _, c := range event.Children {
		if c.Name != ical.CompAlarm {
			kept = append(kept, c)
		}
	}
	event.Children = kept
}

func setOrDel(event *ical.Event, prop, value string) {
	value = icalSanitize(value)
	if value == "" {
		event.Props.Del(prop)
		return
	}
	event.Props.SetText(prop, value)
}

// icalSanitize makes a device-supplied string safe for an iCalendar TEXT
// property. go-ical's encoder rejects a value containing a bare CR or LF (and
// SetText only escapes LF), so a raw CR in a SUMMARY would fail the encode of the
// WHOLE object. Normalize CRLF/CR to LF (which SetText escapes to "\n") and drop
// other C0 control characters; coerce to valid UTF-8.
func icalSanitize(s string) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	b.Grow(len(s))
	prevCR := false
	for _, r := range s {
		switch {
		case r == '\r':
			b.WriteByte('\n')
			prevCR = true
			continue
		case r == '\n':
			if prevCR { // collapse CRLF into the single LF already written
				prevCR = false
				continue
			}
			b.WriteByte('\n')
		case r == '\t' || r >= 0x20:
			b.WriteRune(r)
		}
		prevCR = false
	}
	return b.String()
}

// mailAddr strips a CAL-ADDRESS "mailto:" scheme.
func mailAddr(v string) string {
	if i := strings.IndexByte(v, ':'); i >= 0 && strings.EqualFold(v[:i], "mailto") {
		return v[i+1:]
	}
	return v
}

func parseCompact(s string) (time.Time, bool) {
	s = strings.TrimSpace(s)
	for _, layout := range []string{easCompactLayout, "2006-01-02T15:04:05.000Z", "20060102T150405", "20060102"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}

func boolStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// atoiOr parses an EAS integer field, returning 0 when absent or malformed.
func atoiOr(s string) int {
	if n, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
		return n
	}
	return 0
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func newUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:]) + "@imap-activesync"
}
