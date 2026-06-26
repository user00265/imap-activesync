package eas

import (
	"bytes"
	"context"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/emersion/go-ical"
	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message"

	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/store"
)

// MeetingResponse Result status values ([MS-ASCMD] 2.2.3.177.9).
const (
	mrStatusSuccess = 1
	mrStatusInvalid = 2
	mrStatusMailbox = 3
	mrStatusServer  = 4
)

// handleMeetingResponse implements the MeetingResponse command ([MS-ASCMD]
// 2.2.1.11): the device accepts/tentatively-accepts/declines a meeting. We set
// the user's own ATTENDEE PARTSTAT on the CalDAV calendar item and, when the
// request was raised from a mail invite, consume that invite. The CalDAV server's
// own scheduling delivers any organizer notification — we don't send iTIP REPLY
// mail ourselves.
func (s *Server) handleMeetingResponse(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagMeetingResponseMeetingResponse {
		return wbxml.Node(wbxml.TagMeetingResponseMeetingResponse,
			mrResult("", mrStatusInvalid, "")), nil
	}
	resp := wbxml.Node(wbxml.TagMeetingResponseMeetingResponse)
	for _, rq := range root.ChildrenWith(wbxml.TagMeetingResponseRequest) {
		resp.Append(s.meetingResponseOne(ctx, req, rq))
	}
	return resp, nil
}

func (s *Server) meetingResponseOne(ctx context.Context, req *Request, rq *wbxml.Element) *wbxml.Element {
	collID := rq.ChildText(wbxml.TagMeetingResponseCollectionId)
	requestID := rq.ChildText(wbxml.TagMeetingResponseRequestId)
	partstat, ok := partStatFromUserResponse(rq.ChildText(wbxml.TagMeetingResponseUserResponse))
	if !ok || collID == "" || requestID == "" {
		return mrResult(requestID, mrStatusInvalid, "")
	}
	if !s.calendarEnabled(req) {
		req.Log.Notice("meetingresponse: calendar module disabled; cannot record response")
		return mrResult(requestID, mrStatusServer, "")
	}

	// InstanceId targets a single occurrence of a recurring meeting; absent, the
	// response applies to the whole series.
	inst := instanceSpec{partstat: partstat}
	if t, ok := parseCompact(rq.ChildText(wbxml.TagMeetingResponseInstanceId)); ok {
		inst.time, inst.set = t, true
	}

	var calID string
	var status int
	if s.collectionClass(req.Account.Ref, collID) == classCalendar {
		calID, status = s.respondCalendarItem(ctx, req, collID, requestID, inst)
	} else {
		calID, status = s.respondMailInvite(ctx, req, collID, requestID, inst)
	}
	return mrResult(requestID, status, calID)
}

// instanceSpec carries a meeting response: the target PARTSTAT and, when set, the
// single occurrence (its original start) the response applies to.
type instanceSpec struct {
	partstat string
	time     time.Time
	set      bool
}

func (in instanceSpec) declined() bool { return in.partstat == "DECLINED" }

