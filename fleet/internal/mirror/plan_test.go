package mirror

import (
	"maps"
	"slices"
	"strings"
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
	t.Parallel()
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
		"refs/fleet/rescue/t2/1":          "b", // another host's task: stays here
		"refs/fleet/rescue/t3/1":          "c",
		"refs/fleet/rescue/t3":            "c",
		"refs/fleet/mirrors/h/heads/main": "a",
		"refs/stash":                      "x",
	}
	want := map[string]string{ // only-local is on no remote and not named: it stays
		"refs/heads/main": "c", "refs/heads/dev": "c", "refs/heads/wip": "c",
		"refs/heads/feat": "b", "refs/tags/v1": "a", "refs/fleet/snap/t1/1": "x", "refs/fleet/rescue/t3/1": "c",
	}
	ours := func(t string) bool { return t == "t1" || t == "t3" }
	if got := Outgoing(canon, anc, ours, Scope{}); !maps.Equal(got, want) {
		t.Errorf("Outgoing =\n %v\nwant\n %v", got, want)
	}
	for r := range Outgoing(canon, anc, nil, Scope{}) {
		if isFleetRef(r) {
			t.Errorf("no task of the host's, yet %s goes out", r)
		}
	}
}

// TestOutgoingScope is which branches go to a mirror (sync.branches, the named base): origin's by default, a local
// branch on no remote only when named or matched, a named fleet/ branch whatever its prefix, and a named local branch
// that diverged from origin's beside origin's under base/<n>.
func TestOutgoingScope(t *testing.T) {
	t.Parallel()
	canon := map[string]string{
		"refs/heads/main":                           "b",
		"refs/remotes/origin/main":                  "c",
		"refs/heads/local-only":                     "a",
		"refs/heads/release-25":                     "x", // diverged from origin's c
		"refs/remotes/origin/release-25":            "c",
		"refs/remotes/origin/fleet/session/r25":     "c",
		"refs/remotes/origin/team/app":              "b",
		"refs/remotes/upstream/vendor":              "a", // on a remote that is not origin
		"refs/heads/vendor":                         "a",
		"refs/heads/clash":                          "x", // diverged, and a branch base/clash is already there
		"refs/remotes/origin/clash":                 "c",
		"refs/remotes/origin/base/clash":            "b",
		"refs/heads/fleet/agent-01/topic":           "c",
		"refs/remotes/origin/release-26-candidate":  "b",
	}
	for _, c := range []struct {
		name string
		sc   Scope
		want []string // the branches that go, "<name>=<commit>"
	}{
		{"default: every branch some remote has", Scope{},
			[]string{"base/clash=b", "clash=c", "main=c", "release-25=c", "release-26-candidate=b", "team/app=b", "vendor=a"}},
		{"named base: a local branch, a fleet/ branch of origin's, a diverged one aside", Scope{Named: []string{"local-only", "fleet/session/r25", "release-25"}},
			[]string{"base/clash=b", "base/release-25=x", "clash=c", "fleet/session/r25=c", "local-only=a", "main=c", "release-25=c", "release-26-candidate=b", "team/app=b", "vendor=a"}},
		{"a diverged branch whose aside name is taken keeps the name's own", Scope{Patterns: []string{"clash", "base/**"}, Named: []string{"clash"}},
			[]string{"base/clash=b", "clash=c"}},
		{"patterns limit origin's branches too; the named go anyway", Scope{Patterns: []string{"release-2?", "team/**"}, Named: []string{"main"}},
			[]string{"main=c", "release-25=c", "team/app=b"}},
		{"a pattern takes a local branch on no remote", Scope{Patterns: []string{"local-*"}},
			[]string{"local-only=a"}},
		{"a pattern never takes an agent's branch", Scope{Patterns: []string{"fleet/**", "*"}},
			[]string{"clash=c", "local-only=a", "main=c", "release-25=c", "release-26-candidate=b", "vendor=a"}},
	} {
		var got []string
		for r, sha := range Outgoing(canon, anc, nil, c.sc) {
			if n, ok := strings.CutPrefix(r, "refs/heads/"); ok {
				got = append(got, n+"="+sha)
			}
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s:\n got %v\nwant %v", c.name, got, c.want)
		}
	}
	if got := Diverged(canon, anc, []string{"release-25", "main", "local-only", "clash", "release-25"}); !slices.Equal(got, []string{"clash", "release-25"}) {
		t.Errorf("Diverged = %v", got)
	}
}

func TestPlanPush(t *testing.T) {
	t.Parallel()
	canon := map[string]string{
		"refs/heads/main": "c", "refs/heads/same": "b", "refs/heads/new": "a", "refs/heads/moved": "c",
		"refs/heads/fleet/agent-01": "c", "refs/tags/v1": "b", "refs/tags/v2": "a", "refs/fleet/snap/t/1": "c",
	}
	mirror := map[string]string{
		"refs/heads/main": "a", "refs/heads/same": "b", "refs/heads/moved": "x",
		"refs/heads/fleet/agent-01": "x", "refs/tags/v1": "a", "refs/fleet/snap/t/1": "b",
	}
	ups, skips := PlanPush(canon, mirror, anc, func(t string) bool { return t == "t" }, Scope{Patterns: []string{"*"}})
	wantUps := []Update{
		{Ref: "refs/heads/main", Old: "a", New: "c"},
		{Ref: "refs/heads/new", New: "a"},
		{Ref: "refs/tags/v2", New: "a"},
	}
	if !slices.Equal(ups, wantUps) {
		t.Errorf("updates =\n %v\nwant\n %v", ups, wantUps)
	}
	wantSkips := []string{"refs/fleet/snap/t/1", "refs/heads/moved", "refs/tags/v1"}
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
		if u.Rescue || u.Old != "" && !anc(u.Old, u.New) {
			t.Errorf("not a fast-forward: %v", u)
		}
	}
}

