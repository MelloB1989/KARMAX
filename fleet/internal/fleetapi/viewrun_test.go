package fleetapi_test

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestTheFakeRunsADemoCommandFromItsViewData(t *testing.T) {
	f := fleetapi.NewFake(fleetapi.RoleAdmin, time.Now)
	for _, c := range []struct {
		view string
		argv []string
		want string
	}{
		{"burndown", []string{"./scripts/burndown", "--json"}, `"day":"12-21"`},
		{"checks", []string{"./scripts/checks", "--short"}, "ran on fleetd: ./scripts/checks --short"},
		{"burndown", []string{"./scripts/other"}, "ran on fleetd: ./scripts/other"},
	} {
		res, err := f.ViewRun(t.Context(), fleetapi.ViewRun{Project: "shop", View: c.view, Argv: c.argv})
		if err != nil || res.State != fleetapi.ViewRunOK || !strings.Contains(string(res.Output), c.want) {
			t.Errorf("%s %v: %+v %v, want output with %s", c.view, c.argv, res, err, c.want)
		}
	}
}
