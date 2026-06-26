// Package dav_test is a black-box, RFC-grounded red/blue suite for the CardDAV
// and CalDAV client backends. It exercises the public Backend surface
// (NewCardDAV/NewCalDAV, Collections/List/Fetch/Put/Update/Delete) end-to-end
// against an in-memory go-webdav server, and asserts the failure paths fail
// closed (error, never panic).
//
// RFC citations are to the LOCAL copies under docs/rfc and were verified by
// reading those files; section numbers are not quoted from memory.
//
//	docs/rfc/rfc6352-carddav.txt  §7.1.1 CARDDAV:addressbook-home-set,
//	    §8.6 addressbook-query REPORT, §8.7 addressbook-multiget REPORT,
//	    §6.3.2.3 Address Object Resource Entity Tag.
//	docs/rfc/rfc4791-caldav.txt   §6.2.1 CALDAV:calendar-home-set,
//	    §7.8 calendar-query REPORT, §7.9 calendar-multiget REPORT,
//	    §5.3.2 Creating Calendar Object Resources (PUT).
//	docs/rfc/rfc4918-webdav.txt   §8.6 ETag, §9.1 PROPFIND,
//	    §9.6 DELETE, §11.1/§13 207 Multi-Status.
package dav_test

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

	"github.com/emersion/go-ical"
	"github.com/emersion/go-vcard"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/caldav"
	"github.com/emersion/go-webdav/carddav"

	"imap-activesync/internal/dav"
)

// ---------------------------------------------------------------------------
// Mock infrastructure (test code). Minimal in-memory CardDAV/CalDAV backends
// served through go-webdav's Handler over httptest, plus middleware to inject
// transport-level failures (auth, status codes, malformed XML).
//
// Paths are nested — /user/books/default/ and /user/cals/default/ — because
// go-webdav's Handler infers resource type (principal / home-set / collection /
// object) from the request path's segment count. This mirrors the layout a
// real server exposes for the home-set traversal of RFC 6352 §7.1.1 and
// RFC 4791 §6.2.1.
// ---------------------------------------------------------------------------

const (
	testUser = "alice"
	testPass = "s3cret"
	bookPath = "/user/books/default/"
	calPath  = "/user/cals/default/"
)

// startServer serves h via httptest and returns its base URL. h is expected to
// already include any auth/failure middleware the test wants.
func startServer(t *testing.T, h http.Handler) string {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts.URL
}

