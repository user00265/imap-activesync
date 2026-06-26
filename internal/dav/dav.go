// Package dav provides the CardDAV and CalDAV client backends behind the
// Contacts and Calendar modules. Both protocols share one shape — discover
// collections, list href+etag objects, fetch/write them — so they implement a
// single Backend interface over raw serialized objects (vCard / iCalendar).
// Change detection is by ETag (the EAS layer diffs against stored state, the
// same way the Mail path diffs IMAP UIDs). Built on emersion/go-webdav.
package dav

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	"github.com/emersion/go-vcard"
	"github.com/emersion/go-webdav"
	"github.com/emersion/go-webdav/caldav"
	"github.com/emersion/go-webdav/carddav"
)

// ObjectMeta is an object's identity (href) and version (etag), used for cheap
// change detection without transferring the body.
type ObjectMeta struct {
	Path string
	ETag string
}

// Object is a DAV resource with its serialized vCard / iCalendar payload.
type Object struct {
	Path string
	ETag string
	Data []byte
}

// Collection is a DAV collection (an address book or a calendar).
type Collection struct {
	Path string
	Name string
	// Components is the CalDAV supported-calendar-component-set (e.g. VEVENT,
	// VTODO), used to tell calendars from task lists. Empty for CardDAV.
	Components []string
}

// Backend is a DAV object store, implemented by CardDAV and CalDAV.
type Backend interface {
	// Collections lists the address books / calendars available to the user.
	Collections(ctx context.Context) ([]Collection, error)
	// List returns the href+etag of every object in a collection.
	List(ctx context.Context, collection string) ([]ObjectMeta, error)
	// Fetch returns the full objects for the given hrefs.
	Fetch(ctx context.Context, collection string, paths []string) ([]Object, error)
	// Put creates an object in a collection and returns its href/etag.
	Put(ctx context.Context, collection string, data []byte) (*Object, error)
	// Update overwrites the object at href with data and returns its new etag.
	Update(ctx context.Context, path string, data []byte) (*Object, error)
	// Delete removes an object by href.
	Delete(ctx context.Context, path string) error
}

func httpClient(username, password string, tlsConfig *tls.Config) webdav.HTTPClient {
	base := &http.Client{
		Timeout:   30 * time.Second,
		Transport: &http.Transport{TLSClientConfig: tlsConfig},
	}
	return webdav.HTTPClientWithBasicAuth(base, username, password)
}

func genUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func joinPath(base, name string) string {
	return strings.TrimSuffix(base, "/") + "/" + name
}

// --- CardDAV -------------------------------------------------------------

type cardDAV struct{ c *carddav.Client }

// NewCardDAV builds a CardDAV backend for endpoint, authenticating as
// username/password.
func NewCardDAV(endpoint, username, password string, tlsConfig *tls.Config) (Backend, error) {
	c, err := carddav.NewClient(httpClient(username, password, tlsConfig), endpoint)
	if err != nil {
		return nil, fmt.Errorf("dav: carddav client: %w", err)
	}
	return &cardDAV{c: c}, nil
}

func (b *cardDAV) Collections(ctx context.Context) ([]Collection, error) {
	principal, err := b.c.FindCurrentUserPrincipal(ctx)
	if err != nil {
		return nil, fmt.Errorf("dav: principal: %w", err)
	}
	home, err := b.c.FindAddressBookHomeSet(ctx, principal)
	if err != nil {
		return nil, fmt.Errorf("dav: addressbook home set: %w", err)
	}
	books, err := b.c.FindAddressBooks(ctx, home)
	if err != nil {
		return nil, fmt.Errorf("dav: address books: %w", err)
	}
	out := make([]Collection, 0, len(books))
	for _, ab := range books {
		out = append(out, Collection{Path: ab.Path, Name: ab.Name})
	}
	return out, nil
}

func (b *cardDAV) List(ctx context.Context, collection string) ([]ObjectMeta, error) {
	// Empty data request → server returns etags without vCard bodies.
	objs, err := b.c.QueryAddressBook(ctx, collection, &carddav.AddressBookQuery{})
	if err != nil {
		return nil, fmt.Errorf("dav: carddav list: %w", err)
	}
	out := make([]ObjectMeta, 0, len(objs))
	for _, ao := range objs {
		out = append(out, ObjectMeta{Path: ao.Path, ETag: ao.ETag})
	}
	return out, nil
}

func (b *cardDAV) Fetch(ctx context.Context, collection string, paths []string) ([]Object, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	objs, err := b.c.MultiGetAddressBook(ctx, collection, &carddav.AddressBookMultiGet{
		Paths:       paths,
		DataRequest: carddav.AddressDataRequest{AllProp: true},
	})
	if err != nil {
		return nil, fmt.Errorf("dav: carddav multiget: %w", err)
	}
	out := make([]Object, 0, len(objs))
	for _, ao := range objs {
		data, err := encodeCard(ao.Card)
		if err != nil {
			return nil, err
		}
		out = append(out, Object{Path: ao.Path, ETag: ao.ETag, Data: data})
	}
	return out, nil
}

func (b *cardDAV) Put(ctx context.Context, collection string, data []byte) (*Object, error) {
	card, err := vcard.NewDecoder(bytes.NewReader(data)).Decode()
	if err != nil {
		return nil, fmt.Errorf("dav: decode vcard: %w", err)
	}
	path := joinPath(collection, genUID()+".vcf")
	ao, err := b.c.PutAddressObject(ctx, path, card)
	if err != nil {
		return nil, fmt.Errorf("dav: put card: %w", err)
	}
	out := &Object{Path: path, Data: data}
	if ao != nil {
		out.Path, out.ETag = ao.Path, ao.ETag
	}
	return out, nil
}

