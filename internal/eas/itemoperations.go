package eas

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime/quotedprintable"
	"strconv"
	"strings"

	goimap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"imap-activesync/internal/eas/wbxml"
)

// ItemOperations status values ([MS-ASCMD] 2.2.3.177.8).
const (
	ioStatusSuccess  = 1
	ioStatusProtocol = 2 // malformed / unsupported request
	ioStatusServer   = 3 // server error / not found
)

// handleItemOperations serves ItemOperations ([MS-ASCMD] 2.2.1.10). The first
// pass implements attachment Fetch by FileReference: it decodes the
// "collId:uid:partPath" reference, fetches that MIME part, decodes its transfer
// encoding, and returns it base64-encoded.
func (s *Server) handleItemOperations(ctx context.Context, req *Request) (*wbxml.Element, error) {
	root := req.Root
	if root == nil || root.Tag != wbxml.TagItemOperationsItemOperations {
		return ioGlobalStatus(ioStatusProtocol), nil
	}
	responses := wbxml.Node(wbxml.TagItemOperationsResponse)
	for _, child := range root.Children {
		switch child.Tag {
		case wbxml.TagItemOperationsFetch:
			responses.Append(s.itemOpFetch(ctx, req, child))
		case wbxml.TagItemOperationsEmptyFolderContents:
			responses.Append(s.itemOpEmptyFolder(ctx, req, child))
		}
	}
	out := wbxml.Node(wbxml.TagItemOperationsItemOperations,
		wbxml.Text(wbxml.TagItemOperationsStatus, strconv.Itoa(ioStatusSuccess)),
	)
	if len(responses.Children) > 0 {
		out.Append(responses)
	}
	return out, nil
}

func (s *Server) itemOpFetch(ctx context.Context, req *Request, fetch *wbxml.Element) *wbxml.Element {
	fileRef := fetch.ChildText(wbxml.TagAirSyncBaseFileReference)
	if fileRef == "" {
		// No FileReference → full-item fetch by CollectionId + ServerId.
		return s.itemOpFetchItem(ctx, req, fetch)
	}
	collID, uid, part, ok := parseFileReference(fileRef)
	if !ok {
		return ioFetchError(fileRef, ioStatusProtocol)
	}
	mailbox, ok := s.mailboxForCollection(req.Account.Ref, collID)
	if !ok {
		return ioFetchError(fileRef, ioStatusProtocol)
	}

	contentType, data, err := s.fetchAttachment(ctx, req, mailbox, uid, part)
	if err != nil {
		req.Log.Error("itemoperations: attachment fetch failed", "file_ref", fileRef, "err", err)
		return ioFetchError(fileRef, ioStatusServer)
	}

	return wbxml.Node(wbxml.TagItemOperationsFetch,
		wbxml.Text(wbxml.TagItemOperationsStatus, strconv.Itoa(ioStatusSuccess)),
		wbxml.Text(wbxml.TagAirSyncBaseFileReference, fileRef),
		wbxml.Node(wbxml.TagItemOperationsProperties,
			wbxml.Text(wbxml.TagAirSyncBaseContentType, contentType),
			wbxml.Text(wbxml.TagItemOperationsData, base64.StdEncoding.EncodeToString(data)),
		),
	)
}

