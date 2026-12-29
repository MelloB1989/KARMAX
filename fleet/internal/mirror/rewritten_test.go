package mirror

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// A branch rewritten at the source moves on the mirror when all it had was on the source before; else it stays and the
// brief says so. Nothing moves to a commit that is not the source's, and no agent's branch moves.
func TestRewrittenBranches(t *testing.T) {
	// Not parallel: fixture sets env with t.Setenv.
	s, canon, _ := fixture(t)
	ctx, m := context.Background(), s.MirrorPath("proj")
	a := gitIn(t, canon, "rev-parse", "HEAD")
	on := func(parent, msg string) string {
		return gitIn(t, canon, "commit-tree", "-p", parent, "-m", msg, a+"^{tree}")
	}
	old := on(on(a, "old 1"), "old 2")
	now := on(a, "new")
	at := func(branch, sha string) {
		t.Helper()
		gitIn(t, canon, "update-ref", "--create-reflog", "-m", "fetch", origin+branch, sha)
	}
	source := map[string]bool{}
	s.FromSource = func(context.Context, string) map[string]bool { return source }
	for _, b := range []string{"moved", "mine", "unsure", "back", "ahead", "fleet/agent-02/x"} {
		at(b, old)
	}
	gitIn(t, canon, "update-ref", heads+"back", old)
	if _, err := s.Out(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	mine := gitIn(t, m, "commit-tree", "-p", old, "-m", "mine", a+"^{tree}")
	gitIn(t, m, "update-ref", heads+"mine", mine)
	gitIn(t, m, "update-ref", heads+"fleet/agent-02/x", old)
	for b, sha := range map[string]string{"moved": now, "mine": now, "unsure": now, "back": a, "fleet/agent-02/x": now} {
		at(b, sha)
		if b != "unsure" {
			source[b+" "+sha] = true
		}
	}
	ahead := on(old, "local")
	gitIn(t, canon, "update-ref", heads+"ahead", ahead)
	source["ahead "+old] = true
	for round := range 2 {
		res, err := s.Out(ctx, "proj")
		if err != nil {
			t.Fatal(err)
		}
		for b, want := range map[string]string{"moved": now, "mine": mine, "unsure": old, "back": a, "ahead": ahead, "fleet/agent-02/x": old, "main": a} {
			if got := gitIn(t, m, "rev-parse", heads+b); got != want {
				t.Errorf("round %d: the mirror's %s is at %s, want %s", round, b, got, want)
			}
		}
		if got := strings.Join(res.Brief, "|"); got != "Branch mine was rewritten on the remote: "+now+"; here is still "+mine+", with 1 commits that were never on the remote." {
			t.Errorf("round %d: brief = %q", round, got)
		}
	}
	if got := gitIn(t, canon, "rev-parse", heads+"back"); got != old {
		t.Errorf("canonical's own branch moved to %s", got)
	}
}

// Before a brief only the base and the named branches go out, however many there are; the rest follow in rounds.
func TestABriefWaitsForNoOtherBranches(t *testing.T) {
	// Not parallel: fixture sets env with t.Setenv.
	s, canon, _ := fixture(t)
	ctx, m := context.Background(), s.MirrorPath("proj")
	a := gitIn(t, canon, "rev-parse", "HEAD")
	refs := ""
	for i := range maxMore + 50 {
		refs += fmt.Sprintf("create %sb%03d %s\n", origin, i, a)
	}
	if _, err := s.gitIn(ctx, canon, refs+"create "+origin+"topic "+a+"\n", "update-ref", "--stdin"); err != nil {
		t.Fatal(err)
	}
	s.Named = func(string) []string { return []string{"topic"} }
	count := func(want int) {
		t.Helper()
		got := strings.Fields(gitIn(t, m, "for-each-ref", "--format=%(refname)", heads))
		if len(got) != want {
			t.Errorf("the mirror has %d branches, want %d", len(got), want)
		}
	}
	for range 2 {
		outs, err := s.SyncFirst(ctx, 0, []string{"proj"})
		if err != nil || outs["proj"].Err != nil || outs["proj"].Ready != a {
			t.Fatal(outs, err)
		}
		count(2)
		if got := gitIn(t, m, "rev-parse", heads+"main", heads+"topic"); got != a+"\n"+a {
			t.Errorf("main and topic are at %q", got)
		}
	}
	for _, want := range []int{2 + maxMore, 2 + maxMore + 50} {
		if outs, err := s.SyncOut(ctx, 0, []string{"proj"}); err != nil || outs["proj"].Err != nil {
			t.Fatal(outs, err)
		}
		count(want)
	}
}

// More names than a round takes that the mirror refuses: the branches behind them get there all the same.
func TestRefusedNamesStarveNoOthers(t *testing.T) {
	// Not parallel: fixture sets env with t.Setenv.
	s, canon, _ := fixture(t)
	ctx, m := context.Background(), s.MirrorPath("proj")
	if _, err := s.Out(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	a := gitIn(t, canon, "rev-parse", "HEAD")
	gitIn(t, m, "update-ref", heads+"a", a) // in the way of each a/...
	refs := ""
	for i := range maxMore + 50 {
		refs += fmt.Sprintf("create %sa/%03d %s\n", origin, i, a)
	}
	for i := range 100 {
		refs += fmt.Sprintf("create %sb%03d %s\n", origin, i, a)
	}
	if _, err := s.gitIn(ctx, canon, refs, "update-ref", "--stdin"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := s.Out(ctx, "proj"); err == nil {
			t.Fatal("the mirror took a/... beside a")
		}
	}
	if got := strings.Fields(gitIn(t, m, "for-each-ref", "--format=%(refname)", heads+"b*")); len(got) != 100 {
		t.Errorf("%d of the 100 good branches are there after 3 rounds", len(got))
	}
}