// respondCalendarItem responds to a meeting referenced directly by its calendar
// ServerId. Declining the whole series removes the item; any other response (or a
// single-instance decline) edits the object in place.
func (s *Server) respondCalendarItem(ctx context.Context, req *Request, collID, requestID string, inst instanceSpec) (string, int) {
	backend, err := s.calendarBackend(req)
	if err != nil {
		req.Log.Error("meetingresponse: calendar backend unavailable", "err", err)
		return "", mrStatusServer
	}
	it, ok, err := s.store.GetItem(req.Account.Ref, collID, requestID)
	if err != nil {
		req.Log.Error("meetingresponse: reading stored item failed", "request", requestID, "err", err)
		return "", mrStatusServer
	}
	if !ok || it.Href == "" {
		return "", mrStatusInvalid
	}
	mailbox, _ := s.mailboxForCollection(req.Account.Ref, collID)

	if inst.declined() && !inst.set {
		if err := backend.Delete(ctx, it.Href); err != nil {
			req.Log.Error("meetingresponse: declining (delete) calendar item failed", "href", it.Href, "err", err)
			return "", mrStatusServer
		}
		if derr := s.store.DeleteItem(req.Account.Ref, collID, requestID); derr != nil {
			req.Log.Warn("meetingresponse: clearing declined item state failed", "err", derr)
		}
		return "", mrStatusSuccess
	}

	objs, err := backend.Fetch(ctx, mailbox, []string{it.Href})
	if err != nil || len(objs) == 0 {
		req.Log.Error("meetingresponse: fetching calendar item failed", "href", it.Href, "objs", len(objs), "err", err)
		return "", mrStatusServer
	}
	data, err := applyMeetingResponse(objs[0].Data, req.Account.Ref.Account, inst)
	if err != nil {
		req.Log.Error("meetingresponse: applying response to iCalendar failed", "err", err)
		return "", mrStatusServer
	}
	obj, err := backend.Update(ctx, it.Href, data)
	if err != nil {
		req.Log.Error("meetingresponse: updating calendar item failed", "href", it.Href, "err", err)
		return "", mrStatusServer
	}
	it.ETag = obj.ETag
	if perr := s.store.PutItem(req.Account.Ref, collID, it); perr != nil {
		req.Log.Warn("meetingresponse: persisting item state failed", "err", perr)
	}
	if inst.declined() {
		return "", mrStatusSuccess // declined occurrence carries no CalendarId
	}
	return requestID, mrStatusSuccess
}

// respondMailInvite responds to a meeting raised from a mail invite: pull the
// iCalendar out of the message, locate the matching calendar item by UID, update
// PARTSTAT (or remove it on decline), then move the invite to Deleted Items.
func (s *Server) respondMailInvite(ctx context.Context, req *Request, collID, requestID string, inst instanceSpec) (string, int) {
	mailbox, ok := s.mailboxForCollection(req.Account.Ref, collID)
	if !ok {
		return "", mrStatusInvalid
	}
	uid := uidFromServerID(requestID)
	if uid == 0 {
		return "", mrStatusInvalid
	}
	emails, err := s.fetchEmails(ctx, req, mailbox, []goimap.UID{uid}, 0)
	if err != nil {
		req.Log.Error("meetingresponse: fetching invite message failed", "mailbox", mailbox, "uid", uid, "err", err)
		return "", mrStatusMailbox
	}
	em, ok := emails[uid]
	if !ok {
		return "", mrStatusInvalid
	}
	icsUID := icalUID(extractICalendar(em.raw))
	if icsUID == "" {
		return "", mrStatusInvalid
	}

	calID, status := s.applyResponseByUID(ctx, req, icsUID, inst)

	// Consume the invite: move it to Deleted Items (best effort).
	trash := s.deletedMailbox(req.Account.Ref)
	if e := req.Account.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		if _, e := cl.Select(mailbox, nil).Wait(); e != nil {
			return e
		}
		return deleteMessage(cl, uid, mailbox, trash, true)
	}); e != nil {
		req.Log.Debug("meetingresponse: consume invite failed", "uid", uid, "err", e)
	}
	_ = s.store.DeleteItem(req.Account.Ref, collID, requestID)

	return calID, status
}

