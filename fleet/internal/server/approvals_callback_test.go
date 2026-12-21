package server

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
)

// The fake's callback: approval 7's token is good once.
func (f *fake) ApprovalCallback(id int64, bearer string, body []byte, _ time.Time) error {
	switch {
	case id != 7:
		return fmt.Errorf("%w: no approval %d", daemon.ErrNoTask, id)
	case bearer != "cb-token":
		return fmt.Errorf("%w: not this approval's callback", daemon.ErrForbidden)
	}
	f.calls = append(f.calls, "callback "+string(body))
	if len(f.calls) > 1 {
		return fmt.Errorf("%w: approval 7 is approved, not pending", daemon.ErrConflict)
	}
	return nil
}

// KARMAX's callback needs no fleet token, only the approval's own; a wrong or missing one is refused.
func TestAnApprovalCallbackIsCheckedByItsOwnToken(t *testing.T) {
	f, h := setup(t)
	post := func(path, auth string) int {
		req := httptest.NewRequest("POST", path, strings.NewReader(`{"id":"ask-1","state":"decided","decision":"approve"}`))
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, c := range []struct {
		path, auth string
		want       int
	}{
		{"/v1/approvals/7/callback", "", 401},
		{"/v1/approvals/7/callback", "full", 403},
		{"/v1/approvals/9/callback", "cb-token", 404},
		{"/v1/approvals/x/callback", "cb-token", 400},
		{"/v1/approvals/7/callback", "cb-token", 200},
		{"/v1/approvals/7/callback", "cb-token", 409},
	} {
		if got := post(c.path, c.auth); got != c.want {
			t.Errorf("%s with %q: %d, want %d", c.path, c.auth, got, c.want)
		}
	}
	if len(f.calls) != 2 || !strings.Contains(f.calls[0], `"decision":"approve"`) {
		t.Fatalf("calls: %v", f.calls)
	}
}
