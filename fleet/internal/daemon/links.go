package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hostlink"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/mirror"
)

const (
	syncTimeout      = 2 * time.Minute  // one step of a sync with a host, once it has the host; a sandbox in it ends 10s before
	backTimeout      = 20 * time.Second // how long a report or done waits for its sync back, which goes on behind it
	backTries        = 4                // syncs back of a task's repos before what is missing is reported
	bootstrapTimeout = 2 * time.Hour    // a repo's first push to a host
	syncTries        = 3
	ownGrace         = time.Hour // after its last task closes, an agent's branches still come back
)

// MirrorNotReady is a run held because its repo was never pushed to the
// agent's host: the first push runs in the background, and the run is placed again.
type MirrorNotReady struct {
	Host, Repo string
	Cause      error
}

func (e *MirrorNotReady) Error() string {
	return fmt.Sprintf("%s's mirror of %s is still being made (%v): the run is held; run it again or with --queue", e.Host, e.Repo, e.Cause)
}

func (e *MirrorNotReady) Unwrap() error { return ErrConflict }

// CheckoutNotReady is a run held because the host's checkout lacks its base:
// empty, missing, or never synced. Code is the sandbox's (mirror.Result.NotReady).
type CheckoutNotReady struct {
	Host, Repo, Code string
	Cause            error
}

func (e *CheckoutNotReady) Error() string {
	s := fmt.Sprintf("checkout not ready: %s: %s on %s lacks its base, so the run is held", e.Code, e.Repo, e.Host)
	if e.Cause != nil {
		s += " (" + oneLine(clip(e.Cause.Error(), 200)) + ")"
	}
	return s
}

func (e *CheckoutNotReady) Unwrap() error { return ErrConflict }

// linkState is the hosts fleetd reaches over its own ssh (hostlink) and
// their code mirrors (mirror); empty when no host has link: ssh.
type linkState struct {
	ctx     context.Context
	set     *hostlink.Set
	syncers map[string]*mirror.Syncer
	busy    atomic.Bool
	mu      sync.Mutex
	last    time.Time
	seen    map[string]map[string]bool // host → repos its tasks named, kept in LinksFile
	synced  map[string]time.Time
	syncErr map[string]map[string]string   // host → repo → why its last sync failed
	skipped map[string]string              // host, repo, ref → why the last sync back left it
	booting map[string]bool                // host/repo first pushes under way
	backs   map[string]*backWant           // worker and task → what is still to come back
	told    map[string]bool                // tasks whose failed sync back was reported
	held    map[string]map[string][]string // host → repo → local branches on no remote that did not go
	heldLog map[string]bool                // host/repo/branch already said so in the log
}

// StartLinks starts the ssh link to every host with link: ssh. fleetd calls
// it once, before it serves or ticks.
func (f *Fleet) StartLinks(ctx context.Context) {
	f.initLinks(ctx)
	f.links.set.Start(ctx)
	f.logSources(ctx) // fresh.go
}

// StopLinks waits, at most d, for every link's master to close once
// StartLinks' ctx has ended, so the hosts free its forwards at once.
func (f *Fleet) StopLinks(d time.Duration) {
	if !f.links.set.Wait(d) {
		f.Log("links: not every master closed within %s", d)
	}
}

