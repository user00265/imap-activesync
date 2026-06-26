package eas

import (
	"mime"
	"strconv"
	"strings"
	"time"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/store"
)

// itemClass selects how a collection's items are rendered. The class is derived
// from the folder type, so Mail and Notes folders sync with the right schema
// over the same engine.
type itemClass int

const (
	classEmail itemClass = iota
	classNotes
	classContacts
	classCalendar
	classTasks
)

// noteMessageClass is the IPM type for a note ([MS-ASNOTE] 2.2.2.5).
const noteMessageClass = "IPM.StickyNote"

// collectionClass returns the EAS item class for a collection, from its folder
// type in the stored hierarchy.
func (s *Server) collectionClass(ref store.AccountRef, collID string) itemClass {
	fh, ok, err := s.store.GetFolderHierarchy(ref)
	if err != nil || !ok {
		return classEmail
	}
	for _, f := range fh.Folders {
		if f.ServerID == collID {
			switch f.Type {
			case folderTypeNotes:
				return classNotes
			case folderTypeContacts:
				return classContacts
			case folderTypeCalendar:
				return classCalendar
			case folderTypeTasks:
				return classTasks
			default:
				return classEmail
			}
		}
	}
	return classEmail
}

// renderItemData renders a fetched message as the appropriate EAS item class.
func renderItemData(class itemClass, m fetchedEmail, collID string, pref bodyPref) *wbxml.Element {
	if class == classNotes {
		return renderNoteData(m, pref)
	}
	return renderEmailData(m, collID, pref)
}

// renderNoteData renders a message as a Notes-class item ([MS-ASNOTE]): the
// subject, body, message class, and last-modified date. (Categories map to IMAP
// keywords later; omitted for now.)
func renderNoteData(m fetchedEmail, pref bodyPref) *wbxml.Element {
	data := wbxml.Node(wbxml.TagAirSyncApplicationData)
	appendNoteProperties(data, m, pref)
	return data
}

// appendNoteProperties appends the Notes-class fields to a container (Sync
// ApplicationData or Search Properties).
func appendNoteProperties(data *wbxml.Element, m fetchedEmail, pref bodyPref) {
	// Notes bodies are plain/HTML/RTF, never MIME.
	if pref.typ == 0 || pref.typ == bodyTypeMIME {
		pref.typ = bodyTypePlain
	}

	subject := ""
	if m.envelope != nil {
		subject = sanitizeText(m.envelope.Subject)
	}
	data.Append(wbxml.Text(wbxml.TagNotesSubject, subject))
	data.Append(wbxml.Text(wbxml.TagNotesMessageClass, noteMessageClass))
	// [MS-ASNOTE] 2.2.2.4: LastModifiedDate is a Compact DateTime ([MS-ASDTYPE] 2.7.2).
	data.Append(wbxml.Text(wbxml.TagNotesLastModifiedDate, m.internalDate.UTC().Format(easCompactLayout)))

	typ, content, truncated, est := renderBody(m.raw, pref)
	body := wbxml.Node(wbxml.TagAirSyncBaseBody,
		wbxml.Text(wbxml.TagAirSyncBaseType, strconv.Itoa(typ)),
		wbxml.Text(wbxml.TagAirSyncBaseEstimatedDataSize, strconv.Itoa(est)),
	)
	if truncated {
		body.Append(wbxml.Text(wbxml.TagAirSyncBaseTruncated, "1"))
	}
	body.Append(wbxml.Text(wbxml.TagAirSyncBaseData, content))
	data.Append(body)
}

// appendNote builds a note message from a client Add's ApplicationData and
// APPENDs it to the Notes mailbox, returning the new UID (the IMAP server
// stores and indexes it; we just translate).
func appendNote(cl *imapclient.Client, mailbox string, ad *wbxml.Element) (goimap.UID, error) {
	subject := ad.ChildText(wbxml.TagNotesSubject)
	body := ""
	if b := ad.Child(wbxml.TagAirSyncBaseBody); b != nil {
		body = b.ChildText(wbxml.TagAirSyncBaseData)
	}
	msg := buildNoteMessage(subject, body)

	ac := cl.Append(mailbox, int64(len(msg)), nil)
	if _, err := ac.Write(msg); err != nil {
		return 0, err
	}
	if err := ac.Close(); err != nil {
		return 0, err
	}
	data, err := ac.Wait()
	if err != nil {
		return 0, err
	}
	if data != nil {
		return data.UID, nil
	}
	return 0, nil
}

// buildNoteMessage renders a note as a minimal RFC 5322 text/plain message.
func buildNoteMessage(subject, body string) []byte {
	var b strings.Builder
	b.WriteString("Subject: " + encodeHeader(subject) + "\r\n")
	b.WriteString("Date: " + time.Now().UTC().Format(time.RFC1123Z) + "\r\n")
	// Interop hint used by Apple Notes-over-IMAP.
	b.WriteString("X-Uniform-Type-Identifier: com.apple.mail-note\r\n")
	b.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	b.WriteString("\r\n")
	b.WriteString(body)
	return []byte(b.String())
}

// encodeHeader strips CR/LF (header-injection guard) and RFC 2047-encodes
// non-ASCII subjects.
func encodeHeader(s string) string {
	s = strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
	return mime.QEncoding.Encode("utf-8", strings.TrimSpace(s))
}