// applyResponseByUID finds the calendar object with the given iCalendar UID
// across the user's calendars and applies the response.
func (s *Server) applyResponseByUID(ctx context.Context, req *Request, uid string, inst instanceSpec) (string, int) {
	backend, err := s.calendarBackend(req)
	if err != nil {
		req.Log.Error("meetingresponse: calendar backend unavailable", "err", err)
		return "", mrStatusServer
	}
	fh, ok, err := s.store.GetFolderHierarchy(req.Account.Ref)
	if err != nil || !ok {
		req.Log.Error("meetingresponse: reading folder hierarchy failed", "has", ok, "err", err)
		return "", mrStatusServer
	}
	for _, f := range fh.Folders {
		if f.Type != folderTypeCalendar {
			continue
		}
		metas, err := backend.List(ctx, f.Mailbox)
		if err != nil {
			continue
		}
		hrefs := make([]string, 0, len(metas))
		for _, m := range metas {
			hrefs = append(hrefs, m.Path)
		}
		objs, err := backend.Fetch(ctx, f.Mailbox, hrefs)
		if err != nil {
			continue
		}
		for _, o := range objs {
			if icalUID(o.Data) != uid {
				continue
			}
			sid := davServerID(f.ServerID, o.Path)
			if inst.declined() && !inst.set {
				if err := backend.Delete(ctx, o.Path); err != nil {
					req.Log.Error("meetingresponse: declining (delete) calendar item failed", "href", o.Path, "err", err)
					return "", mrStatusServer
				}
				if derr := s.store.DeleteItem(req.Account.Ref, f.ServerID, sid); derr != nil {
					req.Log.Warn("meetingresponse: clearing declined item state failed", "err", derr)
				}
				return "", mrStatusSuccess
			}
			data, err := applyMeetingResponse(o.Data, req.Account.Ref.Account, inst)
			if err != nil {
				req.Log.Error("meetingresponse: applying response to iCalendar failed", "href", o.Path, "err", err)
				return "", mrStatusServer
			}
			obj, err := backend.Update(ctx, o.Path, data)
			if err != nil {
				req.Log.Error("meetingresponse: updating calendar item failed", "href", o.Path, "err", err)
				return "", mrStatusServer
			}
			etag := o.ETag
			if obj != nil {
				etag = obj.ETag
			}
			if perr := s.store.PutItem(req.Account.Ref, f.ServerID, store.Item{ServerID: sid, Href: o.Path, ETag: etag}); perr != nil {
				req.Log.Warn("meetingresponse: persisting item state failed", "err", perr)
			}
			if inst.declined() {
				return "", mrStatusSuccess
			}
			return sid, mrStatusSuccess
		}
	}
	// No matching calendar item: the response still "succeeds" (the invite is
	// consumed); there is just no calendar item to reference.
	return "", mrStatusSuccess
}

// applyMeetingResponse records the user's PARTSTAT on a calendar object. Without
// an InstanceId it updates every VEVENT (master + overrides). With one it targets
// a single occurrence: accept/tentative create or update that occurrence's
// override VEVENT; decline drops the occurrence via an EXDATE on the master.
func applyMeetingResponse(data []byte, email string, inst instanceSpec) ([]byte, error) {
	cal, err := ical.NewDecoder(bytes.NewReader(data)).Decode()
	if err != nil {
		return nil, err
	}
	master := masterEvent(cal)
	if master == nil {
		return data, nil
	}
	switch {
	case !inst.set:
		for i := range cal.Children {
			if cal.Children[i].Name == ical.CompEvent {
				applyPartStat(cal.Children[i], email, inst.partstat)
			}
		}
	case inst.declined():
		addExdate(master, inst.time)
	default:
		applyInstancePartStat(cal, master, inst.time, email, inst.partstat)
	}
	return encodeICal(cal)
}

// addExdate drops a single occurrence from the recurring master (deduplicated).
func addExdate(master *ical.Event, instance time.Time) {
	for _, t := range exceptionDates(master) {
		if t.Equal(instance) {
			return
		}
	}
	p := ical.NewProp(ical.PropExceptionDates)
	setPropDate(p, instance, isAllDay(master))
	master.Props.Add(p)
}

// applyInstancePartStat sets the user's PARTSTAT on one occurrence, creating its
// override VEVENT (cloned from the master) when none exists yet.
func applyInstancePartStat(cal *ical.Calendar, master *ical.Event, instance time.Time, email, partstat string) {
	uid := icalText(master, ical.PropUID)
	events := cal.Events()
	for i := range events {
		ov := &events[i]
		if ov.Props.Get(ical.PropRecurrenceID) == nil {
			continue
		}
		if uid != "" && icalText(ov, ical.PropUID) != uid {
			continue
		}
		if rid, ok := propTime(ov.Component, ical.PropRecurrenceID); ok && rid.Equal(instance) {
			applyPartStat(ov.Component, email, partstat)
			return
		}
	}
	ov := cloneEventForInstance(master, instance)
	applyPartStat(ov.Component, email, partstat)
	cal.Children = append(cal.Children, ov.Component)
}