func (f *Fleet) initLinks(ctx context.Context) {
	l := &f.links
	l.ctx = ctx
	l.set = hostlink.NewSet(f.cfg, func(s hostlink.Status) {
		kind := "fleet.host.link.down"
		if s.Up {
			kind = "fleet.host.link.up"
		}
		d := map[string]any{"host": s.Host, "restarts": s.Restarts}
		if !s.Up {
			d["err"] = s.Err
			f.Log("link to %s is down: %s", s.Host, s.Err)
		} else {
			f.Log("link to %s is up", s.Host)
		}
		f.event(s.Host, kind, "", d)
	})
	l.syncers = map[string]*mirror.Syncer{}
	l.seen, l.synced, l.syncErr = map[string]map[string]bool{}, map[string]time.Time{}, map[string]map[string]string{}
	l.skipped, l.booting = map[string]string{}, map[string]bool{}
	l.backs, l.told = map[string]*backWant{}, map[string]bool{}
	for _, h := range f.cfg.HostNames() {
		if lk, ok := l.set.Link(h); ok {
			lk.Log = f.Log
		}
		sp, ok := hostlink.SpecFor(f.cfg, h)
		switch {
		case !ok:
		case sp.Pinned():
			f.Log("link to %s: host key pinned (%s), checked strictly", h, hostlink.Fingerprint(sp.HostKey))
		case sp.TrustFirstUse:
			f.Log("WARNING: link to %s: ssh.host_key is not set and trust_first_use is: the first key it shows is trusted unchecked and kept in %s; set host_key to pin it", h, sp.KnownHosts)
		default:
			f.Log("WARNING: link to %s: ssh.host_key is not set and trust_first_use is not: the link is refused", h)
		}
	}
	for _, h := range f.cfg.MirrorHosts() {
		sp, ok := hostlink.SpecFor(f.cfg, h)
		if !ok {
			continue
		}
		ssh := f.cfg.Hosts[h].SSH
		l.syncers[h] = &mirror.Syncer{Host: h, Code: f.cfg.Code, RemoteCode: f.cfg.Code, MirrorDir: ssh.MirrorDir,
			CodeUser: ssh.CodeUser, AgentUser: ssh.AgentUser, Remote: sp, Box: f.gitBoxOn(h),
			Owns: f.ownsBranch(h), OwnsTask: f.ownsTask(h), TaskOf: f.branchTask(h), BaseOf: f.mirrorBase(h), FromSource: f.fromSource, Named: f.startBranches, Branches: f.cfg.Sync.Branches, Life: ctx}
		if lk, ok := l.set.Link(h); ok {
			lk.Verify = f.checkUsers(l.syncers[h])
		}
	}
	if len(l.syncers) > 0 {
		f.loadRepos()
	}
}

// gitBoxOn is the sandbox a mirror host runs git in its checkouts in:
// the agents' image, through the host's docker socket, hiding what they never see.
func (f *Fleet) gitBoxOn(host string) mirror.Sandbox {
	b := mirror.Sandbox{Docker: "docker -H " + hostlink.Quote("unix://"+f.cfg.Hosts[host].SSH.DockerSocket), Image: f.cfg.Image}
	for _, p := range f.cfg.HideFromAgents {
		b.Hide = append(b.Hide, filepath.Join(f.cfg.Code, p))
	}
	return b
}

// checkUsers is a mirror host's link-up check: its ssh user, code_user and
// agent_user must be three distinct uids, none of them root.
func (f *Fleet) checkUsers(s *mirror.Syncer) func(context.Context) error {
	return func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		err := s.CheckUsers(ctx)
		if err != nil {
			f.Log("WARNING: link to %s refused: %v", s.Host, err)
		}
		return err
	}
}

// branchAgent is the agent a refs/heads/fleet/<agent>/… branch belongs to.
func branchAgent(ref string) string {
	a, _, _ := strings.Cut(strings.TrimPrefix(ref, "refs/heads/fleet/"), "/")
	return a
}

// branchOf reports whether a fleet/ branch is worker's: named for its
// container (fleet/agent-03/…) or its slot (fleet/agent-03-2/…, as a branch name has no colon).
func branchOf(ref, worker string) bool {
	a := branchAgent(ref)
	return a == identity.Base(worker) || a == strings.ReplaceAll(worker, ":", "-")
}

// branchRule is what a remote agent's brief says its branches are named, so they come back.
func branchRule(worker string) string {
	return fmt.Sprintf("Push your work on branches named fleet/%s/<topic>: only those come back to canonical.", identity.Base(worker))
}

// ownsBranch reports whether a fleet/<agent>/ branch is one of host's agents'
// with a task open, or closed within ownGrace and not parked.
func (f *Fleet) ownsBranch(host string) func(string) bool {
	return func(ref string) bool {
		for _, w := range f.cfg.WorkerNames() {
			if !branchOf(ref, w) || f.worker(w).Host != host {
				continue
			}
			if ts, err := f.db.Tasks(false, w, 1); err == nil && len(ts) > 0 && (ts[0].Closed.IsZero() || time.Since(ts[0].Closed) < ownGrace && ts[0].Outcome != "parked") {
				return true
			}
		}
		return false
	}
}