// itemOpFetchItem implements a full-item Fetch (Store=Mailbox, CollectionId +
// ServerId, or a Search-result LongId) — the ItemOperations analogue of a Sync
// Fetch, returning the whole message's properties ([MS-ASCMD] 2.2.1.10).
// A LongId returned by Search has the form "collectionId:uid", matching the
// serverID() format, so we split on ":" to recover both halves.
func (s *Server) itemOpFetchItem(ctx context.Context, req *Request, fetch *wbxml.Element) *wbxml.Element {
	collID := fetch.ChildText(wbxml.TagAirSyncCollectionId)
	serverID := fetch.ChildText(wbxml.TagAirSyncServerId)
	var longID string
	if collID == "" || serverID == "" {
		// Fall back to LongId ([MS-ASCMD] 2.2.3.98.1): "collectionId:uid".
		longID = fetch.ChildText(wbxml.TagSearchLongId)
		if longID == "" {
			return ioFetchItemError(collID, serverID, "", ioStatusProtocol)
		}
		idx := strings.IndexByte(longID, ':')
		if idx <= 0 {
			return ioFetchItemError("", "", longID, ioStatusProtocol)
		}
		collID = longID[:idx]
		serverID = longID
	}
	mailbox, ok := s.mailboxForCollection(req.Account.Ref, collID)
	if !ok {
		req.Log.Debug("itemoperations: fetch for unknown collection", "collection", collID, "server_id", serverID)
		return ioFetchItemError(collID, serverID, longID, ioStatusServer)
	}
	uid := uidFromServerID(serverID)
	if uid == 0 {
		return ioFetchItemError(collID, serverID, longID, ioStatusProtocol)
	}

	// Parse optional byte-range ([MS-ASCMD] 2.2.3.141) and body preference
	// before fetching so both can inform the IMAP partial-fetch size.
	rangeStart, rangeEnd, hasRange := itemOpParseRange(fetch)
	pref := itemOpBodyPref(fetch)
	maxBody := 0
	if hasRange && rangeStart == 0 {
		maxBody = rangeEnd + 1
		if pref.truncation == 0 {
			pref.truncation = rangeEnd + 1
		}
	}

	emails, err := s.fetchEmails(ctx, req, mailbox, []goimap.UID{uid}, maxBody)
	if err != nil {
		req.Log.Error("itemoperations: item fetch failed", "server_id", serverID, "err", err)
		return ioFetchItemError(collID, serverID, longID, ioStatusServer)
	}
	em, ok := emails[uid]
	if !ok {
		req.Log.Debug("itemoperations: fetched item not present on backend", "server_id", serverID)
		return ioFetchItemError(collID, serverID, longID, ioStatusServer)
	}
	props := wbxml.Node(wbxml.TagItemOperationsProperties)
	appendEmailProperties(props, em, collID, pref)
	// Echo the served Range ([MS-ASCMD] 2.2.3.141) so the client knows the
	// actual byte span returned. Compute from the rendered Body Data length
	// rather than the requested end to handle messages smaller than the range.
	if hasRange {
		actualEnd := rangeEnd
		if bodyEl := props.Child(wbxml.TagAirSyncBaseBody); bodyEl != nil {
			if data := bodyEl.ChildText(wbxml.TagAirSyncBaseData); len(data) > 0 {
				actualEnd = rangeStart + len(data) - 1
			}
		}
		props.Append(wbxml.Text(wbxml.TagItemOperationsRange,
			fmt.Sprintf("%d-%d", rangeStart, actualEnd)))
	}
	if longID != "" {
		// [MS-ASCMD] 4.10.3.4: a LongId fetch response echoes search:LongId and
		// airsync:Class rather than CollectionId + ServerId.
		className := "Email"
		if s.collectionClass(req.Account.Ref, collID) == classNotes {
			className = "Notes"
		}
		return wbxml.Node(wbxml.TagItemOperationsFetch,
			wbxml.Text(wbxml.TagItemOperationsStatus, strconv.Itoa(ioStatusSuccess)),
			wbxml.Text(wbxml.TagSearchLongId, longID),
			wbxml.Text(wbxml.TagAirSyncClass, className),
			props,
		)
	}
	return wbxml.Node(wbxml.TagItemOperationsFetch,
		wbxml.Text(wbxml.TagItemOperationsStatus, strconv.Itoa(ioStatusSuccess)),
		wbxml.Text(wbxml.TagAirSyncCollectionId, collID),
		wbxml.Text(wbxml.TagAirSyncServerId, serverID),
		props,
	)
}

// itemOpBodyPref reads a BodyPreference from an ItemOperations Fetch's Options
// (itemoperations namespace, not the airsync Options that Sync uses).
func itemOpBodyPref(fetch *wbxml.Element) bodyPref {
	opts := fetch.Child(wbxml.TagItemOperationsOptions)
	if opts == nil {
		return bodyPref{}
	}
	bp := opts.Child(wbxml.TagAirSyncBaseBodyPreference)
	if bp == nil {
		return bodyPref{}
	}
	typ, _ := strconv.Atoi(bp.ChildText(wbxml.TagAirSyncBaseType))
	tr, _ := strconv.Atoi(bp.ChildText(wbxml.TagAirSyncBaseTruncationSize))
	return bodyPref{typ: typ, truncation: tr}
}

