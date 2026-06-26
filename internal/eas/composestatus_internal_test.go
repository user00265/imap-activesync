package eas

import (
	"errors"
	"fmt"
	"testing"

	"imap-activesync/internal/smtp"
)

// classifySubmitError is the policy that maps an SMTP submission failure to its
// [MS-ASCMD] §2.2.2 ComposeMail Status. These are the only valid compose Status
// values (the spec says "Valid Status values are listed in section 2.2.2"); this
// pins each class to its cited code so a future refactor can't silently drift
// back to invented numbers.
func TestClassifySubmitError_Policy(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"transient connection failure → 111 ServerErrorRetryLater", smtp.ErrTransient, composeStatusRetryLater},
		{"wrapped transient still → 111", fmt.Errorf("smtp: dial: %w: refused", smtp.ErrTransient), composeStatusRetryLater},
		{"recipient rejected → 116 MessageRecipientUnresolved", smtp.ErrRecipientRejected, composeStatusRecipientUnresolved},
		{"no recipients → 119 MessageHasNoRecipient", smtp.ErrNoRecipients, composeStatusNoRecipient},
		{"generic failure → 120 MailSubmissionFailed", errors.New("smtp: DATA: 554 rejected"), composeStatusSubmissionFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifySubmitError(tc.err); got != tc.want {
				t.Fatalf("classifySubmitError = %d, want %d", got, tc.want)
			}
		})
	}
}
