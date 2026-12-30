package server

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// A request made with a group's rights whose caller hangs up before the answer is recorded as the caller's leaving
// (499), not as fleetd's failure. A real failure stays a 500, whether the caller stays or leaves after it; what fleetd
// cuts short when it drains stays what it is.
func TestACallerThatLeavesIsNoFailureOfFleetds(t *testing.T) {
	const run = `{"brief":"x","repo":"web","model":"sonnet"}`
	ask := func(m *memberRig, ctx context.Context) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, "POST", "http://100.64.0.1:7878/v1/run", strings.NewReader(run))
		r.RemoteAddr = adaIP + ":40000"
		rec := httptest.NewRecorder()
		m.h.ServeHTTP(rec, r)
		return rec
	}
	recorded := func(t *testing.T, m *memberRig) []int {
		t.Helper()
		m.mu.Lock()
		defer m.mu.Unlock()
		var codes []int
		for _, u := range m.f.uses {
			if u.Route == "POST /v1/run" {
				codes = append(codes, u.Code)
			}
		}
		return codes
	}
	for _, c := range []struct {
		name string
		run  func(ctx context.Context, leave, drain func()) (daemon.RunReply, error)
		want int // in the record
		wire int // what a caller still there would have been sent
	}{
		{"the caller leaves", func(ctx context.Context, leave, _ func()) (daemon.RunReply, error) {
			leave()
			<-ctx.Done()
			return daemon.RunReply{}, ctx.Err()
		}, fleetapi.StatusClientClosed, 500},
		{"a real failure, the caller stays", func(context.Context, func(), func()) (daemon.RunReply, error) {
			return daemon.RunReply{}, errors.New("the disk broke")
		}, 500, 500},
		{"a real failure, the caller leaves after it", func(_ context.Context, leave, _ func()) (daemon.RunReply, error) {
			defer leave()
			return daemon.RunReply{}, errors.New("the disk broke")
		}, 500, 500},
		{"a real failure that wraps a cancellation of fleetd's own, the caller there", func(context.Context, func(), func()) (daemon.RunReply, error) {
			return daemon.RunReply{}, context.Canceled
		}, 500, 500},
		{"fleetd drains", func(ctx context.Context, _, drain func()) (daemon.RunReply, error) {
			drain()
			<-ctx.Done()
			return daemon.RunReply{}, ctx.Err()
		}, http.StatusServiceUnavailable, http.StatusServiceUnavailable},
		{"fleetd drains, then the caller leaves", func(ctx context.Context, leave, drain func()) (daemon.RunReply, error) {
			drain()
			leave()
			return daemon.RunReply{}, context.Canceled
		}, -1, -1},
	} {
		t.Run(c.name, func(t *testing.T) {
			m, f, drain := heldRig(t, memberGroups)
			ctx, leave := context.WithCancel(context.Background())
			defer leave()
			f.run = func(rctx context.Context, _ daemon.RunRequest) (daemon.RunReply, error) {
				return c.run(rctx, leave, drain)
			}
			rec := ask(m, ctx)
			got := recorded(t, m)
			if len(got) != 1 {
				t.Fatalf("records %v, sent %d %s", got, rec.Code, rec.Body)
			}
			if c.want == -1 { // whatever it is, not the caller's leaving
				if got[0] == fleetapi.StatusClientClosed {
					t.Errorf("recorded %d while fleetd drains", got[0])
				}
				return
			}
			if got[0] != c.want || rec.Code != c.wire {
				t.Errorf("recorded %d, want %d; sent %d, want %d: %s", got[0], c.want, rec.Code, c.wire, rec.Body)
			}
		})
	}
}