// itemOpParseRange reads a "start-end" byte-range from ItemOperations Fetch
// Options ([MS-ASCMD] 2.2.3.141). Returns (-1, -1, false) when absent or malformed.
func itemOpParseRange(fetch *wbxml.Element) (start, end int, ok bool) {
	opts := fetch.Child(wbxml.TagItemOperationsOptions)
	if opts == nil {
		return -1, -1, false
	}
	raw := opts.ChildText(wbxml.TagItemOperationsRange)
	if raw == "" {
		return -1, -1, false
	}
	idx := strings.IndexByte(raw, '-')
	if idx < 0 {
		return -1, -1, false
	}
	s, err1 := strconv.Atoi(raw[:idx])
	e, err2 := strconv.Atoi(raw[idx+1:])
	if err1 != nil || err2 != nil || s < 0 || e < s {
		return -1, -1, false
	}
	return s, e, true
}

func ioFetchItemError(collID, serverID, longID string, status int) *wbxml.Element {
	f := wbxml.Node(wbxml.TagItemOperationsFetch,
		wbxml.Text(wbxml.TagItemOperationsStatus, strconv.Itoa(status)),
	)
	if longID != "" {
		f.Append(wbxml.Text(wbxml.TagSearchLongId, longID))
		return f
	}
	if collID != "" {
		f.Append(wbxml.Text(wbxml.TagAirSyncCollectionId, collID))
	}
	if serverID != "" {
		f.Append(wbxml.Text(wbxml.TagAirSyncServerId, serverID))
	}
	return f
}

// itemOpEmptyFolder implements EmptyFolderContents ([MS-ASCMD] 2.2.1.10): it
// permanently removes every message in the referenced folder (marking them
// \Deleted, then expunging). DeleteSubFolders is not supported — a request that
// asks for it is rejected (Status 2) rather than silently under-performed, and a
// folder that cannot be resolved is a server miss (Status 3). Returning Status 1
// without deleting (the prior behavior) would be a false success.
func (s *Server) itemOpEmptyFolder(ctx context.Context, req *Request, ef *wbxml.Element) *wbxml.Element {
	collID := ef.ChildText(wbxml.TagAirSyncCollectionId)
	if collID == "" {
		return emptyFolderResp(collID, ioStatusProtocol)
	}
	if opts := ef.Child(wbxml.TagItemOperationsOptions); opts != nil {
		if opts.Child(wbxml.TagItemOperationsDeleteSubFolders) != nil {
			// DeleteSubFolders is a valid spec option but our IMAP backend does
			// not support recursive deletion; Status 3 (server error) is more
			// accurate than Status 2 (protocol error) per [MS-ASCMD] 2.2.3.177.8.
			return emptyFolderResp(collID, ioStatusServer)
		}
	}
	mailbox, ok := s.mailboxForCollection(req.Account.Ref, collID)
	if !ok {
		return emptyFolderResp(collID, ioStatusServer)
	}
	err := req.Account.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		sel, e := cl.Select(mailbox, nil).Wait()
		if e != nil {
			return e
		}
		if sel.NumMessages == 0 {
			return nil
		}
		var all goimap.SeqSet
		all.AddRange(1, 0)
		if _, e := cl.Store(all, &goimap.StoreFlags{Op: goimap.StoreFlagsAdd, Flags: []goimap.Flag{goimap.FlagDeleted}}, nil).Collect(); e != nil {
			return e
		}
		_, e = cl.Expunge().Collect()
		return e
	})
	if err != nil {
		req.Log.Error("itemoperations: empty folder failed", "collection", collID, "err", err)
		return emptyFolderResp(collID, ioStatusServer)
	}
	return emptyFolderResp(collID, ioStatusSuccess)
}