func TestPlanFetch(t *testing.T) {
	t.Parallel()
	canon := map[string]string{
		"refs/heads/main": "a", "refs/heads/fleet/agent-01/same": "b", "refs/heads/fleet/agent-01/behind": "a",
		"refs/heads/fleet/agent-01/ahead": "c", "refs/heads/fleet/agent-01/rebased": "c", "refs/heads/fleet/agent-01/busy": "a",
		"refs/heads/fleet/agent-09/diverged": "c", "refs/heads/fleet/agent-01/twice": "a",
		"refs/fleet/snap/t/1": "a", "refs/fleet/rescue/q/1": "a", "refs/fleet/rescue/q/1-runner-1": "b",
	}
	mirror := map[string]string{
		"refs/heads/main": "c", "refs/heads/fleet/agent-01/same": "b", "refs/heads/fleet/agent-01/behind": "c",
		"refs/heads/fleet/agent-01/ahead": "b", "refs/heads/fleet/agent-01/rebased": "x", "refs/heads/fleet/agent-01/busy": "c",
		"refs/heads/fleet/agent-09/diverged": "x", "refs/heads/fleet/agent-09/new": "x", "refs/heads/fleet/agent-01/twice": "c",
		"refs/tags/v9": "x", "refs/fleet/snap/t/1": "b", "refs/fleet/snap/t/2": "c", "refs/fleet/rescue/r": "x",
		"refs/fleet/rescue/q/1": "c", "refs/fleet/rescue/t/1": "c", "refs/fleet/snap/u/1": "c", "refs/fleet/snap/t": "c",
	}
	owns := func(r string) bool { return strings.HasPrefix(r, "refs/heads/fleet/agent-01/") }
	ups, skips := PlanFetch(canon, mirror, anc, Fetch{
		CheckedOut: map[string]bool{"refs/heads/fleet/agent-01/busy": true},
		Owns:       owns,
		OwnsTask:   func(t string) bool { return t == "t" },
		Elsewhere:  map[string]bool{"refs/heads/fleet/agent-01/twice": true},
		Host:       "runner-1",
	})
	want := []Update{ // no rescue ref, no other host's task, no other host's agent
		{Ref: "refs/fleet/snap/t/1-runner-1", New: "b"}, // both made it: the host's kept beside canonical's
		{Ref: "refs/fleet/snap/t/2", New: "c"},
		{Ref: "refs/heads/fleet/agent-01/behind", Old: "a", New: "c"},
		{Ref: "refs/heads/fleet/agent-01/rebased", Old: "c", New: "x", Rescue: true},
	}
	if !slices.Equal(ups, want) {
		t.Errorf("updates =\n %v\nwant\n %v", ups, want)
	}
	wantSkips := map[string]string{
		"refs/heads/fleet/agent-01/busy":     "checked out",
		"refs/heads/fleet/agent-09/diverged": "not a branch of an agent of this host",
		"refs/heads/fleet/agent-09/new":      "not a branch of an agent of this host",
		"refs/heads/fleet/agent-01/twice":    "two hosts",
	}
	if len(skips) != len(wantSkips) {
		t.Errorf("skips = %v", skips)
	}
	for _, s := range skips {
		if w, ok := wantSkips[s.Ref]; !ok || !strings.Contains(s.Why, w) {
			t.Errorf("skipped %v", s)
		}
	}
}

func TestTakeable(t *testing.T) {
	t.Parallel()
	own := func(task string) bool { return task == "T1" }
	for r, want := range map[string]bool{
		"refs/heads/fleet/agent-01/x":        true,
		"refs/heads/fleet/agent-01/a/b":      true,
		"refs/fleet/snap/T1/1":               true,
		"refs/fleet/snap/T2/1":               false,
		"refs/fleet/snap/T1":                 false,
		"refs/fleet/rescue/T1/1":             false,
		"refs/heads/fleet/agent-01":          false,
		"refs/heads/fleet/agent-01/":         false,
		"refs/heads/main":                    false,
		"refs/tags/v1":                       false,
		"refs/heads/fleet/agent-01/a..b":     false,
		"refs/heads/fleet/agent-01/.x":       false,
		"refs/heads/fleet/agent-01/x.lock":   false,
		"refs/heads/fleet/agent-01/x.":       false,
		"refs/heads/fleet/agent-01//x":       false,
		"refs/heads/fleet/agent-01/x@{1}":    false,
		"refs/heads/fleet/agent-01/a b":      false,
		"refs/heads/fleet/agent-01/a\nb":     false,
		"refs/heads/fleet/agent-01/a\x7fb":   false,
		"refs/heads/fleet/agent-01/a:b":      false,
		"refs/heads/fleet/agent-01/a*":       false,
		"refs/heads/fleet/agent-01/a\\b":     false,
		"refs/heads/fleet/agent-01/\xff":     false,
		"refs/heads/fleet/../../config":      false,
		"refs/fleet/snap/../../heads/main/1": false,
	} {
		if got := Takeable(r, own); got != want {
			t.Errorf("Takeable(%q) = %v, want %v", r, got, want)
		}
	}
}
