package eas_test

import (
	"testing"

	"imap-activesync/internal/eas/wbxml"
)

// Compose failure Status conformance: SendMail/SmartReply/SmartForward must
// report failures with the [MS-ASCMD] §2.2.2 common Status codes (the spec is
// explicit that these commands' valid Status values are "listed in section
// 2.2.2"), not ad-hoc numbers. Success stays an empty response ([MS-ASCMD]
// 2.2.1.17). Each case asserts the exact cited code.

func composeStatusOf(t *testing.T, h *harness, cmd string, root *wbxml.Element) string {
	t.Helper()
	resp, err := h.postRaw(cmd, root)
	if err != nil {
		t.Fatalf("%s: %v", cmd, err)
	}
	if resp == nil {
		t.Fatalf("%s returned empty success; want a failure Status", cmd)
	}
	return resp.ChildText(wbxml.TagComposeMailStatus)
}

func TestCompose_FailureStatusesMatchSpec(t *testing.T) {
	mimeWithRecipient := "From: test-user@example.com\r\nTo: bob@example.com\r\nSubject: x\r\n\r\nhi\r\n"

	cases := []struct {
		name string
		smtp bool // wire a working SMTP capture backend
		cmd  string
		root *wbxml.Element
		want string
	}{
		{
			// SMTP not configured is a server-side misconfiguration → 110 ServerError.
			name: "no SMTP endpoint → 110",
			cmd:  "SendMail",
			root: wbxml.Node(wbxml.TagComposeMailSendMail,
				wbxml.Text(wbxml.TagComposeMailClientId, "c1"),
				wbxml.Opaque(wbxml.TagComposeMailMime, []byte(mimeWithRecipient))),
			want: "110",
		},
		{
			// Missing <Mime> → 101 InvalidContent. SMTP is wired so the only fault is content.
			name: "missing Mime → 101",
			smtp: true,
			cmd:  "SendMail",
			root: wbxml.Node(wbxml.TagComposeMailSendMail,
				wbxml.Text(wbxml.TagComposeMailClientId, "c1")),
			want: "101",
		},
		{
			// Empty <Mime> → 101 InvalidContent.
			name: "empty Mime → 101",
			smtp: true,
			cmd:  "SendMail",
			root: wbxml.Node(wbxml.TagComposeMailSendMail,
				wbxml.Text(wbxml.TagComposeMailClientId, "c1"),
				wbxml.Opaque(wbxml.TagComposeMailMime, []byte{})),
			want: "101",
		},
		{
			// Unparseable MIME headers → 107 InvalidMIME (a bare line, no header colon).
			name: "malformed MIME → 107",
			smtp: true,
			cmd:  "SendMail",
			root: wbxml.Node(wbxml.TagComposeMailSendMail,
				wbxml.Text(wbxml.TagComposeMailClientId, "c1"),
				wbxml.Opaque(wbxml.TagComposeMailMime, []byte("this is not a header\r\n\r\nbody\r\n"))),
			want: "107",
		},
		{
			// Parseable MIME that addresses no one → 119 MessageHasNoRecipient.
			name: "no recipients → 119",
			smtp: true,
			cmd:  "SendMail",
			root: wbxml.Node(wbxml.TagComposeMailSendMail,
				wbxml.Text(wbxml.TagComposeMailClientId, "c1"),
				wbxml.Opaque(wbxml.TagComposeMailMime, []byte("From: test-user@example.com\r\nSubject: x\r\n\r\nhi\r\n"))),
			want: "119",
		},
		{
			// Wrong root tag under Cmd=SendMail → 103 InvalidXML.
			name: "wrong root → 103 (SendMail)",
			smtp: true,
			cmd:  "SendMail",
			root: wbxml.Node(wbxml.TagComposeMailSmartReply,
				wbxml.Opaque(wbxml.TagComposeMailMime, []byte(mimeWithRecipient))),
			want: "103",
		},
		{
			name: "wrong root → 103 (SmartReply)",
			smtp: true,
			cmd:  "SmartReply",
			root: wbxml.Node(wbxml.TagComposeMailSendMail,
				wbxml.Opaque(wbxml.TagComposeMailMime, []byte(mimeWithRecipient))),
			want: "103",
		},
		{
			name: "wrong root → 103 (SmartForward)",
			smtp: true,
			cmd:  "SmartForward",
			root: wbxml.Node(wbxml.TagComposeMailSendMail,
				wbxml.Opaque(wbxml.TagComposeMailMime, []byte(mimeWithRecipient))),
			want: "103",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, harnessOpts{smtp: tc.smtp})
			if got := composeStatusOf(t, h, tc.cmd, tc.root); got != tc.want {
				t.Errorf("%s Status = %q, want %q (spec §2.2.2)", tc.cmd, got, tc.want)
			}
		})
	}
}
