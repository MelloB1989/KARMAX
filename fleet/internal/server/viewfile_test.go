package server

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// viewFileFake reads made-up files; its projects are worked on by agent-09
// (lent to friendIP) and agent-03.
type viewFileFake struct {
	*fake
	ProjectOps
}

func (f viewFileFake) ProjectList(bool) ([]fleetapi.ProjectSummary, error) {
	return []fleetapi.ProjectSummary{{ID: "shop", Agents: []string{"agent-09:2"}}, {ID: "ops", Agents: []string{"agent-03"}}}, nil
}

func (f viewFileFake) ViewFile(project, path string) (*fleetapi.ViewFile, error) {
	f.calls = append(f.calls, "viewfile "+project+" "+path)
	switch path {
	case "big.json":
		return nil, fmt.Errorf("big.json: %w", daemon.ErrTooBig)
	case "none.json":
		return nil, fmt.Errorf("%w: no such file", daemon.ErrNoTask)
	}
	return &fleetapi.ViewFile{Path: path, Data: []byte(`[]`)}, nil
}

// The operator and the console read any project's view file, a guest only
// a project its lent agents work on, an agent none.
func TestAViewFileIsReadThroughFleetd(t *testing.T) {
	f, h := setup(t)
	if rec := do(t, h, "GET", "/v1/views/file?project=shop&path=a.json", "full", ""); rec.Code != 501 {
		t.Fatalf("unbuilt: %d %s", rec.Code, rec.Body)
	}
	h = Handler(viewFileFake{fake: f}, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	rec := do(t, h, "GET", "/v1/views/file?project=shop&path=status%2Fa.json", "console", "")
	var v fleetapi.ViewFile
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &v) != nil || string(v.Data) != "[]" || v.Path != "status/a.json" {
		t.Fatalf("read: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct {
		path, token string
		want        int
	}{
		{"/v1/views/file?project=shop&path=a.json", "relay", 403},
		{"/v1/views/file?project=shop", "full", 400},
		{"/v1/views/file?project=shop&path=big.json", "full", 413},
		{"/v1/views/file?project=shop&path=none.json", "full", 404},
	} {
		if rec := do(t, h, "GET", c.path, c.token, ""); rec.Code != c.want {
			t.Errorf("%s as %s: %d, want %d: %s", c.path, c.token, rec.Code, c.want, rec.Body)
		}
	}
	tn := Tailnet(h, tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
	for _, c := range []struct {
		path string
		want int
	}{
		{"/v1/views/file?project=shop&path=a.json", 200},
		{"/v1/views/file?project=ops&path=a.json", 403},
		{"/v1/views/file?project=nope&path=a.json", 403},
	} {
		f.calls = nil
		if rec := tdo(t, tn, "GET", c.path, friendIP, "", ""); rec.Code != c.want {
			t.Errorf("%s as a guest: %d, want %d: %s", c.path, rec.Code, c.want, rec.Body)
		}
		if c.want == 403 && len(f.calls) > 0 {
			t.Errorf("%s as a guest reached the fleet: %v", c.path, f.calls)
		}
	}
}
