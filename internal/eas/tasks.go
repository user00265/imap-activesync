package eas

import (
	"bytes"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/teambition/rrule-go"

	"imap-activesync/internal/eas/wbxml"
)

// renderTaskData maps an iCalendar VTODO to EAS Tasks ApplicationData
// ([MS-ASTASK]). Dates are normalized to UTC.
func renderTaskData(data []byte) *wbxml.Element {
	ad := wbxml.Node(wbxml.TagAirSyncApplicationData)
	cal, err := ical.NewDecoder(bytes.NewReader(data)).Decode()
	if err != nil {
		return ad
	}
	todo := firstTodo(cal)
	if todo == nil {
		return ad
	}

	appendIf(ad, wbxml.TagTasksSubject, compText(todo, ical.PropSummary))
	ad.Append(wbxml.Text(wbxml.TagTasksImportance, strconv.Itoa(importance(todo))))

	// [MS-ASTASK]: all Tasks date elements (Start/Due/Completed/Reminder, and the
	// Recurrence Start/Until below) are dateTime ([MS-ASDTYPE] 2.3), not the
	// Compact DateTime that Calendar uses.
	//
	// Local vs UTC (resolved, bounded by design): the spec separates StartDate/
	// DueDate (LOCAL) from UtcStartDate/UtcDueDate (UTC). propTime() resolves every
	// iCal time to an absolute UTC instant — a CalDAV VTODO carries no device-local
	// zone, and tasks created through this bridge are stored as UTC — so there is no
	// distinct local wall-clock to render; local==UTC is the only well-defined
	// value, and we emit that same instant for both. This matches the spec's own
	// date-anchored example ([MS-ASTASK] 2.2.2.26 StartDate shows "...T00:00:00.000Z"
	// with UtcStartDate carrying the timezone offset). The one case it cannot
	// reproduce is a foreign task with a specific timed start in a known non-UTC
	// zone, where Utc* would differ from the local field by that offset — data this
	// bridge does not have. Locked by TestTasks_LocalAndUtcDatesConsistent.
	if start, ok := propTime(todo, ical.PropDateTimeStart); ok {
		ad.Append(wbxml.Text(wbxml.TagTasksUtcStartDate, start.Format(easDateLayout)))
		ad.Append(wbxml.Text(wbxml.TagTasksStartDate, start.Format(easDateLayout)))
	}
	if due, ok := propTime(todo, ical.PropDue); ok {
		ad.Append(wbxml.Text(wbxml.TagTasksUtcDueDate, due.Format(easDateLayout)))
		ad.Append(wbxml.Text(wbxml.TagTasksDueDate, due.Format(easDateLayout)))
	}

	complete := taskComplete(todo)
	ad.Append(wbxml.Text(wbxml.TagTasksComplete, boolStr(complete)))
	if complete {
		if dc, ok := propTime(todo, ical.PropCompleted); ok {
			ad.Append(wbxml.Text(wbxml.TagTasksDateCompleted, dc.Format(easDateLayout)))
		}
	}

	if rt, ok := reminderTime(todo); ok {
		ad.Append(wbxml.Text(wbxml.TagTasksReminderSet, "1"))
		ad.Append(wbxml.Text(wbxml.TagTasksReminderTime, rt.Format(easDateLayout)))
	} else {
		ad.Append(wbxml.Text(wbxml.TagTasksReminderSet, "0"))
	}

	ad.Append(wbxml.Text(wbxml.TagTasksSensitivity, strconv.Itoa(easSensitivity(compText(todo, ical.PropClass)))))

	if cats := collectCategories(todo.Props); len(cats) > 0 {
		c := wbxml.Node(wbxml.TagTasksCategories)
		for _, cat := range cats {
			c.Append(wbxml.Text(wbxml.TagTasksCategory, cat))
		}
		ad.Append(c)
	}
	if rec := taskRecurrence(todo); rec != nil {
		ad.Append(rec)
	}
	if desc := compText(todo, ical.PropDescription); desc != "" {
		ad.Append(plainBody(desc))
	}
	return ad
}

// encodeTask serializes an EAS Tasks ApplicationData into a new VCALENDAR/VTODO
// (Sync Add).
func encodeTask(ad *wbxml.Element) ([]byte, error) {
	cal := newCalendar()
	todo := ical.NewComponent(ical.CompToDo)
	applyTaskToTodo(todo, ad, nil)
	ensureTodoDefaults(todo)
	cal.Children = append(cal.Children, todo)
	return encodeICal(cal)
}

