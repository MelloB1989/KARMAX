package server

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

type hostsFake struct {
	*fake
	calls []string
}

func (h *hostsFake) BuildHostList(time.Time) ([]fleetapi.BuildHost, error) {
	h.calls = append(h.calls, "ls")
	return []fleetapi.BuildHost{}, nil
}
func (h *hostsFake) AddHost(_ context.Context, r fleetapi.HostRequest, _ time.Time) (*fleetapi.BuildHost, error) {
	h.calls = append(h.calls, "add "+r.Name)
	return &fleetapi.BuildHost{Name: r.Name}, nil
}
func (h *hostsFake) RemoveHost(_ context.Context, name string, drain time.Duration) error {
	h.calls = append(h.calls, "rm "+name+" "+drain.String())
	return nil
}

func TestBuildHostsAreForTheFullTokenOnly(t *testing.T) {
	t.Parallel()
	hf := &hostsFake{fake: &fake{}}
	h := Handler(hf, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	reqs := [][3]string{{"GET", "/v1/hosts", ""}, {"POST", "/v1/hosts", `{"name":"spot-1","spec":{},"until":"2027-01-02T03:04:05Z"}`},
		{"DELETE", "/v1/hosts/spot-1?drain=0s", ""}, {"DELETE", "/v1/hosts/spot-1", ""}}
	for _, token := range []string{"relay", "console", ""} {
		for _, r := range reqs {
			if rec := do(t, h, r[0], r[1], token, r[2]); rec.Code != 401 && rec.Code != 403 {
				t.Errorf("%s %s with token %q: %d", r[0], r[1], token, rec.Code)
			}
		}
	}
	if len(hf.calls) != 0 {
		t.Fatalf("reached fleetd: %v", hf.calls)
	}
	for _, r := range reqs {
		if rec := do(t, h, r[0], r[1], "full", r[2]); rec.Code != 200 {
			t.Errorf("%s %s: %d %s", r[0], r[1], rec.Code, rec.Body)
		}
	}
	if want := []string{"ls", "add spot-1", "rm spot-1 0s", "rm spot-1 1h0m0s"}; len(hf.calls) != 4 || hf.calls[1] != want[1] || hf.calls[2] != want[2] || hf.calls[3] != want[3] {
		t.Errorf("calls %v", hf.calls)
	}
	if rec := do(t, h, "DELETE", "/v1/hosts/spot-1?drain=soon", "full", ""); rec.Code != 400 {
		t.Errorf("a bad drain: %d", rec.Code)
	}
}
