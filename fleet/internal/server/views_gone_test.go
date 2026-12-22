package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

type goneViews struct{ *fake }

func (goneViews) ViewList(string) ([]fleetapi.ViewSpec, error) { return nil, nil }
func (goneViews) ViewOutput(context.Context, string, string, time.Time) ([]fleetapi.ViewData, error) {
	return nil, fmt.Errorf("%w: use POST %s", daemon.ErrGone, fleetapi.PathViewRun)
}

// A view's data route is gone: 410, naming where the data comes from now.
func TestViewDataIsGone(t *testing.T) {
	t.Parallel()
	h := Handler(goneViews{&fake{}}, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	rec := do(t, h, "GET", fleetapi.PathViews+"/shop/board/data", "full", "")
	if rec.Code != http.StatusGone || !strings.Contains(rec.Body.String(), fleetapi.PathViewRun) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
