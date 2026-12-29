package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
)

// waitFake keeps whose wait it was given.
type waitFake struct {
	leadFake
	lead *string
}

func (f waitFake) WaitNew(ctx context.Context, _, _, _ string) (daemon.WaitResult, error) {
	*f.lead = daemon.LeadWaiting(ctx)
	return daemon.WaitResult{Reason: "timeout"}, nil
}

func (f waitFake) Wait(ctx context.Context, _, _ string, _ int64) (daemon.WaitResult, error) {
	*f.lead = daemon.LeadWaiting(ctx)
	return daemon.WaitResult{Reason: "timeout"}, nil
}

// Only a wait under a lead's token takes messages from what the lead's session is told: not one under the full token
// that calls itself the lead.
func TestOnlyALeadsOwnWaitCountsAsTheLeads(t *testing.T) {
	t.Parallel()
	f, tok := leadHandler()
	lead := "unset"
	h := Handler(waitFake{leadFake{f}, &lead}, tok, nil)
	for _, c := range []struct{ token, query, want string }{
		{"lead-token", "&new=lead-shop", "shop"},
		{"lead-token", "", "shop"},
		{"full", "&new=lead-shop", ""},
	} {
		if rec := do(t, h, "GET", "/v1/wait?timeout=1ms&task=T-own"+c.query, c.token, ""); rec.Code != 200 || lead != c.want {
			t.Errorf("%s %q: %d, the wait of lead %q, want %q", c.token, c.query, rec.Code, lead, c.want)
		}
	}
}

type brokenWriter struct{ *httptest.ResponseRecorder }

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestAWaitSaysWhetherItsAnswerWasWritten(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	gone, cancel := context.WithCancel(t.Context())
	cancel()
	for name, c := range map[string]struct {
		w    http.ResponseWriter
		ctx  context.Context
		want bool
	}{
		"written":        {rec, t.Context(), true},
		"broken":         {brokenWriter{httptest.NewRecorder()}, t.Context(), false},
		"caller is gone": {httptest.NewRecorder(), gone, false},
	} {
		var said []bool
		res := daemon.WaitResult{Reason: "message", Written: func(ok bool) { said = append(said, ok) }}
		v, err := handed(c.w, httptest.NewRequestWithContext(c.ctx, "GET", "/v1/wait", nil))(res, nil)
		if _, ok := v.(streamed); !ok || err != nil || len(said) != 1 || said[0] != c.want {
			t.Errorf("%s: %v %v, said %v", name, v, err, said)
		}
	}
	if !strings.Contains(rec.Body.String(), `"reason":"message"`) {
		t.Errorf("wrote %q", rec.Body)
	}
}
