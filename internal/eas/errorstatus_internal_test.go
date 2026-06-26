package eas

import (
	"errors"
	"fmt"
	"net/http"
	"testing"

	goimap "github.com/emersion/go-imap/v2"

	"imap-activesync/internal/imap"
)

// handlerErrorStatus is the pure policy that maps a handler error to the HTTP
// status the device receives. The end-to-end tests in errors_spec_test.go exercise
// the reachable arms over real backends; this white-box unit pins the policy
// itself exhaustively — including the negative case that an ordinary error is a
// 500 and never a backend status, and that Retry-After is advertised ONLY with a
// 503. Keeping it a pure function is what makes that verifiable without I/O.
func TestHandlerErrorStatus_Policy(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantRetry  bool // a non-zero Retry-After must accompany the status
	}{
		{"transient unavailable → 503 + Retry-After", imap.ErrUnavailable, http.StatusServiceUnavailable, true},
		{"pool closed (shutdown) → 503", imap.ErrPoolClosed, http.StatusServiceUnavailable, true},
		{"queue saturated → 503", imap.ErrQueueFull, http.StatusServiceUnavailable, true},
		{"wrapped unavailable still → 503", fmt.Errorf("foldersync: %w: dial refused", imap.ErrUnavailable), http.StatusServiceUnavailable, true},
		{"mailbox full → 507, no Retry-After", &goimap.Error{Code: goimap.ResponseCodeOverQuota}, http.StatusInsufficientStorage, false},
		{"mailbox limit → 507", &goimap.Error{Code: goimap.ResponseCodeLimit}, http.StatusInsufficientStorage, false},
		{"auth rejected → 401, no Retry-After", imap.ErrAuth, http.StatusUnauthorized, false},
		{"wrapped auth still → 401", fmt.Errorf("imap: login bob: %w: NO", imap.ErrAuth), http.StatusUnauthorized, false},
		{"generic fault → 500, not a backend status", errors.New("bbolt: write failed"), http.StatusInternalServerError, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, retryAfter := handlerErrorStatus(tc.err)
			if status != tc.wantStatus {
				t.Fatalf("status = %d, want %d", status, tc.wantStatus)
			}
			if (retryAfter > 0) != tc.wantRetry {
				t.Fatalf("retryAfter = %v, want present=%v", retryAfter, tc.wantRetry)
			}
			// A non-503 must never carry Retry-After; a 503 must equal the baseline.
			switch status {
			case http.StatusServiceUnavailable:
				if retryAfter != backendRetryAfter {
					t.Errorf("503 Retry-After = %v, want %v", retryAfter, backendRetryAfter)
				}
			default:
				if retryAfter != 0 {
					t.Errorf("non-503 (%d) carried Retry-After %v, want 0", status, retryAfter)
				}
			}
		})
	}
}
