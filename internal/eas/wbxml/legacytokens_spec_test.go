package wbxml_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// TestLegacyNoteTokensDecodable verifies the 9 "see note" tokens that the
// generator previously dropped are present and decodable ([MS-ASWBXML] code-page
// tables). A device that sends one of these (older-protocol clients do) must not
// hit "unknown tag".
func TestLegacyNoteTokensDecodable(t *testing.T) {
	cases := []struct {
		tag  wbxml.Tag
		name string
	}{
		{wbxml.TagContactsBody, "Body"},
		{wbxml.TagEmailAttachments, "Attachments"},
		{wbxml.TagEmailBody, "Body"},
		{wbxml.TagEmailLocation, "Location"},
		{wbxml.TagEmailGlobalObjId, "GlobalObjId"},
		{wbxml.TagCalendarBody, "Body"},
		{wbxml.TagCalendarLocation, "Location"},
		{wbxml.TagGetItemEstimateClass, "Class"},
		{wbxml.TagTasksBody, "Body"},
	}
	for _, tc := range cases {
		if got := tc.tag.Name(); got != tc.name {
			t.Errorf("Tag 0x%04X Name() = %q, want %q (legacy token must decode)", uint16(tc.tag), got, tc.name)
		}
	}
}