// mergeTask overlays an EAS Tasks ApplicationData onto an existing VTODO (Sync
// Change). Fields in `supported` that are absent from `ad` are ghosted; absent
// fields NOT in `supported` (when non-empty) are cleared ([MS-ASCMD] 2.2.3.182).
func mergeTask(existing []byte, ad *wbxml.Element, supported []string) ([]byte, error) {
	cal, err := ical.NewDecoder(bytes.NewReader(existing)).Decode()
	if err != nil {
		return nil, err
	}
	todo := firstTodo(cal)
	if todo == nil {
		todo = ical.NewComponent(ical.CompToDo)
		cal.Children = append(cal.Children, todo)
	}
	applyTaskToTodo(todo, ad, makeSupportedSet(supported))
	ensureTodoDefaults(todo)
	return encodeICal(cal)
}

// ensureTodoDefaults guarantees the VTODO properties go-ical requires on encode
// (exactly one UID and DTSTAMP).
func ensureTodoDefaults(todo *ical.Component) {
	if todo.Props.Get(ical.PropUID) == nil {
		todo.Props.SetText(ical.PropUID, newUID())
	}
	if todo.Props.Get(ical.PropDateTimeStamp) == nil {
		todo.Props.SetDateTime(ical.PropDateTimeStamp, time.Now().UTC())
	}
}

// applyTaskToTodo writes the present EAS task fields onto todo, leaving omitted
// (ghosted) fields untouched. When supported is non-nil, absent fields NOT in
// supported are cleared ([MS-ASCMD] 2.2.3.182). Time fields are always ghosted.
func applyTaskToTodo(todo *ical.Component, ad *wbxml.Element, supported map[string]bool) {
	if e := ad.Child(wbxml.TagTasksSubject); e != nil {
		setCompOrDel(todo, ical.PropSummary, e.Str())
	} else if shouldClear(wbxml.TagTasksSubject, supported) {
		todo.Props.Del(ical.PropSummary)
	}
	if e := ad.Child(wbxml.TagTasksImportance); e != nil {
		todo.Props.SetText(ical.PropPriority, strconv.Itoa(priorityFromImportance(e.Str())))
	} else if shouldClear(wbxml.TagTasksImportance, supported) {
		todo.Props.Del(ical.PropPriority)
	}
	setTaskTime(todo, ical.PropDateTimeStart, ad, wbxml.TagTasksUtcStartDate, wbxml.TagTasksStartDate)
	setTaskTime(todo, ical.PropDue, ad, wbxml.TagTasksUtcDueDate, wbxml.TagTasksDueDate)
	if e := ad.Child(wbxml.TagTasksComplete); e != nil {
		applyComplete(todo, e.Str() == "1", ad)
	}
	if e := ad.Child(wbxml.TagTasksSensitivity); e != nil {
		todo.Props.SetText(ical.PropClass, classFromSensitivity(e.Str()))
	} else if shouldClear(wbxml.TagTasksSensitivity, supported) {
		todo.Props.Del(ical.PropClass)
	}
	if b := ad.Child(wbxml.TagAirSyncBaseBody); b != nil {
		setCompOrDel(todo, ical.PropDescription, sanitizeText(b.ChildText(wbxml.TagAirSyncBaseData)))
	} else if shouldClear(wbxml.TagAirSyncBaseBody, supported) {
		todo.Props.Del(ical.PropDescription)
	}
	if c := ad.Child(wbxml.TagTasksCategories); c != nil {
		var cats []string
		for _, cat := range c.ChildrenWith(wbxml.TagTasksCategory) {
			if cat.Str() != "" {
				cats = append(cats, cat.Str())
			}
		}
		setCompOrDel(todo, ical.PropCategories, strings.Join(cats, ","))
	} else if shouldClear(wbxml.TagTasksCategories, supported) {
		todo.Props.Del(ical.PropCategories)
	}
	applyTaskReminder(todo, ad)
	if rec := ad.Child(wbxml.TagTasksRecurrence); rec != nil {
		setTaskRecurrence(todo, rec)
	}
}

// --- read helpers ---------------------------------------------------------

func firstTodo(cal *ical.Calendar) *ical.Component {
	for _, c := range cal.Children {
		if c.Name == ical.CompToDo {
			return c
		}
	}
	return nil
}

func compText(c *ical.Component, name string) string {
	if p := c.Props.Get(name); p != nil {
		// Unescape RFC 5545 §3.3.11 sequences rather than leaking the raw escaped
		// .Value (which would compound backslashes on round-trip).
		if s, err := p.Text(); err == nil {
			return s
		}
		return p.Value
	}
	return ""
}

func propTime(c *ical.Component, name string) (time.Time, bool) {
	p := c.Props.Get(name)
	if p == nil {
		return time.Time{}, false
	}
	t, err := p.DateTime(time.UTC)
	if err != nil {
		return time.Time{}, false
	}
	return t.UTC(), true
}

