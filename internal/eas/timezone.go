package eas

import (
	"encoding/base64"
	"encoding/binary"
	"strconv"
	"sync"
	"time"
)

// EAS represents a calendar item's timezone as a base64 [MS-ASDTYPE] TimeZone:
// a 172-byte little-endian TIME_ZONE_INFORMATION (Bias + StandardName/Date/Bias +
// DaylightName/Date/Bias). The event times themselves are sent in UTC; the
// TimeZone tells the device how to display them and how to expand recurrences
// across DST. We derive it from the event's IANA TZID.

// systemTime mirrors the Win32 SYSTEMTIME used by TIME_ZONE_INFORMATION. For a
// recurring (rule-based) transition Year is 0 and Day holds the occurrence in the
// month (1–5, 5 = last).
type systemTime struct {
	year, month, dayOfWeek, day, hour, minute, second, milli uint16
}

var tzBlobCache sync.Map // "loc|year" -> string

// easTimezone returns the MS timezone blob for a location, observed in ref's
// year (DST rules can shift year to year). UTC / nil yields the all-zero blob.
func easTimezone(loc *time.Location, ref time.Time) string {
	if loc == nil || loc == time.UTC {
		return utcTimezoneBlob
	}
	key := loc.String() + "|" + strconv.Itoa(ref.Year())
	if v, ok := tzBlobCache.Load(key); ok {
		return v.(string)
	}
	blob := buildTimezoneBlob(loc, ref.Year())
	tzBlobCache.Store(key, blob)
	return blob
}

func buildTimezoneBlob(loc *time.Location, year int) string {
	std, dst, hasDST, stdDate, dstDate := analyzeZone(loc, year)
	buf := make([]byte, 172)
	// Bias: minutes to add to local to reach UTC, i.e. -stdOffset.
	binary.LittleEndian.PutUint32(buf[0:], biasMinutes(-std))
	// StandardBias stays 0; StandardName/DaylightName left empty (optional).
	if hasDST {
		putSystemTime(buf[68:], stdDate)
		putSystemTime(buf[152:], dstDate)
		binary.LittleEndian.PutUint32(buf[168:], biasMinutes(-(dst - std)))
	}
	return base64.StdEncoding.EncodeToString(buf)
}

// biasMinutes converts an offset in seconds to a signed minute bias, as the
// little-endian uint32 bit pattern the wire format stores. Timezone offsets are
// bounded to ±14h, so the conversion cannot overflow.
func biasMinutes(seconds int) uint32 {
	return uint32(int32(seconds / 60)) // #nosec G115 -- tz offsets are bounded to ±14h
}

// u16 narrows a small, bounded calendar field (month, weekday, hour, …).
func u16(n int) uint16 {
	return uint16(n) // #nosec G115 -- SYSTEMTIME fields are small bounded values
}

// analyzeZone determines a location's standard and daylight offsets (seconds east
// of UTC) and the two transition rules for the given year. hasDST is false for a
// fixed-offset zone.
func analyzeZone(loc *time.Location, year int) (std, dst int, hasDST bool, stdDate, dstDate systemTime) {
	offAt := func(t time.Time) int { _, o := t.Zone(); return o }
	janOff := offAt(time.Date(year, 1, 15, 12, 0, 0, 0, loc))
	julOff := offAt(time.Date(year, 7, 15, 12, 0, 0, 0, loc))
	if janOff == julOff {
		return janOff, janOff, false, systemTime{}, systemTime{}
	}
	std, dst = janOff, julOff
	if janOff > julOff {
		std, dst = julOff, janOff // DST is the larger (more-east) offset
	}

	start := time.Date(year, 1, 1, 0, 0, 0, 0, loc)
	prev := offAt(start)
	for h := 1; h < 366*24; h++ {
		t := start.Add(time.Duration(h) * time.Hour)
		if t.Year() != year {
			break
		}
		cur := offAt(t)
		if cur == prev {
			continue
		}
		// Wall-clock time of the transition, in the offset that was in effect
		// just before it (the rule's reference time, e.g. 02:00 local).
		wall := t.UTC().Add(time.Duration(prev) * time.Second)
		if cur == dst {
			dstDate = toSystemTime(wall)
		} else {
			stdDate = toSystemTime(wall)
		}
		prev = cur
	}
	return std, dst, true, stdDate, dstDate
}

func toSystemTime(w time.Time) systemTime {
	return systemTime{
		month:     u16(int(w.Month())),
		dayOfWeek: u16(int(w.Weekday())), // time.Sunday == 0 == SYSTEMTIME Sunday
		day:       u16(nthWeekdayOfMonth(w)),
		hour:      u16(w.Hour()),
		minute:    u16(w.Minute()),
	}
}

// nthWeekdayOfMonth returns which occurrence (1–4) of its weekday the date is, or
// 5 when it is the last such weekday in the month (the SYSTEMTIME "last" code).
func nthWeekdayOfMonth(w time.Time) int {
	if w.Day()+7 > daysInMonth(w.Year(), w.Month()) {
		return 5
	}
	return (w.Day()-1)/7 + 1
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

func putSystemTime(b []byte, s systemTime) {
	for i, v := range []uint16{s.year, s.month, s.dayOfWeek, s.day, s.hour, s.minute, s.second, s.milli} {
		binary.LittleEndian.PutUint16(b[i*2:], v)
	}
}