func (b *cardDAV) Update(ctx context.Context, path string, data []byte) (*Object, error) {
	card, err := vcard.NewDecoder(bytes.NewReader(data)).Decode()
	if err != nil {
		return nil, fmt.Errorf("dav: decode vcard: %w", err)
	}
	ao, err := b.c.PutAddressObject(ctx, path, card)
	if err != nil {
		return nil, fmt.Errorf("dav: update card: %w", err)
	}
	out := &Object{Path: path, Data: data}
	if ao != nil {
		out.Path, out.ETag = ao.Path, ao.ETag
	}
	return out, nil
}

func (b *cardDAV) Delete(ctx context.Context, path string) error {
	return b.c.RemoveAll(ctx, path)
}

func encodeCard(card vcard.Card) ([]byte, error) {
	var buf bytes.Buffer
	if err := vcard.NewEncoder(&buf).Encode(card); err != nil {
		return nil, fmt.Errorf("dav: encode vcard: %w", err)
	}
	return buf.Bytes(), nil
}

// --- CalDAV --------------------------------------------------------------

type calDAV struct{ c *caldav.Client }

// NewCalDAV builds a CalDAV backend for endpoint, authenticating as
// username/password.
func NewCalDAV(endpoint, username, password string, tlsConfig *tls.Config) (Backend, error) {
	c, err := caldav.NewClient(httpClient(username, password, tlsConfig), endpoint)
	if err != nil {
		return nil, fmt.Errorf("dav: caldav client: %w", err)
	}
	return &calDAV{c: c}, nil
}

func (b *calDAV) Collections(ctx context.Context) ([]Collection, error) {
	principal, err := b.c.FindCurrentUserPrincipal(ctx)
	if err != nil {
		return nil, fmt.Errorf("dav: principal: %w", err)
	}
	home, err := b.c.FindCalendarHomeSet(ctx, principal)
	if err != nil {
		return nil, fmt.Errorf("dav: calendar home set: %w", err)
	}
	cals, err := b.c.FindCalendars(ctx, home)
	if err != nil {
		return nil, fmt.Errorf("dav: calendars: %w", err)
	}
	out := make([]Collection, 0, len(cals))
	for _, cal := range cals {
		out = append(out, Collection{Path: cal.Path, Name: cal.Name, Components: cal.SupportedComponentSet})
	}
	return out, nil
}

// calendarFilter matches every object in a calendar (VCALENDAR container).
func calendarFilter() caldav.CompFilter { return caldav.CompFilter{Name: "VCALENDAR"} }

func (b *calDAV) List(ctx context.Context, collection string) ([]ObjectMeta, error) {
	objs, err := b.c.QueryCalendar(ctx, collection, &caldav.CalendarQuery{
		CompRequest: caldav.CalendarCompRequest{Name: "VCALENDAR"},
		CompFilter:  calendarFilter(),
	})
	if err != nil {
		return nil, fmt.Errorf("dav: caldav list: %w", err)
	}
	out := make([]ObjectMeta, 0, len(objs))
	for _, co := range objs {
		out = append(out, ObjectMeta{Path: co.Path, ETag: co.ETag})
	}
	return out, nil
}

func (b *calDAV) Fetch(ctx context.Context, collection string, paths []string) ([]Object, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	objs, err := b.c.MultiGetCalendar(ctx, collection, &caldav.CalendarMultiGet{
		Paths:       paths,
		CompRequest: caldav.CalendarCompRequest{Name: "VCALENDAR", AllProps: true, AllComps: true},
	})
	if err != nil {
		return nil, fmt.Errorf("dav: caldav multiget: %w", err)
	}
	out := make([]Object, 0, len(objs))
	for _, co := range objs {
		data, err := encodeCal(co.Data)
		if err != nil {
			return nil, err
		}
		out = append(out, Object{Path: co.Path, ETag: co.ETag, Data: data})
	}
	return out, nil
}

func (b *calDAV) Put(ctx context.Context, collection string, data []byte) (*Object, error) {
	cal, err := ical.NewDecoder(bytes.NewReader(data)).Decode()
	if err != nil {
		return nil, fmt.Errorf("dav: decode icalendar: %w", err)
	}
	path := joinPath(collection, genUID()+".ics")
	co, err := b.c.PutCalendarObject(ctx, path, cal)
	if err != nil {
		return nil, fmt.Errorf("dav: put calendar object: %w", err)
	}
	out := &Object{Path: path, Data: data}
	if co != nil {
		out.Path, out.ETag = co.Path, co.ETag
	}
	return out, nil
}

func (b *calDAV) Update(ctx context.Context, path string, data []byte) (*Object, error) {
	cal, err := ical.NewDecoder(bytes.NewReader(data)).Decode()
	if err != nil {
		return nil, fmt.Errorf("dav: decode icalendar: %w", err)
	}
	co, err := b.c.PutCalendarObject(ctx, path, cal)
	if err != nil {
		return nil, fmt.Errorf("dav: update calendar object: %w", err)
	}
	out := &Object{Path: path, Data: data}
	if co != nil {
		out.Path, out.ETag = co.Path, co.ETag
	}
	return out, nil
}

func (b *calDAV) Delete(ctx context.Context, path string) error {
	return b.c.RemoveAll(ctx, path)
}

func encodeCal(cal *ical.Calendar) ([]byte, error) {
	var buf bytes.Buffer
	if err := ical.NewEncoder(&buf).Encode(cal); err != nil {
		return nil, fmt.Errorf("dav: encode icalendar: %w", err)
	}
	return buf.Bytes(), nil
}