// ownsTask reports whether a task's agent works on host.
func (f *Fleet) ownsTask(host string) func(string) bool {
	return func(task string) bool {
		t, err := f.db.Task(task)
		if err != nil || t.Agent == "" {
			return false
		}
		w, ok := f.cfg.Worker(t.Agent)
		return ok && w.Host == host
	}
}

// branchTask is the task an agent's branch is rescued under: its slot's current one.
func (f *Fleet) branchTask(host string) func(string) string {
	return func(ref string) string {
		for _, w := range f.cfg.WorkerNames() {
			if branchOf(ref, w) && f.worker(w).Host == host {
				if t := f.State(w).Task; t != "" {
					return t
				}
			}
		}
		return "sync-" + time.Now().UTC().Format("20060102")
	}
}

// mirrorOf is the syncer of a worker's host, if it keeps mirrors.
func (f *Fleet) mirrorOf(worker string) *mirror.Syncer {
	w, ok := f.cfg.Worker(worker)
	if !ok || f.links.syncers == nil {
		return nil
	}
	return f.links.syncers[w.Host]
}

// linkUp reports whether a host's link is up; a host without one is.
func (f *Fleet) linkUp(host string) bool {
	l, ok := f.links.set.Link(host)
	return !ok || l.Up()
}

// linkPending reports whether a host's link has not come up or failed yet:
// its agents are not unreachable, only not reached so far.
func (f *Fleet) linkPending(host string) bool {
	st, ok := f.links.set.Status(host)
	return ok && st.Since.IsZero()
}

