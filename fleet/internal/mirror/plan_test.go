package mirror

import (
	"maps"
	"slices"
	"testing"
)

// history: a ← b ← c on one line; x diverges from a.
var parents = map[string]string{"b": "a", "c": "b", "x": "a"}

func anc(a, b string) bool {
	for ; b != ""; b = parents[b] {
		if a == b {
			return true
		}
	}
	return false
}

func TestOutgoing(t *testing.T) {
	canon := map[string]string{
		"refs/heads/main":                 "b",
		"refs/remotes/origin/main":        "c", // origin ahead: origin's goes out
		"refs/heads/dev":                  "c",
		"refs/remotes/origin/dev":         "b", // local ahead: local goes out
		"refs/heads/wip":                  "x",
		"refs/remotes/origin/wip":         "c", // diverged: origin's goes out
		"refs/heads/only-local":           "a",
		"refs/remotes/origin/feat":        "b",
		"refs/remotes/origin/HEAD":        "c",
		"refs/heads/fleet/agent-01":       "c",
		"refs/remotes/origin/fleet/x":     "c",
		"refs/tags/v1":                    "a",
		"refs/fleet/snap/t1/1":            "x",
		"refs/fleet/rescue/t2":            "b",
		"refs/fleet/mirrors/h/heads/main": "a",
		"refs/stash":                      "x",
	}
	want := map[string]string{
		"refs/heads/main": "c", "refs/heads/dev": "c", "refs/heads/wip": "c", "refs/heads/only-local": "a",
		"refs/heads/feat": "b", "refs/tags/v1": "a", "refs/fleet/snap/t1/1": "x", "refs/fleet/rescue/t2": "b",
	}
	if got := Outgoing(canon, anc); !maps.Equal(got, want) {
		t.Errorf("Outgoing =\n %v\nwant\n %v", got, want)
	}
}

func TestPlanPush(t *testing.T) {
	canon := map[string]string{
		"refs/heads/main": "c", "refs/heads/same": "b", "refs/heads/new": "a", "refs/heads/moved": "c",
		"refs/heads/fleet/agent-01": "c", "refs/tags/v1": "b", "refs/tags/v2": "a", "refs/fleet/snap/t/1": "c",
	}
	mirror := map[string]string{
		"refs/heads/main": "a", "refs/heads/same": "b", "refs/heads/moved": "x",
		"refs/heads/fleet/agent-01": "x", "refs/tags/v1": "a", "refs/fleet/snap/t/1": "b",
	}
	ups, skips := PlanPush(canon, mirror, anc)
	wantUps := []Update{
		{Ref: "refs/fleet/snap/t/1", Old: "b", New: "c", Force: true},
		{Ref: "refs/heads/main", Old: "a", New: "c"},
		{Ref: "refs/heads/new", New: "a"},
		{Ref: "refs/tags/v2", New: "a"},
	}
	if !slices.Equal(ups, wantUps) {
		t.Errorf("updates =\n %v\nwant\n %v", ups, wantUps)
	}
	wantSkips := []string{"refs/heads/moved", "refs/tags/v1"}
	var got []string
	for _, s := range skips {
		got = append(got, s.Ref)
	}
	if !slices.Equal(got, wantSkips) {
		t.Errorf("skips = %v, want %v", skips, wantSkips)
	}
	for _, u := range ups {
		if u.Ref == "refs/heads/fleet/agent-01" {
			t.Error("an agent's branch went out")
		}
		if u.Force && u.Ref[:11] == "refs/heads/" {
			t.Errorf("forced a branch: %v", u)
		}
	}
}

func TestPlanFetch(t *testing.T) {
	canon := map[string]string{
		"refs/heads/main": "a", "refs/heads/fleet/same": "b", "refs/heads/fleet/behind": "a",
		"refs/heads/fleet/ahead": "c", "refs/heads/fleet/diverged": "c", "refs/heads/fleet/busy": "a",
		"refs/fleet/snap/t/1": "a",
	}
	mirror := map[string]string{
		"refs/heads/main": "c", "refs/heads/fleet/same": "b", "refs/heads/fleet/behind": "c",
		"refs/heads/fleet/ahead": "b", "refs/heads/fleet/diverged": "x", "refs/heads/fleet/busy": "c",
		"refs/heads/fleet/new": "x", "refs/tags/v9": "x", "refs/fleet/snap/t/1": "b", "refs/fleet/snap/t/2": "c",
		"refs/fleet/rescue/r": "x",
	}
	ups, skips := PlanFetch(canon, mirror, anc, map[string]bool{"refs/heads/fleet/busy": true})
	want := []Update{
		{Ref: "refs/fleet/rescue/r", New: "x"},
		{Ref: "refs/fleet/snap/t/2", New: "c"},
		{Ref: "refs/heads/fleet/behind", Old: "a", New: "c"},
		{Ref: "refs/heads/fleet/new", New: "x"},
	}
	if !slices.Equal(ups, want) {
		t.Errorf("updates =\n %v\nwant\n %v", ups, want)
	}
	wantSkips := map[string]bool{"refs/heads/fleet/busy": true, "refs/heads/fleet/diverged": true}
	if len(skips) != len(wantSkips) {
		t.Errorf("skips = %v", skips)
	}
	for _, s := range skips {
		if !wantSkips[s.Ref] {
			t.Errorf("skipped %v", s)
		}
	}
}