// importance maps iCalendar PRIORITY (1 high … 9 low, 0 undefined) to the EAS
// Tasks Importance enum (0 low, 1 normal, 2 high).
func importance(c *ical.Component) int {
	p := c.Props.Get(ical.PropPriority)
	if p == nil {
		return 1
	}
	n, err := strconv.Atoi(strings.TrimSpace(p.Value))
	if err != nil {
		return 1
	}
	switch {
	case n == 0:
		return 1
	case n <= 4:
		return 2
	case n == 5:
		return 1
	default:
		return 0
	}
}

func priorityFromImportance(s string) int {
	switch s {
	case "2":
		return 1 // high
	case "0":
		return 9 // low
	default:
		return 5 // normal
	}
}

func taskComplete(c *ical.Component) bool {
	if strings.EqualFold(compText(c, ical.PropStatus), "COMPLETED") {
		return true
	}
	if pc := compText(c, ical.PropPercentComplete); pc != "" {
		if n, err := strconv.Atoi(pc); err == nil && n >= 100 {
			return true
		}
	}
	return false
}

// reminderTime resolves a VTODO's alarm to an absolute UTC reminder time
// ([MS-ASTASK] ReminderTime), handling both absolute and start/due-relative
// triggers.
func reminderTime(c *ical.Component) (time.Time, bool) {
	start, hasStart := propTime(c, ical.PropDateTimeStart)
	due, hasDue := propTime(c, ical.PropDue)
	for _, child := range c.Children {
		if child.Name != ical.CompAlarm {
			continue
		}
		trig := child.Props.Get(ical.PropTrigger)
		if trig == nil {
			continue
		}
		if trig.ValueType() == ical.ValueDateTime {
			if t, err := trig.DateTime(time.UTC); err == nil {
				return t.UTC(), true
			}
			continue
		}
		d, err := trig.Duration()
		if err != nil {
			continue
		}
		base, hasBase := start, hasStart
		if strings.EqualFold(trig.Params.Get(ical.ParamRelated), "END") {
			base, hasBase = due, hasDue
		}
		if hasBase {
			return base.Add(d), true
		}
	}
	return time.Time{}, false
}

// taskRecurrence maps an RRULE to an [MS-ASTASK] Recurrence element.
func taskRecurrence(c *ical.Component) *wbxml.Element {
	opt, err := c.Props.RecurrenceRule()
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
	rec := wbxml.Node(wbxml.TagTasksRecurrence)
	rec.Append(wbxml.Text(wbxml.TagTasksType, strconv.Itoa(typ)))
	if start, ok := propTime(c, ical.PropDateTimeStart); ok {
		rec.Append(wbxml.Text(wbxml.TagTasksStart, start.Format(easDateLayout)))
	}
	if opt.Count == 0 && !opt.Until.IsZero() {
		rec.Append(wbxml.Text(wbxml.TagTasksUntil, opt.Until.UTC().Format(easDateLayout)))
	}
	if opt.Count > 0 {
		rec.Append(wbxml.Text(wbxml.TagTasksOccurrences, strconv.Itoa(opt.Count)))
	}
	rec.Append(wbxml.Text(wbxml.TagTasksInterval, strconv.Itoa(interval)))
	if (typ == 2 || typ == 5) && len(opt.Bymonthday) > 0 {
		rec.Append(wbxml.Text(wbxml.TagTasksDayOfMonth, strconv.Itoa(opt.Bymonthday[0])))
	}
	if typ == 1 || typ == 3 || typ == 6 {
		if mask := weekdayMask(opt.Byweekday); mask != 0 {
			rec.Append(wbxml.Text(wbxml.TagTasksDayOfWeek, strconv.Itoa(mask)))
		}
	}
	if (typ == 5 || typ == 6) && len(opt.Bymonth) > 0 {
		rec.Append(wbxml.Text(wbxml.TagTasksMonthOfYear, strconv.Itoa(opt.Bymonth[0])))
	}
	if typ == 3 || typ == 6 {
		if w := weekOfMonth(opt); w != 0 {
			rec.Append(wbxml.Text(wbxml.TagTasksWeekOfMonth, strconv.Itoa(w)))
		}
	}
	if typ == 2 || typ == 3 || typ == 5 || typ == 6 {
		rec.Append(wbxml.Text(wbxml.TagTasksCalendarType, "0"))
	}
	return rec
}

// --- write helpers --------------------------------------------------------

func setCompOrDel(c *ical.Component, prop, value string) {
	value = icalSanitize(value)
	if value == "" {
		c.Props.Del(prop)
		return
	}
	c.Props.SetText(prop, value)
}

func setTaskTime(todo *ical.Component, prop string, ad *wbxml.Element, utcTag, localTag wbxml.Tag) {
	e := ad.Child(utcTag)
	if e == nil {
		e = ad.Child(localTag)
	}
	if e == nil {
		return
	}
	if e.Str() == "" {
		todo.Props.Del(prop)
		return
	}
	if t, ok := parseCompact(e.Str()); ok {
		todo.Props.SetDateTime(prop, t)
	}
}