func syncable(repo string) bool {
	return repo != "" && !strings.ContainsAny(repo, `/\`) && repo != "." && repo != ".."
}

// hostRefuses is why repo may not go to worker's host (ErrBadInput), nil when it may: a task without a repo, a host
// that shares fleetd's code, or a repo directly in the code directory that sync.repos lists, when it lists any.
func (f *Fleet) hostRefuses(worker, repo string) error {
	host := f.worker(worker).Host
	if repo == "" || !f.cfg.Hosts[host].Mirror() {
		return nil
	}
	if !syncable(repo) {
		why := fmt.Sprintf("repo %q cannot go to %s, a host with its own copy of the code: only a repo directly in the code directory goes there", repo, host)
		if flat := filepath.Base(strings.ReplaceAll(repo, `\`, "/")); syncable(flat) && f.cfg.Sync.Mirrored(flat) {
			if _, err := os.Stat(filepath.Join(f.repoDir(flat), ".git")); err == nil {
				why += "; name it " + flat
			}
		}
		return fmt.Errorf("%w: %s", ErrBadInput, why)
	}
	if !f.cfg.Sync.Mirrored(repo) {
		return fmt.Errorf("%w: repo %q is not in fleet.yaml's sync.repos, so it never goes to %s, a host with its own copy of the code", ErrBadInput, repo, host)
	}
	return nil
}

// syncOut brings the worker's host's mirror of repo up to canonical before it
// is handed a brief, trying three times. A repo the host never had holds the
// run (*MirrorNotReady) while its first push runs in the background; any
// other failure, a stuck base branch included, is a note for the brief.
func (f *Fleet) syncOut(ctx context.Context, worker, repo string) (string, error) {
	note, err := f.syncOutNote(ctx, worker, repo)
	if err != nil || f.mirrorOf(worker) == nil || !syncable(repo) {
		return note, err
	}
	return strings.TrimSpace(note + " " + branchRule(worker)), nil
}

func (f *Fleet) syncOutNote(ctx context.Context, worker, repo string) (string, error) {
	if err := f.hostRefuses(worker, repo); err != nil {
		return "", err
	}
	s := f.mirrorOf(worker)
	if s == nil || repo == "" {
		return "", nil
	}
	f.remember(s.Host, repo)
	var err error
	if !f.linkUp(s.Host) {
		err = errLinkDown
		f.synced(s.Host, repo, "out", mirror.Result{}, err)
	}
	sctx, stop := part(ctx, 2, 0) // the brief needs the rest; fresh.go
	defer stop()
tries:
	for try := 0; err != errLinkDown && try < syncTries; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-sctx.Done():
				break tries
			case <-time.After(time.Duration(try) * 2 * time.Second):
			}
		}
		wctx, cancel := context.WithTimeout(sctx, syncTimeout+time.Minute) // the wait for the host too
		outs, rerr := s.SyncFirst(wctx, syncTimeout, []string{repo})       // the other branches go with the next tick
		cancel()
		res := outs[repo].Result
		if err = rerr; err == nil {
			err = outs[repo].Err
		}
		switch {
		case err == nil && res.NotReady != "":
			err = &CheckoutNotReady{Host: s.Host, Repo: repo, Code: res.NotReady}
		case err == nil && res.BaseSkipped:
			err = stuckBase(res)
		}
		f.synced(s.Host, repo, "out", res, err)
		if err == nil {
			return strings.Join(res.Brief, " "), nil
		}
		if errors.Is(err, mirror.ErrNoBase) {
			return "", &CheckoutNotReady{Host: s.Host, Repo: repo, Code: "no-base", Cause: err}
		}
		if res.BaseSkipped || sctx.Err() != nil || !retryable(err) {
			break
		}
		if _, mt, _ := s.Tips(ctx, repo); mt == "" {
			break
		}
	}
	var nr *CheckoutNotReady
	if errors.As(err, &nr) {
		return "", nr
	}
	tctx, done := part(ctx, 4, 10*time.Second)
	defer done()
	base, mt, ct := s.Tips(tctx, repo)
	switch {
	case base == "":
		return "", &CheckoutNotReady{Host: s.Host, Repo: repo, Code: "no-base", Cause: err}
	case mt == "":
		if err != errLinkDown {
			f.bootstrap(s, repo)
		}
		return "", &MirrorNotReady{Host: s.Host, Repo: repo, Cause: err}
	case err != errLinkDown && s.Ready(repo) == "":
		return "", &CheckoutNotReady{Host: s.Host, Repo: repo, Code: "unsynced", Cause: err}
	case mt == ct:
		return "", nil
	}
	return fmt.Sprintf("origin/%s here is %s, canonical is %s; fetch, and say so if behind (fleetd could not sync it: %s).",
		base, shortSHA(mt), shortSHA(ct), oneLine(clip(err.Error(), 200))), nil
}

var errLinkDown = errors.New("its link is down")

func stuckBase(res mirror.Result) error {
	return fmt.Errorf("origin/%s here is %s and canonical's is %s: not a fast-forward", res.Base, shortSHA(res.Mirror), shortSHA(res.Canon))
}

func retryable(err error) bool {
	var nr *CheckoutNotReady
	return !errors.Is(err, errLinkDown) && !errors.Is(err, hostlink.ErrNoMaster) && !errors.Is(err, mirror.ErrNotACheckout) && !errors.As(err, &nr)
}

// repoBase is the base branch config gives repo: an active project's on it, "" when none.
func (f *Fleet) repoBase(repo string) string {
	ps, err := f.db.Projects(false)
	if err != nil {
		return ""
	}
	for _, p := range ps {
		if p.State == ledger.ProjectActive && p.Repo == repo && p.Base != "" {
			return p.Base
		}
	}
	return ""
}

func shortSHA(sha string) string {
	if sha == "" {
		return "nothing"
	}
	return sha[:min(len(sha), 12)]
}

// bootstrap runs a repo's first push to a host in the background, once at a
// time; a push cut short resumes where it stopped.
func (f *Fleet) bootstrap(s *mirror.Syncer, repo string) {
	key := s.Host + "/" + repo
	f.links.mu.Lock()
	if f.links.booting[key] {
		f.links.mu.Unlock()
		return
	}
	f.links.booting[key] = true
	f.links.mu.Unlock()
	go func() {
		defer func() {
			f.links.mu.Lock()
			delete(f.links.booting, key)
			f.links.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(cmpCtx(f.links.ctx), bootstrapTimeout)
		defer cancel()
		res, err := s.First(ctx, repo)
		f.synced(s.Host, repo, "first push", res, err)
	}()
}

func cmpCtx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

// recordBranches records a fleet/ branch sync back took into canonical as the
// task's branch of the slot it is named for, when that open task has none on
// record: the most recently committed, if several. A branch named for a
// container with several such slots goes to the syncing worker's task alone.
func (f *Fleet) recordBranches(ctx context.Context, host, repo, worker string, ups []mirror.Update) {
	type pick struct {
		branch string
		at     int64
	}
	best := map[string]pick{}
	for _, u := range ups {
		if !strings.HasPrefix(u.Ref, "refs/heads/fleet/") {
			continue
		}
		var tasks []string
		mine := ""
		for _, w := range f.cfg.WorkerNames() {
			if !branchOf(u.Ref, w) || f.worker(w).Host != host {
				continue
			}
			ts, err := f.db.Tasks(false, w, 1)
			if err != nil || len(ts) == 0 || !ts[0].Closed.IsZero() || ts[0].Branch != "" || ts[0].Repo != repo {
				continue
			}
			tasks = append(tasks, ts[0].ID)
			if w == worker {
				mine = ts[0].ID
			}
		}
		if len(tasks) > 1 && branchAgent(u.Ref) == identity.Base(worker) {
			tasks = nil
			if mine != "" {
				tasks = []string{mine}
			}
		}
		if len(tasks) != 1 {
			continue
		}
		out, _ := f.git(ctx, filepath.Join(f.cfg.Code, repo), "show", "-s", "--format=%ct", u.New)
		at, _ := strconv.ParseInt(strings.TrimSpace(out), 10, 64)
		if p, ok := best[tasks[0]]; !ok || at > p.at || at == p.at && u.Ref > "refs/heads/"+p.branch {
			best[tasks[0]] = pick{strings.TrimPrefix(u.Ref, "refs/heads/"), at}
		}
	}
	for task, p := range best {
		if ok, err := f.db.SetTaskBranch(task, p.branch); err != nil {
			f.Log("sync back: record %s for %s: %v", p.branch, task, err)
		} else if ok {
			f.Log("sync back: %s recorded as %s's branch", p.branch, task)
		}
	}
}

// withSyncNotes adds what syncBack has to say to an agent's report.
func withSyncNotes(text string, notes []string) string {
	if len(notes) == 0 {
		return text
	}
	for i, n := range notes {
		notes[i] = oneLine(n)
	}
	return text + syncNoteMark + strings.Join(notes, "\n"+syncNotePrefix)
}

// syncNotePrefix starts each note withSyncNotes adds; syncNoteMark starts the first, under the agent's text.
const (
	syncNotePrefix = "[fleetd] "
	syncNoteMark   = "\n\n" + syncNotePrefix
)

// agentText is a report without the notes withSyncNotes added under it: what the agent wrote.
func agentText(text string) string {
	i := strings.LastIndex(text, syncNoteMark)
	if i < 0 {
		return text
	}
	for _, l := range strings.Split(strings.TrimRight(text[i+2:], " \t\n"), "\n") {
		if !strings.HasPrefix(l, syncNotePrefix) {
			return text // the agent's own text goes on after it
		}
	}
	return text[:i]
}

// oneLine keeps a note to its own line: nothing in it starts another, whatever a reader takes for the end of a line, and
// no control or direction character in it changes how the rest is shown.
func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(strings.ToValidUTF8(s, ""), func(r rune) bool {
		return r != '\t' && unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
	}), " ")
}

// staleTip says when a task's branch in its host's checkout is not canonical's,
// so a result never shows a stale tip silently; "" when they agree.
func (f *Fleet) staleTip(repo, branch, agent string) string {
	s := f.mirrorOf(agent)
	if s == nil || !syncable(repo) || branch == "" || strings.HasPrefix(branch, "-") {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	mt := s.Tip(ctx, repo, branch)
	if mt == "" {
		return ""
	}
	ct, _ := f.git(ctx, filepath.Join(f.cfg.Code, repo), "rev-parse", "-q", "--verify", "refs/heads/"+branch)
	if ct = strings.TrimSpace(ct); ct == mt {
		return ""
	}
	f.links.mu.Lock()
	why := f.links.skipped[s.Host+" "+repo+" refs/heads/"+branch]
	f.links.mu.Unlock()
	if why == "" {
		why = "not synced yet"
	}
	return fmt.Sprintf("%s in %s's checkout is at %s, canonical's at %s: %s", branch, s.Host, shortSHA(mt), shortSHA(ct), why)
}

// repos are the repos kept in sync with a host: sync.repos, else those its tasks named.
func (f *Fleet) repos(host string) []string {
	if len(f.cfg.Sync.Repos) > 0 {
		return append([]string(nil), f.cfg.Sync.Repos...)
	}
	f.links.mu.Lock()
	defer f.links.mu.Unlock()
	var out []string
	for r := range f.links.seen[host] {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

// remember keeps a repo a host's task named, across restarts.
func (f *Fleet) remember(host, repo string) {
	if !syncable(repo) || !f.cfg.Sync.Mirrored(repo) {
		return
	}
	f.links.mu.Lock()
	defer f.links.mu.Unlock()
	if f.links.seen[host][repo] {
		return
	}
	if f.links.seen[host] == nil {
		f.links.seen[host] = map[string]bool{}
	}
	f.links.seen[host][repo] = true
	all := map[string][]string{}
	for h, rs := range f.links.seen {
		for r := range rs {
			all[h] = append(all[h], r)
		}
		sort.Strings(all[h])
	}
	b, _ := json.Marshal(all)
	p := f.cfg.LinksFile()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err == nil {
		err = os.WriteFile(p+".tmp", b, 0o600)
		if err == nil {
			err = os.Rename(p+".tmp", p)
		}
		if err != nil {
			f.Log("links: remember %s for %s: %v", repo, host, err)
		}
	}
}

func (f *Fleet) loadRepos() {
	b, err := os.ReadFile(f.cfg.LinksFile())
	if err != nil {
		return
	}
	var all map[string][]string
	if err := json.Unmarshal(b, &all); err != nil {
		f.Log("links: %s: %v", f.cfg.LinksFile(), err)
		return
	}
	for h, rs := range all {
		if _, ok := f.links.syncers[h]; !ok {
			continue
		}
		f.links.seen[h] = map[string]bool{}
		for _, r := range rs {
			if syncable(r) {
				f.links.seen[h][r] = true
			}
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	return slices.Sorted(maps.Keys(m))
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

func (f *Fleet) synced(host, repo, way string, res mirror.Result, err error) {
	f.syncedAll(host, way, map[string]mirror.Outcome{repo: {Result: res, Err: err}})
}

// syncedAll records a round's outcomes; repos that failed alike share one line of the log.
func (f *Fleet) syncedAll(host, way string, outs map[string]mirror.Outcome) {
	failed := map[string][]string{}
	for _, repo := range sortedKeys(outs) {
		o := outs[repo]
		for _, sk := range o.Skipped {
			f.Log("sync %s %s %s: left %s alone: %s", way, host, repo, sk.Ref, sk.Why)
		}
		for _, n := range append(o.Notes, o.Warnings...) {
			f.Log("sync %s %s %s: %s", way, host, repo, n)
		}
		if o.Err == nil && o.Base != "" && way != "back" { // a push that ran: Base is set
			f.noteHeld(host, repo, o.Held)
		}
		if o.Err != nil {
			why := o.Err.Error()
			var be *mirror.BoxError
			if errors.As(o.Err, &be) {
				why += fmt.Sprintf(": the git sandbox printed: %q", clip(be.Detail, 2000))
			}
			failed[why] = append(failed[why], repo)
		}
	}
	for _, why := range sortedKeys(failed) {
		f.Log("sync %s %s %s: %s", way, host, strings.Join(failed[why], ", "), why)
	}
	f.links.mu.Lock()
	defer f.links.mu.Unlock()
	for repo, o := range outs {
		if o.Err == nil {
			f.links.synced[host] = time.Now()
			delete(f.links.syncErr[host], repo)
			continue
		}
		if f.links.syncErr[host] == nil {
			f.links.syncErr[host] = map[string]string{}
		}
		f.links.syncErr[host][repo] = way + ": " + o.Err.Error()
	}
}

// noteHeld keeps which local branches of repo stayed home from host because no remote has them, for the link view,
// and says each in the log once.
func (f *Fleet) noteHeld(host, repo string, held []string) {
	f.links.mu.Lock()
	defer f.links.mu.Unlock()
	if f.links.held == nil {
		f.links.held, f.links.heldLog = map[string]map[string][]string{}, map[string]bool{}
	}
	if f.links.held[host] == nil {
		f.links.held[host] = map[string][]string{}
	}
	f.links.held[host][repo] = held
	for _, b := range held {
		if k := host + "/" + repo + "/" + b; !f.links.heldLog[k] {
			f.links.heldLog[k] = true
			f.Log("sync out %s %s: local branch %s is on no remote: not sent; name it as a task's base or add it to sync.branches", host, repo, b)
		}
	}
}

// maxHeldShown is how many held branches the link view lists; HeldMore counts the rest.
const maxHeldShown = 20

// failAll is every repo failed for one reason.
func failAll(repos []string, err error) map[string]mirror.Outcome {
	outs := map[string]mirror.Outcome{}
	for _, r := range repos {
		outs[r] = mirror.Outcome{Err: err}
	}
	return outs
}

// tickLinks syncs every mirror both ways every sync.every, in the background,
// and settles what tasks still wait for; a host whose link is down is skipped
// and flagged.
func (f *Fleet) tickLinks(ctx context.Context, now time.Time) {
	l := &f.links
	if len(l.syncers) == 0 || now.Sub(l.last) < f.cfg.Sync.Every || !l.busy.CompareAndSwap(false, true) {
		return
	}
	l.last = now
	ctx = cmpCtx(l.ctx)
	go func() {
		defer l.busy.Store(false)
		var wg sync.WaitGroup
		for h, s := range l.syncers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				f.syncHost(ctx, h, s)
			}()
		}
		wg.Wait()
	}()
}

// syncHost is one tick's round out and round back with a host.
func (f *Fleet) syncHost(ctx context.Context, h string, s *mirror.Syncer) {
	repos, waiting := f.repos(h), f.backsOf(h)
	if !f.linkUp(h) {
		f.syncedAll(h, "out", failAll(repos, errLinkDown))
		f.settleBacks(ctx, s, waiting, nil, errLinkDown)
		return
	}
	round := func(way string, sync func(context.Context, time.Duration, []string) (map[string]mirror.Outcome, error), repos []string) (map[string]mirror.Outcome, error) {
		if len(repos) == 0 {
			return nil, nil
		}
		wctx, cancel := context.WithTimeout(ctx, syncTimeout+time.Duration(len(repos))*10*time.Second)
		defer cancel()
		outs, err := sync(wctx, syncTimeout, repos)
		if err != nil {
			outs = failAll(repos, err)
		}
		for r, o := range outs {
			if way == "out" && o.Err == nil && o.BaseSkipped {
				o.Err = stuckBase(o.Result)
				outs[r] = o
			}
		}
		f.syncedAll(h, way, outs)
		return outs, err
	}
	_, _ = round("out", s.SyncOut, repos)
	for _, w := range waiting {
		for r := range w.repos {
			if !contains(repos, r) {
				repos = append(repos, r)
			}
		}
	}
	outs, err := round("back", s.SyncBack, repos)
	f.settleBacks(ctx, s, waiting, outs, err)
}

// linkView is a host's link health for the Hosts tab; nil for a host without one.
func (f *Fleet) linkView(host string) *fleetapi.HostLink {
	st, ok := f.links.set.Status(host)
	if !ok {
		return nil
	}
	v := &fleetapi.HostLink{Up: st.Up, Since: st.Since, Err: st.Err, Restarts: st.Restarts}
	f.links.mu.Lock()
	v.Synced = f.links.synced[host]
	var errs []string
	for r, e := range f.links.syncErr[host] {
		errs = append(errs, r+": "+e)
	}
	var held []string
	for r, bs := range f.links.held[host] {
		for _, b := range bs {
			held = append(held, r+": "+b)
		}
	}
	f.links.mu.Unlock()
	sort.Strings(held)
	if len(held) > maxHeldShown {
		v.HeldMore, held = len(held)-maxHeldShown, held[:maxHeldShown]
	}
	v.Held = held
	sort.Strings(errs)
	v.SyncErr = strings.Join(errs, "; ")
	return v
}
