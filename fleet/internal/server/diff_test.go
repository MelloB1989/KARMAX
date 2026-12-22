package server

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// diffFake is the fake fleet with the snapshots and diffs part built.
type diffFake struct{ *fake }

func (f diffFake) Diff(_ context.Context, q fleetapi.DiffQuery) (*fleetapi.TaskDiff, error) {
	if q.Task != "T1" {
		return nil, fmt.Errorf("%w %s", daemon.ErrNoTask, q.Task)
	}
	f.calls = append(f.calls, fmt.Sprintf("diff %+v", q))
	return &fleetapi.TaskDiff{Diff: fleetapi.Diff{Base: "main", Files: []fleetapi.FileDiff{{Path: "a.go", Status: fleetapi.DiffModified, Added: 1}}},
		Snapshots: []fleetapi.SnapshotInfo{{N: 1, Ref: "refs/fleet/snap/T1/1"}}}, nil
}

func (f diffFake) Timeline(_ context.Context, task string) (*fleetapi.Timeline, error) {
	return &fleetapi.Timeline{Items: []fleetapi.TimelineItem{{Kind: fleetapi.TimelineBase, Ref: "abc"}}}, nil
}

// The operator and the console read a task's diff and timeline; an agent does not, and a fleetd without the part answers 501.
func TestADiffIsReadByTheOperatorAndTheConsoleOnly(t *testing.T) {
	t.Parallel()
	f, h := setup(t)
	if rec := do(t, h, "GET", "/v1/diff?task=T1", "full", ""); rec.Code != 501 {
		t.Fatalf("unbuilt: %d %s", rec.Code, rec.Body)
	}
	h = Handler(diffFake{f}, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	rec := do(t, h, "GET", "/v1/diff?task=T1&snapshot=1&path=a.go&stat=1", "console", "")
	var d fleetapi.TaskDiff
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &d) != nil || len(d.Files) != 1 || len(d.Snapshots) != 1 {
		t.Fatalf("diff: %d %s", rec.Code, rec.Body)
	}
	if want := fmt.Sprintf("diff %+v", fleetapi.DiffQuery{Task: "T1", Snapshot: 1, Path: "a.go", Stat: true}); f.calls[len(f.calls)-1] != want {
		t.Fatalf("calls %v", f.calls)
	}
	if rec := do(t, h, "GET", "/v1/diff/timeline?task=T1", "full", ""); rec.Code != 200 {
		t.Fatalf("timeline: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct {
		path, token string
		want        int
	}{
		{"/v1/diff?task=T1", "relay", 403},
		{"/v1/diff?task=T1&snapshot=x", "full", 400},
		{"/v1/diff?task=T9", "full", 404},
	} {
		if rec := do(t, h, "GET", c.path, c.token, ""); rec.Code != c.want {
			t.Fatalf("%s as %s: %d, want %d: %s", c.path, c.token, rec.Code, c.want, rec.Body)
		}
	}
	// A guest is refused both, its own task too: a diff is the shared repo's code.
	tn := Tailnet(h, tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", GuestOpen: 2, Dist: t.TempDir()})
	for _, p := range []string{"/v1/diff?task=T1", "/v1/diff/timeline?task=T1", "/v1/diff?task=T-ram"} {
		if rec := tdo(t, tn, "GET", p, ramIP, "", ""); rec.Code != 403 {
			t.Errorf("%s as a guest: %d %s", p, rec.Code, rec.Body)
		}
	}
}