func emptyFolderResp(collID string, status int) *wbxml.Element {
	resp := wbxml.Node(wbxml.TagItemOperationsEmptyFolderContents,
		wbxml.Text(wbxml.TagItemOperationsStatus, strconv.Itoa(status)),
	)
	if collID != "" {
		resp.Append(wbxml.Text(wbxml.TagAirSyncCollectionId, collID))
	}
	return resp
}

// fetchAttachment fetches a single MIME part by IMAP body path and decodes its
// content-transfer-encoding to raw bytes.
func (s *Server) fetchAttachment(ctx context.Context, req *Request, mailbox string, uid goimap.UID, part []int) (string, []byte, error) {
	var raw []byte
	var encoding, contentType string
	err := req.Account.Do(ctx, func(_ context.Context, cl *imapclient.Client) error {
		if _, e := cl.Select(mailbox, &goimap.SelectOptions{ReadOnly: true}).Wait(); e != nil {
			return e
		}
		opts := &goimap.FetchOptions{
			BodyStructure: &goimap.FetchItemBodyStructure{Extended: true},
			BodySection:   []*goimap.FetchItemBodySection{{Part: part, Peek: true}},
		}
		msgs, e := cl.Fetch(goimap.UIDSetNum(uid), opts).Collect()
		if e != nil {
			return e
		}
		if len(msgs) == 0 {
			return errors.New("message not found")
		}
		m := msgs[0]
		if len(m.BodySection) > 0 {
			raw = m.BodySection[0].Bytes
		}
		if m.BodyStructure != nil {
			m.BodyStructure.Walk(func(p []int, b goimap.BodyStructure) bool {
				if sp, ok := b.(*goimap.BodyStructureSinglePart); ok && samePath(p, part) {
					encoding = sp.Encoding
					contentType = sp.MediaType()
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		return "", nil, err
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	return contentType, decodeTransfer(raw, encoding), nil
}

// decodeTransfer decodes a MIME part body per its content-transfer-encoding.
func decodeTransfer(raw []byte, encoding string) []byte {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		if dec, err := base64.StdEncoding.DecodeString(stripWhitespace(raw)); err == nil {
			return dec
		}
		return raw
	case "quoted-printable":
		if dec, err := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(raw))); err == nil {
			return dec
		}
		return raw
	default: // 7bit / 8bit / binary
		return raw
	}
}

func stripWhitespace(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for _, c := range b {
		if c == '\r' || c == '\n' || c == ' ' || c == '\t' {
			continue
		}
		sb.WriteByte(c)
	}
	return sb.String()
}

// fileReference encodes "collId:uid:partPath" (partPath dot-joined).
func fileReference(collID string, uid goimap.UID, path []int) string {
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = strconv.Itoa(p)
	}
	return fmt.Sprintf("%s:%d:%s", collID, uid, strings.Join(parts, "."))
}

func parseFileReference(ref string) (collID string, uid goimap.UID, part []int, ok bool) {
	segs := strings.Split(ref, ":")
	if len(segs) != 3 {
		return "", 0, nil, false
	}
	n, err := strconv.ParseUint(segs[1], 10, 32)
	if err != nil {
		return "", 0, nil, false
	}
	for _, p := range strings.Split(segs[2], ".") {
		pi, err := strconv.Atoi(p)
		if err != nil {
			return "", 0, nil, false
		}
		part = append(part, pi)
	}
	return segs[0], goimap.UID(n), part, true
}

func samePath(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func ioGlobalStatus(code int) *wbxml.Element {
	return wbxml.Node(wbxml.TagItemOperationsItemOperations,
		wbxml.Text(wbxml.TagItemOperationsStatus, strconv.Itoa(code)),
	)
}

func ioFetchError(fileRef string, code int) *wbxml.Element {
	f := wbxml.Node(wbxml.TagItemOperationsFetch,
		wbxml.Text(wbxml.TagItemOperationsStatus, strconv.Itoa(code)),
	)
	if fileRef != "" {
		f.Append(wbxml.Text(wbxml.TagAirSyncBaseFileReference, fileRef))
	}
	return f
}