// applyComplete maps the EAS Complete flag onto STATUS/PERCENT-COMPLETE/COMPLETED.
func applyComplete(todo *ical.Component, done bool, ad *wbxml.Element) {
	if !done {
		todo.Props.Del(ical.PropStatus)
		todo.Props.Del(ical.PropCompleted)
		todo.Props.SetText(ical.PropPercentComplete, "0")
		return
	}
	todo.Props.SetText(ical.PropStatus, "COMPLETED")
	todo.Props.SetText(ical.PropPercentComplete, "100")
	if e := ad.Child(wbxml.TagTasksDateCompleted); e != nil {
		if t, ok := parseCompact(e.Str()); ok {
			todo.Props.SetDateTime(ical.PropCompleted, t)
		}
	} else if todo.Props.Get(ical.PropCompleted) == nil {
		todo.Props.SetDateTime(ical.PropCompleted, time.Now().UTC())
	}
}

// applyTaskReminder maps ReminderSet/ReminderTime onto an absolute-trigger VALARM.
func applyTaskReminder(todo *ical.Component, ad *wbxml.Element) {
	set := ad.Child(wbxml.TagTasksReminderSet)
	if set == nil {
		return
	}
	kept := todo.Children[:0:0]
	for _, c := range todo.Children {
		if c.Name != ical.CompAlarm {
			kept = append(kept, c)
		}
	}
	todo.Children = kept
	if set.Str() != "1" {
		return
	}
	t, ok := parseCompact(ad.ChildText(wbxml.TagTasksReminderTime))
	if !ok {
		return
	}
	alarm := ical.NewComponent(ical.CompAlarm)
	alarm.Props.SetText(ical.PropAction, "DISPLAY")
	alarm.Props.SetText(ical.PropDescription, "Reminder")
	trig := ical.NewProp(ical.PropTrigger)
	trig.SetValueType(ical.ValueDateTime)
	trig.SetDateTime(t)
	alarm.Props.Set(trig)
	todo.Children = append(todo.Children, alarm)
}

// setTaskRecurrence maps an [MS-ASTASK] Recurrence element back to an RRULE.
func setTaskRecurrence(todo *ical.Component, rec *wbxml.Element) {
	opt := &rrule.ROption{Interval: 1}
	if iv := atoiOr(rec.ChildText(wbxml.TagTasksInterval)); iv > 0 {
		opt.Interval = iv
	}
	switch rec.ChildText(wbxml.TagTasksType) {
	case "0":
		opt.Freq = rrule.DAILY
	case "1":
		opt.Freq = rrule.WEEKLY
		opt.Byweekday = weekdaysFromMask(rec.ChildText(wbxml.TagTasksDayOfWeek), 0)
	case "2":
		opt.Freq = rrule.MONTHLY
		if d := atoiOr(rec.ChildText(wbxml.TagTasksDayOfMonth)); d != 0 {
			opt.Bymonthday = []int{d}
		}
	case "3":
		opt.Freq = rrule.MONTHLY
		opt.Byweekday = weekdaysFromMask(rec.ChildText(wbxml.TagTasksDayOfWeek), taskNthWeek(rec))
	case "5":
		opt.Freq = rrule.YEARLY
		if d := atoiOr(rec.ChildText(wbxml.TagTasksDayOfMonth)); d != 0 {
			opt.Bymonthday = []int{d}
		}
		if m := atoiOr(rec.ChildText(wbxml.TagTasksMonthOfYear)); m != 0 {
			opt.Bymonth = []int{m}
		}
	case "6":
		opt.Freq = rrule.YEARLY
		opt.Byweekday = weekdaysFromMask(rec.ChildText(wbxml.TagTasksDayOfWeek), taskNthWeek(rec))
		if m := atoiOr(rec.ChildText(wbxml.TagTasksMonthOfYear)); m != 0 {
			opt.Bymonth = []int{m}
		}
	default:
		return
	}
	if occ := atoiOr(rec.ChildText(wbxml.TagTasksOccurrences)); occ > 0 {
		opt.Count = occ
	} else if until := rec.ChildText(wbxml.TagTasksUntil); until != "" {
		if t, ok := parseCompact(until); ok {
			opt.Until = t
		}
	}
	todo.Props.SetRecurrenceRule(opt)
}

func taskNthWeek(rec *wbxml.Element) int {
	if atoiOr(rec.ChildText(wbxml.TagTasksWeekOfMonth)) == 5 {
		return -1
	}
	return atoiOr(rec.ChildText(wbxml.TagTasksWeekOfMonth))
}