// basicAuth wraps h, rejecting requests whose credentials don't match
// user/pass with 401. RFC 4918 inherits HTTP auth; a client given wrong
// credentials must see the 401 as an error.
func basicAuth(user, pass string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != user || p != pass {
			w.Header().Set("WWW-Authenticate", `Basic realm="dav"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// statusFault returns a handler that always replies with the given status code
// (used to assert 401/403/500 surface as client errors, not panics).
func statusFault(code int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, http.StatusText(code), code)
	})
}

// truncatedMultiStatus returns a handler that answers every request with a
// 207 whose XML body is cut off mid-element. RFC 4918 §11.1/§13 define the
// 207 Multi-Status; a body that is not well-formed XML must produce a parse
// error, never a panic.
func truncatedMultiStatus() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		w.WriteHeader(http.StatusMultiStatus)
		// Well-formed prologue, then truncated: <response> never closes.
		_, _ = w.Write([]byte(`<?xml version="1.0"?><multistatus xmlns="DAV:"><response><href>/user/`))
	})
}

// ---- in-memory CardDAV backend ----

type memCardDAV struct {
	mu   sync.Mutex
	objs map[string]carddav.AddressObject
	seq  int
}

func newMemCardDAV() *memCardDAV { return &memCardDAV{objs: map[string]carddav.AddressObject{}} }

func (m *memCardDAV) handler() http.Handler { return &carddav.Handler{Backend: m} }

func (m *memCardDAV) get(path string) (carddav.AddressObject, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[path]
	return o, ok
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
	if o, ok := m.get(path); ok {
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
	if _, ok := m.objs[path]; !ok {
		return webdav.NewHTTPError(http.StatusNotFound, errors.New("not found"))
	}
	delete(m.objs, path)
	return nil
}

// ---- in-memory CalDAV backend ----

type memCalDAV struct {
	mu   sync.Mutex
	objs map[string]caldav.CalendarObject
	seq  int
}

func newMemCalDAV() *memCalDAV { return &memCalDAV{objs: map[string]caldav.CalendarObject{}} }

func (m *memCalDAV) handler() http.Handler { return &caldav.Handler{Backend: m} }

func (m *memCalDAV) get(path string) (caldav.CalendarObject, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	o, ok := m.objs[path]
	return o, ok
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
	if o, ok := m.get(path); ok {
		oc := o
		return &oc, nil
	}
	return nil, webdav.NewHTTPError(http.StatusNotFound, errors.New("not found"))
}
func (m *memCalDAV) PutCalendarObject(_ context.Context, path string, cal *ical.Calendar, _ *caldav.PutCalendarObjectOptions) (*caldav.CalendarObject, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	o := caldav.CalendarObject{Path: path, ETag: strconv.Itoa(m.seq), Data: cal}
	m.objs[path] = o
	return &o, nil
}
func (m *memCalDAV) DeleteCalendarObject(_ context.Context, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.objs[path]; !ok {
		return webdav.NewHTTPError(http.StatusNotFound, errors.New("not found"))
	}
	delete(m.objs, path)
	return nil
}

// ---- fixtures ----

func vcardRaw(fn, email string) string {
	return "BEGIN:VCARD\r\nVERSION:3.0\r\nFN:" + fn + "\r\nEMAIL:" + email + "\r\nEND:VCARD\r\n"
}

func vcalRaw(uid, summary string) string {
	return "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//test//EN\r\n" +
		"BEGIN:VEVENT\r\nUID:" + uid + "\r\nDTSTAMP:20260101T000000Z\r\nDTSTART:20260101T120000Z\r\nDTEND:20260101T130000Z\r\n" +
		"SUMMARY:" + summary + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
}

func seedCard(t *testing.T, m *memCardDAV, id, fn, email string) string {
	t.Helper()
	card, err := vcard.NewDecoder(bytes.NewReader([]byte(vcardRaw(fn, email)))).Decode()
	if err != nil {
		t.Fatalf("seed decode vcard: %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	p := bookPath + id + ".vcf"
	m.objs[p] = carddav.AddressObject{Path: p, ETag: strconv.Itoa(m.seq), Card: card}
	return p
}

func seedCal(t *testing.T, m *memCalDAV, id, uid, summary string) string {
	t.Helper()
	cal, err := ical.NewDecoder(bytes.NewReader([]byte(vcalRaw(uid, summary)))).Decode()
	if err != nil {
		t.Fatalf("seed decode ical: %v", err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.seq++
	p := calPath + id + ".ics"
	m.objs[p] = caldav.CalendarObject{Path: p, ETag: strconv.Itoa(m.seq), Data: cal}
	return p
}

// newCard builds a CardDAV backend pointed at a fresh, auth-protected mock.
func newCard(t *testing.T) (dav.Backend, *memCardDAV) {
	t.Helper()
	m := newMemCardDAV()
	url := startServer(t, basicAuth(testUser, testPass, m.handler()))
	b, err := dav.NewCardDAV(url, testUser, testPass, nil)
	if err != nil {
		t.Fatalf("NewCardDAV: %v", err)
	}
	return b, m
}

// newCal builds a CalDAV backend pointed at a fresh, auth-protected mock.
func newCal(t *testing.T) (dav.Backend, *memCalDAV) {
	t.Helper()
	m := newMemCalDAV()
	url := startServer(t, basicAuth(testUser, testPass, m.handler()))
	b, err := dav.NewCalDAV(url, testUser, testPass, nil)
	if err != nil {
		t.Fatalf("NewCalDAV: %v", err)
	}
	return b, m
}

// =====================================================================
// GOOD-DATA (blue) — these MUST pass.
// =====================================================================

// RFC 6352 §7.1.1 (addressbook-home-set) + §8.6 (addressbook-query): the
// client discovers the user's address books by traversing
// principal -> home-set -> collection.
func TestCardDAV_Collections_DiscoversAddressBook(t *testing.T) {
	b, _ := newCard(t)
	cols, err := b.Collections(context.Background())
	if err != nil {
		t.Fatalf("Collections: %v", err)
	}
	if len(cols) != 1 {
		t.Fatalf("want 1 address book, got %d: %+v", len(cols), cols)
	}
	if cols[0].Path != bookPath {
		t.Errorf("collection path = %q, want %q", cols[0].Path, bookPath)
	}
	if cols[0].Name != "Contacts" {
		t.Errorf("collection name = %q, want Contacts", cols[0].Name)
	}
}

// RFC 4791 §6.2.1 (calendar-home-set): same traversal for calendars, and the
// supported-calendar-component-set is surfaced (the client uses it to tell
// calendars from task lists).
func TestCalDAV_Collections_DiscoversCalendar(t *testing.T) {
	b, _ := newCal(t)
	cols, err := b.Collections(context.Background())
	if err != nil {
		t.Fatalf("Collections: %v", err)
	}
	if len(cols) != 1 {
		t.Fatalf("want 1 calendar, got %d: %+v", len(cols), cols)
	}
	if cols[0].Path != calPath {
		t.Errorf("calendar path = %q, want %q", cols[0].Path, calPath)
	}
	if !containsAll(cols[0].Components, "VEVENT", "VTODO") {
		t.Errorf("components = %v, want VEVENT+VTODO", cols[0].Components)
	}
}

// RFC 6352 §8.6: an addressbook-query with no address-data request yields
// href+etag (DAV:getetag, RFC 4918 §8.6) without bodies.
func TestCardDAV_List_ReturnsPathAndETag(t *testing.T) {
	b, m := newCard(t)
	p := seedCard(t, m, "c1", "Ada Lovelace", "ada@example.com")
	metas, err := b.List(context.Background(), bookPath)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(metas) != 1 {
		t.Fatalf("want 1 meta, got %d", len(metas))
	}
	if metas[0].Path != p {
		t.Errorf("meta path = %q, want %q", metas[0].Path, p)
	}
	if metas[0].ETag == "" {
		t.Error("meta ETag empty; RFC 4918 §8.6 / RFC 6352 §6.3.2.3 require an entity tag")
	}
}

// RFC 6352 §8.7 (addressbook-multiget): Fetch retrieves full vCard bodies for
// the named hrefs, and the bytes round-trip the seeded data.
func TestCardDAV_Fetch_ReturnsBody(t *testing.T) {
	b, m := newCard(t)
	p := seedCard(t, m, "c1", "Ada Lovelace", "ada@example.com")
	objs, err := b.Fetch(context.Background(), bookPath, []string{p})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(objs) != 1 {
		t.Fatalf("want 1 object, got %d", len(objs))
	}
	body := string(objs[0].Data)
	if !strings.Contains(body, "FN:Ada Lovelace") {
		t.Errorf("fetched body missing FN; got:\n%s", body)
	}
	if !strings.Contains(body, "ada@example.com") {
		t.Errorf("fetched body missing EMAIL; got:\n%s", body)
	}
	if objs[0].ETag == "" {
		t.Error("fetched object ETag empty")
	}
}

// Full CardDAV round-trip through the public client surface:
// Put -> List/Fetch -> Update (new ETag) -> Delete (gone).
func TestCardDAV_RoundTrip(t *testing.T) {
	ctx := context.Background()
	b, m := newCard(t)

	put, err := b.Put(ctx, bookPath, []byte(vcardRaw("Grace Hopper", "grace@example.com")))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if put.Path == "" || put.ETag == "" {
		t.Fatalf("Put returned empty path/etag: %+v", put)
	}
	if !strings.HasPrefix(put.Path, bookPath) || !strings.HasSuffix(put.Path, ".vcf") {
		t.Errorf("Put path %q not a .vcf under %q", put.Path, bookPath)
	}
	if _, ok := m.get(put.Path); !ok {
		t.Fatalf("server has no object at %q after Put", put.Path)
	}

	// Fetch reflects what we stored.
	got, err := b.Fetch(ctx, bookPath, []string{put.Path})
	if err != nil || len(got) != 1 {
		t.Fatalf("Fetch after Put: objs=%d err=%v", len(got), err)
	}
	if !strings.Contains(string(got[0].Data), "FN:Grace Hopper") {
		t.Errorf("round-tripped vCard lost FN:\n%s", got[0].Data)
	}

	// Update in place: RFC 6352 §6.3.2.3 — the PUT response carries a new
	// strong ETag; the client must surface it.
	upd, err := b.Update(ctx, put.Path, []byte(vcardRaw("Grace M. Hopper", "grace@example.com")))
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if upd.Path != put.Path {
		t.Errorf("Update changed path: %q -> %q", put.Path, upd.Path)
	}
	if upd.ETag == "" || upd.ETag == put.ETag {
		t.Errorf("Update ETag not advanced: put=%q upd=%q", put.ETag, upd.ETag)
	}
	stored, _ := m.get(put.Path)
	if fn := stored.Card.Value(vcard.FieldFormattedName); fn != "Grace M. Hopper" {
		t.Errorf("server FN after Update = %q, want Grace M. Hopper", fn)
	}

	// Delete: RFC 4918 §9.6 — the object is gone afterward.
	if err := b.Delete(ctx, put.Path); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := m.get(put.Path); ok {
		t.Errorf("object still present after Delete")
	}
}

// RFC 4791 §7.8 (calendar-query) + §7.9 (calendar-multiget): on a pre-seeded
// calendar, List yields href+etag and Fetch yields the VCALENDAR body — the
// read path, independent of the client's own Put.
func TestCalDAV_ListAndFetch_Seeded(t *testing.T) {
	b, m := newCal(t)
	p := seedCal(t, m, "e1", "uid-seed", "Standup")

	metas, err := b.List(context.Background(), calPath)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(metas) != 1 || metas[0].Path != p {
		t.Fatalf("List = %+v, want one meta at %q", metas, p)
	}
	if metas[0].ETag == "" {
		t.Error("List meta ETag empty; RFC 4918 §8.6 requires getetag")
	}

	objs, err := b.Fetch(context.Background(), calPath, []string{p})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if len(objs) != 1 {
		t.Fatalf("want 1 object, got %d", len(objs))
	}
	body := string(objs[0].Data)
	if !strings.Contains(body, "UID:uid-seed") || !strings.Contains(body, "SUMMARY:Standup") {
		t.Errorf("fetched VCALENDAR missing UID/SUMMARY:\n%s", body)
	}
}

// Full CalDAV round-trip through the public client surface.
func TestCalDAV_RoundTrip(t *testing.T) {
	ctx := context.Background()
	b, m := newCal(t)

	put, err := b.Put(ctx, calPath, []byte(vcalRaw("uid-1", "Launch")))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if put.Path == "" || put.ETag == "" {
		t.Fatalf("Put returned empty path/etag: %+v", put)
	}
	if !strings.HasPrefix(put.Path, calPath) || !strings.HasSuffix(put.Path, ".ics") {
		t.Errorf("Put path %q not a .ics under %q", put.Path, calPath)
	}

	// List then Fetch round-trips the VEVENT body.
	metas, err := b.List(ctx, calPath)
	if err != nil || len(metas) != 1 {
		t.Fatalf("List: metas=%d err=%v", len(metas), err)
	}
	got, err := b.Fetch(ctx, calPath, []string{put.Path})
	if err != nil || len(got) != 1 {
		t.Fatalf("Fetch: objs=%d err=%v", len(got), err)
	}
	body := string(got[0].Data)
	if !strings.Contains(body, "UID:uid-1") || !strings.Contains(body, "SUMMARY:Launch") {
		t.Errorf("round-tripped VCALENDAR lost UID/SUMMARY:\n%s", body)
	}

	// Update advances the ETag (RFC 4791 §5.3.2 PUT; RFC 4918 §8.6 ETag).
	upd, err := b.Update(ctx, put.Path, []byte(vcalRaw("uid-1", "Launch (rescheduled)")))
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if upd.ETag == "" || upd.ETag == put.ETag {
		t.Errorf("Update ETag not advanced: put=%q upd=%q", put.ETag, upd.ETag)
	}
	stored, _ := m.get(put.Path)
	if s := stored.Data.Children[0].Props.Get("SUMMARY"); s == nil || s.Value != "Launch (rescheduled)" {
		t.Errorf("server SUMMARY after Update = %v, want rescheduled", s)
	}

	if err := b.Delete(ctx, put.Path); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, ok := m.get(put.Path); ok {
		t.Errorf("object still present after Delete")
	}
}

// Fetch with no paths is a no-op shortcut in the client (it never hits the
// wire): contract is (nil, nil).
func TestFetch_EmptyPaths_NoOp(t *testing.T) {
	b, _ := newCard(t)
	objs, err := b.Fetch(context.Background(), bookPath, nil)
	if err != nil {
		t.Fatalf("Fetch(nil): %v", err)
	}
	if objs != nil {
		t.Errorf("Fetch(nil) = %v, want nil", objs)
	}
}

// =====================================================================
// SHIT-DATA / FAILURE (red) — these MUST fail closed: error, never panic.
// =====================================================================

// Fetch of a path the server reports 404 for. go-webdav surfaces the 404
// inside the multiget propstat. Assert the contract the code actually has:
// either an error, or simply no object returned — but never the seeded-or-
// fabricated data, and never a panic.
func TestCardDAV_Fetch_NonExistent(t *testing.T) {
	b, _ := newCard(t)
	objs, err := b.Fetch(context.Background(), bookPath, []string{bookPath + "ghost.vcf"})
	if err == nil && len(objs) != 0 {
		t.Errorf("Fetch of missing path returned %d objects with no error: %+v", len(objs), objs)
	}
}

// Delete of a non-existent object. The mock returns 404; the client must
// surface that as an error (RFC 4918 §9.6 DELETE on an unmapped URL).
func TestCardDAV_Delete_NonExistent(t *testing.T) {
	b, _ := newCard(t)
	err := b.Delete(context.Background(), bookPath+"ghost.vcf")
	if err == nil {
		t.Error("Delete of non-existent object returned nil error")
	}
}

func TestCalDAV_Delete_NonExistent(t *testing.T) {
	b, _ := newCal(t)
	err := b.Delete(context.Background(), calPath+"ghost.ics")
	if err == nil {
		t.Error("Delete of non-existent object returned nil error")
	}
}

// Wrong credentials -> 401 -> error on the first network operation. The DAV
// client constructors don't hit the wire, so the error must surface on use.
func TestCardDAV_WrongCredentials(t *testing.T) {
	m := newMemCardDAV()
	url := startServer(t, basicAuth(testUser, testPass, m.handler()))
	b, err := dav.NewCardDAV(url, testUser, "WRONG", nil)
	if err != nil {
		t.Fatalf("NewCardDAV (lazy ctor should not auth): %v", err)
	}
	if _, err := b.Collections(context.Background()); err == nil {
		t.Error("Collections with wrong password returned nil error")
	}
}

// Server returns 401/403/500 for every request -> Collections must error,
// never panic. RFC 4918 inherits HTTP status semantics.
func TestCardDAV_ServerErrors(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			url := startServer(t, statusFault(code))
			b, err := dav.NewCardDAV(url, testUser, testPass, nil)
			if err != nil {
				t.Fatalf("NewCardDAV: %v", err)
			}
			if _, err := b.Collections(context.Background()); err == nil {
				t.Errorf("Collections against %d returned nil error", code)
			}
		})
	}
}

func TestCalDAV_ServerErrors(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusInternalServerError} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			url := startServer(t, statusFault(code))
			b, err := dav.NewCalDAV(url, testUser, testPass, nil)
			if err != nil {
				t.Fatalf("NewCalDAV: %v", err)
			}
			if _, err := b.Collections(context.Background()); err == nil {
				t.Errorf("Collections against %d returned nil error", code)
			}
		})
	}
}

// Malformed / truncated 207 Multi-Status (RFC 4918 §11.1/§13) -> XML parse
// error, no panic. We drive this through List (a REPORT that parses the
// multistatus); the request path must be a valid collection so we reach the
// XML decode rather than short-circuiting.
func TestCardDAV_MalformedMultiStatus(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panic on malformed multistatus: %v", r)
		}
	}()
	url := startServer(t, truncatedMultiStatus())
	b, err := dav.NewCardDAV(url, testUser, testPass, nil)
	if err != nil {
		t.Fatalf("NewCardDAV: %v", err)
	}
	if _, err := b.List(context.Background(), bookPath); err == nil {
		t.Error("List against truncated multistatus returned nil error")
	}
}

func TestCalDAV_MalformedMultiStatus(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("panic on malformed multistatus: %v", r)
		}
	}()
	url := startServer(t, truncatedMultiStatus())
	b, err := dav.NewCalDAV(url, testUser, testPass, nil)
	if err != nil {
		t.Fatalf("NewCalDAV: %v", err)
	}
	if _, err := b.List(context.Background(), calPath); err == nil {
		t.Error("List against truncated multistatus returned nil error")
	}
}

// Put of a body that is not a valid vCard / iCalendar -> decode error before
// any network write. The client decodes locally (dav.go Put), so the store
// must stay empty.
func TestCardDAV_Put_MalformedBody(t *testing.T) {
	b, m := newCard(t)
	_, err := b.Put(context.Background(), bookPath, []byte("this is not a vcard"))
	if err == nil {
		t.Error("Put of garbage vCard returned nil error")
	}
	if n := len(m.all()); n != 0 {
		t.Errorf("server stored %d objects from a malformed Put", n)
	}
}

func TestCalDAV_Put_MalformedBody(t *testing.T) {
	b, m := newCal(t)
	_, err := b.Put(context.Background(), calPath, []byte("BEGIN:NOPE\r\nEND:NOPE\r\n"))
	if err == nil {
		t.Error("Put of garbage iCalendar returned nil error")
	}
	if n := len(m.all()); n != 0 {
		t.Errorf("server stored %d objects from a malformed Put", n)
	}
}

// helpers ----------------------------------------------------------------

func containsAll(haystack []string, needles ...string) bool {
	for _, n := range needles {
		found := false
		for _, h := range haystack {
			if h == n {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
