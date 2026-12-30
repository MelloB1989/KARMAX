package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A host with its own copies of the repos gets only a repo directly in the code directory, and only one sync.repos
// lists when it lists any: a run, a follow-up or restart (both go through syncOut), a sync round and a restart of
// fleetd all hold to it. A task without a repo, and a host that shares fleetd's code, are as before.
func TestAMirrorHostGetsOnlyListedFlatRepos(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f := lp.f
	ctx := context.Background()
	s := f.links.syncers["pc2"]

	// A nested name: refused, naming the flat repo that exists, and nothing goes.
	_, err := f.Run(ctx, RunRequest{Brief: "go", Repo: "team/proj", Agent: "agent-02", From: "karmax", Task: "T1"}, t0)
	if !errors.Is(err, ErrBadInput) || !strings.Contains(err.Error(), "name it proj") {
		t.Errorf("nested name: %v", err)
	}
	if _, err := f.syncOut(ctx, "agent-02", "team/nothing"); !errors.Is(err, ErrBadInput) || strings.Contains(err.Error(), "name it") {
		t.Errorf("nested name with no flat repo: %v", err)
	}
	if got := relays(lp.boxes["agent-02"]); len(got) != 0 {
		t.Errorf("a brief went: %q", got)
	}
	if _, err := os.Stat(s.MirrorPath("proj")); err == nil {
		t.Error("a nested name made a mirror")
	}
	// No repo: allowed, nothing synced.
	if note, err := f.syncOut(ctx, "agent-02", ""); err != nil || note != "" {
		t.Errorf("no repo: %q %v", note, err)
	}
	// The host shares fleetd's code: a nested name is not this check's business.
	if err := f.hostRefuses("agent-01", "team/proj"); err != nil {
		t.Errorf("shared-code host: %v", err)
	}

	// sync.repos lists other repos: proj never goes, whoever names it.
	f.cfg.Sync.Repos = []string{"other"}
	for _, from := range []string{"karmax", "ram@example.com"} { // the orchestrator, a guest
		_, err := f.Run(ctx, RunRequest{Brief: "go", Repo: "proj", Agent: "agent-02", From: from}, t0)
		if !errors.Is(err, ErrBadInput) || !strings.Contains(err.Error(), "sync.repos") {
			t.Errorf("unlisted, from %s: %v", from, err)
		}
	}
	if _, err := f.syncOut(ctx, "agent-03", "proj"); !errors.Is(err, ErrBadInput) || !strings.Contains(err.Error(), "sync.repos") {
		t.Errorf("unlisted, a follow-up's sync: %v", err)
	}
	// Picked by fleetd: an agent on the host is passed over, with why.
	p := f.pickAmong("proj", "karmax", "", nil, t0)
	for _, c := range p.Candidates {
		if (c.Agent == "agent-02" || c.Agent == "agent-03") && !strings.Contains(c.Why, "sync.repos") {
			t.Errorf("candidate %s: %q", c.Agent, c.Why)
		}
	}
	if p.Agent != "agent-01" {
		t.Errorf("picked %q, want agent-01, on the shared-code host", p.Agent)
	}
	// A repo a task named before, kept across restarts: not synced once sync.repos leaves it out.
	f.remember("pc2", "proj")
	if err := os.MkdirAll(filepath.Dir(f.cfg.LinksFile()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(f.cfg.LinksFile(), []byte(`{"pc2":["proj","other"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f.loadRepos()
	if got := f.repos("pc2"); !slices.Equal(got, []string{"other"}) {
		t.Errorf("repos synced with pc2 after a restart = %q", got)
	}
	if _, err := os.Stat(s.MirrorPath("proj")); err == nil {
		t.Error("an unlisted repo has a mirror")
	}

	// agent-02 moves to kali, which shares fleetd's code: the mirror rule is no longer its.
	a := f.cfg.Agents["agent-02"]
	a.Host = "kali"
	f.cfg.Agents["agent-02"] = a
	if err := f.hostRefuses("agent-02", "proj"); err != nil {
		t.Errorf("moved to a shared-code host: %v", err)
	}
	a.Host = "pc2"
	f.cfg.Agents["agent-02"] = a

	// Listed: it goes.
	f.cfg.Sync.Repos = []string{"proj"}
	if _, err := f.Run(ctx, RunRequest{Brief: "go", Repo: "proj", Agent: "agent-02", From: "karmax", Task: "T2"}, t0); err != nil {
		t.Fatalf("listed: %v", err)
	}
	if got := linkGit(t, s.MirrorPath("proj"), "rev-parse", "main"); got != linkGit(t, lp.canon, "rev-parse", "main") {
		t.Errorf("mirror main = %s", got)
	}
}

// A repo with no commit yet is refused with why, and leaves no brief.
func TestAMirrorHostAndAnEmptyRepo(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f := lp.f
	empty := filepath.Join(f.cfg.Code, "empty")
	if err := os.MkdirAll(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	linkGit(t, empty, "init", "-q", "-b", "main")
	_, err := f.syncOut(context.Background(), "agent-02", "empty")
	if err == nil {
		t.Fatal("an empty repo synced")
	}
	if got := relays(lp.boxes["agent-02"]); len(got) != 0 {
		t.Errorf("a brief went: %q", got)
	}
}

// The mirror carries origin's branches, so that a plain git fetch in the host's checkout shows them as origin/<n>,
// and a local branch of the same name there stays as it was. A local branch of canonical's that is on no remote goes
// only as a task's base or by sync.branches; a named base that diverged from origin's goes beside it as base/<n>, and
// the brief says so.
func TestAMirrorCarriesOriginsBranches(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f, canon := lp.f, lp.canon
	ctx := context.Background()
	up := filepath.Join(lp.tmp, "upstream.git")
	linkGit(t, lp.tmp, "init", "-q", "--bare", up)
	linkGit(t, canon, "remote", "add", "origin", up)
	a := linkGit(t, canon, "rev-parse", "HEAD")
	linkGit(t, canon, "branch", "-q", "release-25")
	linkGit(t, canon, "branch", "-q", "fleet/session/r25")
	linkGit(t, canon, "switch", "-q", "release-25")
	o := linkCommit(t, canon, "origin's release")
	linkGit(t, canon, "push", "-q", "origin", "main", "release-25", "fleet/session/r25")
	linkGit(t, canon, "reset", "-q", "--hard", a)
	l := linkCommit(t, canon, "canonical's own release") // release-25 diverged from origin's
	linkGit(t, canon, "switch", "-q", "main")
	linkGit(t, canon, "branch", "-q", "local-only")
	linkGit(t, canon, "fetch", "-q", "origin")

	if _, err := f.Run(ctx, RunRequest{Brief: "go", Repo: "proj", Agent: "agent-02", From: "karmax", Task: "T1"}, t0); err != nil {
		t.Fatal(err)
	}
	f.syncHost(ctx, "pc2", f.links.syncers["pc2"]) // the other branches go with the round
	m := f.links.syncers["pc2"].MirrorPath("proj")
	heads := linkGit(t, m, "for-each-ref", "--format=%(refname:short)=%(objectname)", "refs/heads/")
	if want := "main=" + a + "\nrelease-25=" + o; heads != want {
		t.Errorf("mirror's branches =\n%s\nwant\n%s", heads, want)
	}

	// The agent's checkout: a local release-25 of its own, then a plain fetch.
	work := lp.work
	linkGit(t, work, "branch", "-q", "release-25", a)
	linkGit(t, work, "fetch", "-q")
	if got := linkGit(t, work, "rev-parse", "origin/release-25", "release-25"); got != o+"\n"+a {
		t.Errorf("after a plain fetch, origin/release-25 and release-25 = %q", got)
	}

	// A task whose base is release-25 (canonical's own, diverged) and one on a fleet/ branch of origin's.
	if err := f.db.OpenTask("T2", "agent-03", "karmax", t0); err != nil {
		t.Fatal(err)
	}
	_ = f.db.SetTaskRepo("T2", "proj")
	_ = f.db.SetTaskStart("T2", "release-25")
	if err := f.db.OpenTask("T3", "agent-03", "karmax", t0); err != nil {
		t.Fatal(err)
	}
	_ = f.db.SetTaskRepo("T3", "proj")
	_ = f.db.SetTaskStart("T3", "fleet/session/r25")
	linkGit(t, canon, "branch", "-q", "fleet/agent-01/x", a) // an agent's own branch, named as a base: it stays
	if err := f.db.OpenTask("T4", "agent-03", "karmax", t0); err != nil {
		t.Fatal(err)
	}
	_ = f.db.SetTaskRepo("T4", "proj")
	_ = f.db.SetTaskStart("T4", "fleet/agent-01/x")
	note, err := f.syncOut(ctx, "agent-03", "proj")
	if err != nil || !strings.Contains(note, "origin/base/release-25 is pc2's own ("+l+")") {
		t.Errorf("note = %q, %v", note, err)
	}
	f.syncHost(ctx, "pc2", f.links.syncers["pc2"])
	heads = linkGit(t, m, "for-each-ref", "--format=%(refname:short)=%(objectname)", "refs/heads/")
	if want := "base/release-25=" + l + "\nfleet/session/r25=" + a + "\nmain=" + a + "\nrelease-25=" + o; heads != want {
		t.Errorf("mirror's branches with named bases =\n%s\nwant\n%s", heads, want)
	}

	// local-only stayed home: the link view says so, and the log once however many rounds.
	if v := f.linkView("pc2"); v == nil || !slices.Contains(v.Held, "proj: local-only") || slices.Contains(v.Held, "proj: release-25") {
		t.Errorf("link view's held = %+v", v)
	}
	var mu sync.Mutex
	var said []string
	f.Log = func(format string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		said = append(said, fmt.Sprintf(format, a...))
	}
	f.syncHost(ctx, "pc2", f.links.syncers["pc2"])
	mu.Lock()
	if n := slices.IndexFunc(said, func(l string) bool { return strings.Contains(l, "local-only") }); n >= 0 {
		t.Errorf("said again: %q", said[n])
	}
	mu.Unlock()
	f.links.mu.Lock()
	logged := f.links.heldLog["pc2/proj/local-only"]
	f.links.mu.Unlock()
	if !logged {
		t.Error("local-only was never said in the log")
	}

	// sync.branches takes a local branch on no remote.
	f.cfg.Sync.Branches = []string{"local-*"}
	f.links.syncers["pc2"].Branches = f.cfg.Sync.Branches
	f.syncHost(ctx, "pc2", f.links.syncers["pc2"])
	if got := linkGit(t, m, "rev-parse", "-q", "--verify", "refs/heads/local-only"); got != a {
		t.Errorf("local-only by pattern = %q", got)
	}
	if v := f.linkView("pc2"); len(v.Held) != 0 {
		t.Errorf("held once sent = %q", v.Held)
	}
}

// agentBranch tells an agent's own fleet/ branch, which never goes to another host, from any other under fleet/.
func TestAgentBranch(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	for b, want := range map[string]bool{
		"fleet/agent-01/x": true, "fleet/agent-01-2/x": true, "fleet/agent-01": false, "fleet/session/release-25": false,
		"fleet/agent-99/x": false, "fleet/agent-01-z/x": false, "main": false, "team/fleet/agent-01/x": false,
	} {
		if got := f.agentBranch(b); got != want {
			t.Errorf("agentBranch(%q) = %v", b, got)
		}
	}
}

// A project whose base is an agent's own branch: the branch never goes to a mirror host (not as the mirror's base,
// not among the named branches), a run there is refused with why rather than started from another base, and the
// project goes on on the branch's own host.
func TestAProjectOnAnAgentsBranchStaysHome(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	lp := newLinkedPool(t, true)
	lp.start(t, true)
	f, canon := lp.f, lp.canon
	ctx := context.Background()
	linkGit(t, canon, "branch", "-q", "fleet/agent-01/base")
	if err := f.db.PutProject(ledger.Project{ID: "p", Repo: "proj", Base: "fleet/agent-01/base", State: ledger.ProjectActive}); err != nil {
		t.Fatal(err)
	}
	_, err := f.Run(ctx, RunRequest{Brief: "go", Repo: "proj", Project: "p", Agent: "agent-02", From: "karmax", Task: "T1", AdminWork: true}, t0)
	if !errors.Is(err, ErrBadInput) || !strings.Contains(err.Error(), "fleet/agent-01/base, an agent's own branch") {
		t.Errorf("run on the mirror host: %v", err)
	}
	if got := relays(lp.boxes["agent-02"]); len(got) != 0 {
		t.Errorf("a brief went: %q", got)
	}
	f.remember("pc2", "proj")
	f.syncHost(ctx, "pc2", f.links.syncers["pc2"])
	if m := f.links.syncers["pc2"].MirrorPath("proj"); linkGit(t, m, "for-each-ref", "refs/heads/fleet/") != "" {
		t.Errorf("an agent's branch reached the mirror: %s", linkGit(t, m, "for-each-ref", "refs/heads/"))
	}
	if _, err := f.Run(ctx, RunRequest{Brief: "go", Repo: "proj", Project: "p", Agent: "agent-01", From: "karmax", Task: "T2", AdminWork: true}, t0); err != nil {
		t.Errorf("run on the branch's own host: %v", err)
	}
}

// The link view lists at most maxHeldShown held branches and counts the rest; the log says each once.
func TestHeldBranchesAreSaidOnceAndCapped(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	var said []string
	f.Log = func(format string, a ...any) { said = append(said, fmt.Sprintf(format, a...)) }
	var held []string
	for i := range maxHeldShown + 3 {
		held = append(held, fmt.Sprintf("b%02d", i))
	}
	f.noteHeld("pc2", "proj", held)
	f.noteHeld("pc2", "proj", held)
	if len(said) != len(held) || !strings.Contains(said[0], "local branch b00 is on no remote") {
		t.Errorf("said %d lines: %q", len(said), said[:min(2, len(said))])
	}
	f.links.mu.Lock()
	got := f.links.held["pc2"]["proj"]
	f.links.mu.Unlock()
	if len(got) != len(held) {
		t.Errorf("held = %q", got)
	}
}

// A project whose base is an agent's own branch keeps getting that base on the agent's own mirror host, for any
// worker there, slots' branches too; another host never gets it.
func TestAnAgentBranchBaseFollowsOnItsOwnHost(t *testing.T) {
	// Not parallel: newLinkedPool sets PATH and git env with t.Setenv.
	for _, base := range []string{"fleet/agent-02/base", "fleet/agent-02-2/base"} {
		t.Run(base, func(t *testing.T) {
			lp := newLinkedPool(t, true)
			lp.start(t, true)
			f, canon := lp.f, lp.canon
			ctx := context.Background()
			linkGit(t, canon, "branch", "-q", base)
			if err := f.db.PutProject(ledger.Project{ID: "p", Repo: "proj", Base: base, State: ledger.ProjectActive}); err != nil {
				t.Fatal(err)
			}
			if _, err := f.Run(ctx, RunRequest{Brief: "go", Repo: "proj", Project: "p", Agent: "agent-03", From: "karmax", Task: "T1", AdminWork: true}, t0); err != nil {
				t.Fatalf("run on the base's own host: %v", err)
			}
			linkGit(t, canon, "switch", "-q", base)
			later := linkCommit(t, canon, "later on the base")
			linkGit(t, canon, "switch", "-q", "main")
			f.syncHost(ctx, "pc2", f.links.syncers["pc2"])
			m := f.links.syncers["pc2"].MirrorPath("proj")
			if got := linkGit(t, m, "rev-parse", "-q", "--verify", "refs/heads/"+base); got != later {
				t.Errorf("mirror's %s = %q, want %s", base, got, later)
			}
			if got := f.mirrorBase("pc3")("proj"); got != "" {
				t.Errorf("another host's base = %q", got)
			}
			if got := f.mirrorBase("pc2")("proj"); got != base {
				t.Errorf("the own host's base = %q", got)
			}
		})
	}
}
