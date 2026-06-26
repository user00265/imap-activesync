package eas_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-vcard"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/caldav"
	"github.com/emersion/go-webdav/carddav"
)

// In-memory, inspectable CardDAV/CalDAV backends. Tests seed them with fixtures
// and read back the stored objects to verify what the daemon wrote, independent
// of the daemon's code. Paths are nested so go-webdav's segment-count resource
// typing resolves principal/home-set/collection/object correctly.

func startDAVServer(t *testing.T, h http.Handler) string {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts.URL
}

// ---- CardDAV ----

const bookPath = "/user/books/default/"

type memCardDAV struct {
	mu   sync.Mutex
	objs map[string]carddav.AddressObject
	seq  int
}

func newMemCardDAV() *memCardDAV { return &memCardDAV{objs: map[string]carddav.AddressObject{}} }

func (m *memCardDAV) handler() http.Handler { return &carddav.Handler{Backend: m} }

func (m *memCardDAV) count() int { m.mu.Lock(); defer m.mu.Unlock(); return len(m.objs) }

// seed adds a vCard (the property lines between VERSION and END) under id.
func (m *memCardDAV) seed(id, props string) {
	raw := "BEGIN:VCARD\r\nVERSION:3.0\r\n" + props + "\r\nEND:VCARD\r\n"
	card, err := vcard.NewDecoder(bytes.NewReader([]byte(raw))).Decode()
	if err != nil {
		panic(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	m.objs[bookPath+id+".vcf"] = carddav.AddressObject{Path: bookPath + id + ".vcf", ETag: strconv.Itoa(m.seq), Card: card}
}

// firstCard returns the single stored vCard (for injection inspection).
func (m *memCardDAV) firstCard() (vcard.Card, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, o := range m.objs {
		return o.Card, true
	}
	return nil, false
}

func (m *memCardDAV) all() []carddav.AddressObject {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]carddav.AddressObject, 0, len(m.objs))
	for _, o := range m.objs {
		out = append(out, o)
	}
	return out
}

func (m *memCardDAV) CurrentUserPrincipal(context.Context) (string, error) {
	return "/user/", nil
}
func (m *memCardDAV) AddressBookHomeSetPath(context.Context) (string, error) {
	return "/user/books/", nil
}
func (m *memCardDAV) ListAddressBooks(context.Context) ([]carddav.AddressBook, error) {
	return []carddav.AddressBook{{Path: bookPath, Name: "Contacts"}}, nil
}
func (m *memCardDAV) GetAddressBook(context.Context, string) (*carddav.AddressBook, error) {
	return &carddav.AddressBook{Path: bookPath, Name: "Contacts"}, nil
}
func (m *memCardDAV) CreateAddressBook(context.Context, *carddav.AddressBook) error { return nil }
func (m *memCardDAV) DeleteAddressBook(context.Context, string) error               { return nil }
func (m *memCardDAV) ListAddressObjects(context.Context, string, *carddav.AddressDataRequest) ([]carddav.AddressObject, error) {
	return m.all(), nil
}
func (m *memCardDAV) QueryAddressObjects(context.Context, string, *carddav.AddressBookQuery) ([]carddav.AddressObject, error) {
	return m.all(), nil
}
func (m *memCardDAV) GetAddressObject(_ context.Context, path string, _ *carddav.AddressDataRequest) (*carddav.AddressObject, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if o, ok := m.objs[path]; ok {
		oc := o
		return &oc, nil
	}
	return nil, webdav.NewHTTPError(http.StatusNotFound, errors.New("not found"))
}
func (m *memCardDAV) PutAddressObject(_ context.Context, path string, card vcard.Card, _ *carddav.PutAddressObjectOptions) (*carddav.AddressObject, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	o := carddav.AddressObject{Path: path, ETag: strconv.Itoa(m.seq), Card: card}
	m.objs[path] = o
	return &o, nil
}
func (m *memCardDAV) DeleteAddressObject(_ context.Context, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objs, path)
	return nil
}

// ---- CalDAV ----

const calPath = "/user/cals/default/"

type memCalDAV struct {
	mu   sync.Mutex
	objs map[string]caldav.CalendarObject
	seq  int
	// putFails, when set, makes PutCalendarObject fail for any object it returns
	// true for — used to simulate a transient backend write failure mid-batch.
	putFails func(*ical.Calendar) bool
}

func newMemCalDAV() *memCalDAV { return &memCalDAV{objs: map[string]caldav.CalendarObject{}} }

func (m *memCalDAV) handler() http.Handler { return &caldav.Handler{Backend: m} }

func (m *memCalDAV) count() int { m.mu.Lock(); defer m.mu.Unlock(); return len(m.objs) }