// cloneEventForInstance builds an override VEVENT for one occurrence: a deep copy
// of the master's properties (minus the series-only ones) with this occurrence's
// RECURRENCE-ID and shifted start/end.
func cloneEventForInstance(master *ical.Event, instance time.Time) *ical.Event {
	allDay := isAllDay(master)
	ov := ical.NewEvent()
	for name, props := range master.Props {
		switch name {
		case ical.PropRecurrenceRule, ical.PropExceptionDates, ical.PropRecurrenceDates,
			ical.PropRecurrenceID, ical.PropDateTimeStart, ical.PropDateTimeEnd, ical.PropDateTimeStamp:
			continue
		}
		cp := make([]ical.Prop, len(props))
		for i, p := range props {
			cp[i] = clonePropDeep(p)
		}
		ov.Props[name] = cp
	}
	start, _ := master.DateTimeStart(time.UTC)
	dur := eventEnd(master, start.UTC(), allDay).Sub(start.UTC())
	setRecurrenceID(ov, instance, allDay)
	if allDay {
		ov.Props.SetDate(ical.PropDateTimeStart, instance)
		ov.Props.SetDate(ical.PropDateTimeEnd, instance.Add(dur))
	} else {
		ov.Props.SetDateTime(ical.PropDateTimeStart, instance.UTC())
		ov.Props.SetDateTime(ical.PropDateTimeEnd, instance.Add(dur).UTC())
	}
	ov.Props.SetDateTime(ical.PropDateTimeStamp, time.Now().UTC())
	return ov
}

func clonePropDeep(p ical.Prop) ical.Prop {
	np := p
	if p.Params != nil {
		np.Params = make(ical.Params, len(p.Params))
		for k, v := range p.Params {
			cv := make([]string, len(v))
			copy(cv, v)
			np.Params[k] = cv
		}
	}
	return np
}

func applyPartStat(c *ical.Component, email, partstat string) {
	for i := range c.Props[ical.PropAttendee] {
		a := &c.Props[ical.PropAttendee][i]
		if strings.EqualFold(mailAddr(a.Value), email) {
			a.Params.Set(ical.ParamParticipationStatus, partstat)
			return
		}
	}
	// No matching attendee line: add one carrying the response.
	p := ical.NewProp(ical.PropAttendee)
	p.Value = "mailto:" + email
	p.Params.Set(ical.ParamParticipationStatus, partstat)
	c.Props.Add(p)
}

// icalUID returns the master VEVENT's UID from raw iCalendar bytes, or "".
func icalUID(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	cal, err := ical.NewDecoder(bytes.NewReader(data)).Decode()
	if err != nil {
		return ""
	}
	if ev := masterEvent(cal); ev != nil {
		return icalText(ev, ical.PropUID)
	}
	return ""
}

// extractICalendar pulls the first text/calendar part out of a raw MIME message.
func extractICalendar(raw []byte) []byte {
	if len(raw) == 0 {
		return nil
	}
	ent, err := message.Read(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	return walkForCalendar(ent)
}

func walkForCalendar(ent *message.Entity) []byte {
	if mr := ent.MultipartReader(); mr != nil {
		for {
			part, err := mr.NextPart()
			if err != nil {
				return nil
			}
			if data := walkForCalendar(part); data != nil {
				return data
			}
		}
	}
	mediaType, _, _ := ent.Header.ContentType()
	if strings.EqualFold(mediaType, "text/calendar") || strings.EqualFold(mediaType, "application/ics") {
		data, err := io.ReadAll(ent.Body)
		if err != nil {
			return nil
		}
		return data
	}
	return nil
}

// partStatFromUserResponse maps the EAS UserResponse to an iCalendar PARTSTAT
// (1 accept, 2 tentative, 3 decline).
func partStatFromUserResponse(v string) (string, bool) {
	switch v {
	case "1":
		return "ACCEPTED", true
	case "2":
		return "TENTATIVE", true
	case "3":
		return "DECLINED", true
	default:
		return "", false
	}
}

func mrResult(requestID string, status int, calID string) *wbxml.Element {
	r := wbxml.Node(wbxml.TagMeetingResponseResult,
		wbxml.Text(wbxml.TagMeetingResponseRequestId, requestID),
		wbxml.Text(wbxml.TagMeetingResponseStatus, strconv.Itoa(status)),
	)
	if calID != "" {
		r.Append(wbxml.Text(wbxml.TagMeetingResponseCalendarId, calID))
	}
	return r
}
