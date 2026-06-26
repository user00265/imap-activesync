package eas

import (
	"context"
	"fmt"
	"strings"

	"imap-activesync/internal/eas/wbxml"
	"imap-activesync/internal/logger"
)

// maxEASTraceValue caps each element's logged text value, so a Sync body or a
// subject in the WBXML conversation is summarized rather than dumped in full.
const maxEASTraceValue = 48

// traceEAS logs the decoded WBXML request/response tree at TRACE — the EAS
// HTTP<->device conversation, the symmetric counterpart to the IMAP wire trace.
// Gated on TRACE, so normal runs pay nothing and content is never logged by
// default. Even at TRACE, per-element text is truncated and opaque payloads
// (raw message bodies) are shown as a byte count, never their content. dir is
// "recv" (from device) or "send" (to device).
func (s *Server) traceEAS(log *logger.Logger, dir string, root *wbxml.Element) {
	if log == nil || root == nil || !log.Enabled(context.Background(), logger.LevelTrace) {
		return
	}
	log.Trace("eas wire", "dir", dir, "tree", flattenEAS(root))
}

// flattenEAS renders a decoded WBXML element as a compact one-line string, e.g.
// Sync{Collections{Collection{SyncKey=1 CollectionId=19 Status=1 ...}}}.
func flattenEAS(root *wbxml.Element) string {
	var b strings.Builder
	var walk func(*wbxml.Element)
	walk = func(e *wbxml.Element) {
		name := e.Tag.Name()
		if name == "" {
			name = "?"
		}
		b.WriteString(name)
		switch {
		case e.HasText():
			b.WriteByte('=')
			b.WriteString(truncEASValue(e.Str()))
		case len(e.Bytes()) > 0:
			fmt.Fprintf(&b, "=<%d bytes>", len(e.Bytes()))
		}
		if len(e.Children) > 0 {
			b.WriteByte('{')
			for i, c := range e.Children {
				if i > 0 {
					b.WriteByte(' ')
				}
				walk(c)
			}
			b.WriteByte('}')
		}
	}
	walk(root)
	return b.String()
}

func truncEASValue(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	if t := truncateRunes(s, maxEASTraceValue); t != s {
		return t + "…"
	}
	return s
}