// seedRaw stores a full VCALENDAR document under id (test fixture setup).
func (m *memCalDAV) seedRaw(id, raw string) {
	cal, err := ical.NewDecoder(bytes.NewReader([]byte(raw))).Decode()
	if err != nil {
		panic(err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	m.objs[calPath+id+".ics"] = caldav.CalendarObject{Path: calPath + id + ".ics", ETag: strconv.Itoa(m.seq), Data: cal}
}

// findComp returns the first stored component (VEVENT/VTODO) with SUMMARY==summary.
func (m *memCalDAV) findComp(summary string) (*ical.Component, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, o := range m.objs {
		for _, c := range o.Data.Children {
			if p := c.Props.Get("SUMMARY"); p != nil && p.Value == summary {
				return c, true
			}
		}
	}
	return nil, false
}

// allEvents returns every stored VEVENT (across all objects).
func (m *memCalDAV) allEvents() []*ical.Component {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*ical.Component
	for _, o := range m.objs {
		for _, c := range o.Data.Children {
			if c.Name == ical.CompEvent {
				out = append(out, c)
			}
		}
	}
	return out
}

// allTodos returns every stored VTODO (across all objects).
func (m *memCalDAV) allTodos() []*ical.Component {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*ical.Component
	for _, o := range m.objs {
		for _, c := range o.Data.Children {
			if c.Name == ical.CompToDo {
				out = append(out, c)
			}
		}
	}
	return out
}

// componentsByUID returns every VEVENT with the given UID (master + overrides).
func (m *memCalDAV) componentsByUID(uid string) []*ical.Component {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []*ical.Component
	for _, o := range m.objs {
		for _, c := range o.Data.Children {
			if c.Name == ical.CompEvent {
				if p := c.Props.Get("UID"); p != nil && p.Value == uid {
					out = append(out, c)
				}
			}
		}
	}
	return out
}

// partStat returns the PARTSTAT of the attendee whose CAL-ADDRESS contains email
// on the component named summary (across master + overrides; first match wins).
func (m *memCalDAV) partStat(summary, email string) string {
	c, ok := m.findComp(summary)
	if !ok {
		return ""
	}
	for i := range c.Props["ATTENDEE"] {
		a := c.Props["ATTENDEE"][i]
		if strings.Contains(a.Value, email) {
			return a.Params.Get("PARTSTAT")
		}
	}
	return ""
}

func (m *memCalDAV) all() []caldav.CalendarObject {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]caldav.CalendarObject, 0, len(m.objs))
	for _, o := range m.objs {
		out = append(out, o)
	}
	return out
}

func (m *memCalDAV) CurrentUserPrincipal(context.Context) (string, error) {
	return "/user/", nil
}
func (m *memCalDAV) CalendarHomeSetPath(context.Context) (string, error) {
	return "/user/cals/", nil
}
func (m *memCalDAV) ListCalendars(context.Context) ([]caldav.Calendar, error) {
	return []caldav.Calendar{{Path: calPath, Name: "Calendar", SupportedComponentSet: []string{"VEVENT", "VTODO"}}}, nil
}
func (m *memCalDAV) GetCalendar(_ context.Context, path string) (*caldav.Calendar, error) {
	return &caldav.Calendar{Path: path, Name: "Calendar"}, nil
}
func (m *memCalDAV) CreateCalendar(context.Context, *caldav.Calendar) error { return nil }
func (m *memCalDAV) ListCalendarObjects(context.Context, string, *caldav.CalendarCompRequest) ([]caldav.CalendarObject, error) {
	return m.all(), nil
}
func (m *memCalDAV) QueryCalendarObjects(context.Context, string, *caldav.CalendarQuery) ([]caldav.CalendarObject, error) {
	return m.all(), nil
}
func (m *memCalDAV) GetCalendarObject(_ context.Context, path string, _ *caldav.CalendarCompRequest) (*caldav.CalendarObject, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if o, ok := m.objs[path]; ok {
		oc := o
		return &oc, nil
	}
	return nil, webdav.NewHTTPError(http.StatusNotFound, errors.New("not found"))
}
func (m *memCalDAV) PutCalendarObject(_ context.Context, path string, cal *ical.Calendar, _ *caldav.PutCalendarObjectOptions) (*caldav.CalendarObject, error) {
	if m.putFails != nil && m.putFails(cal) {
		return nil, webdav.NewHTTPError(http.StatusInsufficientStorage, errors.New("simulated transient backend failure"))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	o := caldav.CalendarObject{Path: path, ETag: strconv.Itoa(m.seq), ModTime: time.Unix(0, 0), Data: cal}
	m.objs[path] = o
	return &o, nil
}
func (m *memCalDAV) DeleteCalendarObject(_ context.Context, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.objs, path)
	return nil
}
