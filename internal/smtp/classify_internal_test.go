package smtp

import (
	"errors"
	"net/textproto"
	"testing"
)

// wrapSMTP classifies an SMTP command failure by reply code so SendMail maps it
// to the right ComposeMail Status. This pins the RFC 5321 §4.2.1 policy: 4yz is
// transient (retry), a 5yz on RCPT TO is a rejected recipient, everything else is
// a generic submission failure.
func TestWrapSMTP_Classification(t *testing.T) {
	cases := []struct {
		name       string
		code       int
		recipient  bool
		wantTrans  bool
		wantReject bool
	}{
		{"4xx on MAIL → transient", 451, false, true, false},
		{"4xx on RCPT (greylist) → transient", 450, true, true, false},
		{"5xx on RCPT → recipient rejected", 550, true, false, true},
		{"5xx on MAIL → generic (neither)", 552, false, false, false},
		{"5xx on DATA → generic", 554, false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := wrapSMTP("stage", &textproto.Error{Code: tc.code, Msg: "x"}, tc.recipient)
			if got := errors.Is(err, ErrTransient); got != tc.wantTrans {
				t.Errorf("ErrTransient = %v, want %v (err=%v)", got, tc.wantTrans, err)
			}
			if got := errors.Is(err, ErrRecipientRejected); got != tc.wantReject {
				t.Errorf("ErrRecipientRejected = %v, want %v (err=%v)", got, tc.wantReject, err)
			}
		})
	}

	// A non-SMTP error (no reply code) stays generic.
	err := wrapSMTP("stage", errors.New("connection reset"), true)
	if errors.Is(err, ErrTransient) || errors.Is(err, ErrRecipientRejected) {
		t.Errorf("non-reply-code error was classified: %v", err)
	}
}
