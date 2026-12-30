package daemon

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/hostlink"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/mirror"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// A task never starts on old code: before its brief goes out, fleetd fetches the repo's base from its source into its own
// clone, moves refs/remotes/origin/<base> of the shared one there (no branch, no checkout), and names the commit in the brief.
const (
	freshLimit = 60 * time.Second // one fetch, and the wait until the agent's host has its commit
	freshReuse = 60 * time.Second // a fetch younger than this serves again
	freshAgain = 15 * time.Second // between two tries of a source that does not answer
	// FreshHold is how long tasks wait for such a source; a request that starts one stays open for it.
	FreshHold = 10 * time.Minute
	seedLimit = 10 * time.Minute // the first copy of a repo's objects, from the shared clone
	allLimit  = 10 * time.Minute // a fetch of all branches, which nobody waits for
)

type freshState struct {
	mu      sync.Mutex
	wg      sync.WaitGroup
	origins sync.Map // repo → *sync.Mutex
	loaded  bool
	repos   map[string]*freshRepo // "repo base"
	noted   map[string]bool       // repos with no source, logged

	limit, reuse, again, hold time.Duration // the tests'; 0 for the constants
}

// freshRepo is a repo's base as last fetched, and how its source has answered since.
type freshRepo struct {
	SHA     string    `json:"sha"`
	At      time.Time `json:"at"`
	failing time.Time // since when no fetch worked, zero when the last did
	tried   time.Time
	err     error
	running chan struct{}
}

// NotFresh is a task held back because its repo's source does not answer.
type NotFresh struct {
	Repo  string
	Until time.Time // from then on tasks go out with the copy that is here
	Cause error
}

func (e *NotFresh) Error() string {
	return fmt.Sprintf("repo %s could not be refreshed from its source (%s): the task is not started on old code; it goes out with a warning if that lasts until %s",
		e.Repo, reason(e.Cause), e.Until.UTC().Format("15:04 UTC"))
}

func (e *NotFresh) Unwrap() error { return ErrConflict }

// baseAt is the base commit a task is given.
type baseAt struct {
	repo, base, sha string
	at              time.Time // when it was fetched, or how old the copy is when it was not
	why             string    // why it is not fresh, "" when it is
	never           bool      // fleetd never refreshes it: nobody waits for that, and the log has said so
	named           bool      // the branch a task goes on with, not its base
}

// ErrStopping ends the wait for a source when fleetd stops: nothing was started, and whoever asked sends it again.
var ErrStopping = errors.New("fleetd is stopping and nothing was started: run it again")

// errCancelled is a run that somebody cancelled before its agent had the brief.
var errCancelled = fmt.Errorf("%w: cancelled before an agent had it", ErrConflict)

// waitingRun is a run in Run that may have no task on the ledger yet; runMu guards it.
type waitingRun struct {
	stop      context.CancelFunc
	cancelled bool
}

// runWaits lets Cancel find a run by its id until done is called.
func (f *Fleet) runWaits(ctx context.Context, task string) (_ context.Context, w *waitingRun, done func()) {
	ctx, stop := context.WithCancel(ctx)
	w = &waitingRun{stop: stop}
	f.runMu.Lock()
	defer f.runMu.Unlock()
	if f.waiting == nil {
		f.waiting = map[string][]*waitingRun{}
	}
	f.waiting[task] = append(f.waiting[task], w)
	return ctx, w, func() {
		stop()
		f.runMu.Lock()
		defer f.runMu.Unlock()
		f.waiting[task] = slices.DeleteFunc(f.waiting[task], func(o *waitingRun) bool { return o == w })
		if len(f.waiting[task]) == 0 {
			delete(f.waiting, task)
		}
	}
}

// cancelWaiting ends the runs of a task that is not on the ledger; false when there is none, or it is there by now.
func (f *Fleet) cancelWaiting(task string) bool {
	f.runMu.Lock()
	defer f.runMu.Unlock()
	if _, err := f.db.Task(task); !errors.Is(err, sql.ErrNoRows) {
		return false
	}
	for _, w := range f.waiting[task] {
		w.cancelled = true
		w.stop()
	}
	return task != "" && len(f.waiting[task]) > 0
}

func (f *Fleet) isCancelled(w *waitingRun) bool {
	f.runMu.Lock()
	defer f.runMu.Unlock()
	return w.cancelled
}

// reason is an error for a brief: one line, without git's hints, which hide the cause.
func reason(err error) string {
	var kept []string
	for l := range strings.Lines(err.Error()) {
		if before, _, ok := strings.Cut(l, "hint:"); ok {
			l = before
		}
		if l = strings.TrimSpace(l); l != "" {
			kept = append(kept, l)
		}
	}
	return oneLine(clip(strings.Join(kept, " "), 200))
}

// errUnread is a shared clone whose origin could not be read, which says nothing about whether it has one.
var errUnread = errors.New("the clone's origin could not be read")

var errNoSource = errors.New("no source is known for it: set sync.source or sync.sources.<repo> in fleet.yaml")

// source is where a repo's base is fetched from, and which setting says so: sync.source(s), a push remote that is not on
// this machine, or the shared clone's origin. Agents can write that clone's config, so its origin is only read as an
// address, and a token goes only to an address fleet.yaml has.
func (f *Fleet) source(ctx context.Context, repo string) (remote, string, error) {
	if u := f.cfg.Sync.SourceOf(repo); u != "" {
		rem, err := f.sourceAt(repo, u)
		return rem, "sync.source", err
	}
	u, own := f.cfg.Merge.PushRemotes[repo]
	if !own && f.cfg.Merge.PushRemote != nil && urlRepo(*f.cfg.Merge.PushRemote) == repo {
		u = *f.cfg.Merge.PushRemote // one address for every repo: only this one's own is its source
	}
	if _, err := safegit.URLProtocol(u); err == nil && !localURL(u) {
		rem, err := f.pushRemote(repo)
		return rem, "merge.push_remote", err
	}
	out, err := f.git(ctx, f.repoDir(repo), "config", "--default", "", "--get", "remote.origin.url") // no error when it is not set
	if err != nil {
		return remote{}, "", fmt.Errorf("%w: %w", errUnread, err)
	}
	if u = strings.TrimSpace(out); u == "" {
		return remote{}, "", errNoSource
	}
	rem, err := f.sourceAt(repo, u)
	if err != nil && rem.url == "" {
		return remote{}, "", errNoSource
	}
	return rem, "the clone's origin", err
}

// sourceAt is the remote at u; its url is empty when u is no address fleetd fetches from.
func (f *Fleet) sourceAt(repo, u string) (remote, error) {
	if f.merges.fileRemotes && filepath.IsAbs(u) {
		return remote{url: u, proto: "file"}, nil // tests only
	}
	proto, err := safegit.URLProtocol(u)
	if err != nil {
		return remote{}, err
	}
	rem := remote{url: u, proto: proto}
	if conf := f.cfg.ChatFetch; proto == "https" && conf.URL != "" && u == conf.Of(repo) {
		token, err := f.fetchToken()
		if err != nil {
			return rem, err
		}
		if token != "" {
			rem.env = safegit.TokenEnv(u, cmp.Or(conf.TokenUser, "x-access-token"), token)
		}
	}
	return rem, nil
}

// urlRepo is the repo's name at the end of a URL.
func urlRepo(u string) string {
	u = strings.TrimSuffix(strings.TrimRight(u, "/"), ".git")
	return u[strings.LastIndexAny(u, "/:")+1:]
}

// localURL says a remote's URL leads back to this machine.
func localURL(raw string) bool {
	host := ""
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		host = u.Hostname()
	} else if at, _, ok := strings.Cut(raw, ":"); ok {
		host = at[strings.LastIndex(at, "@")+1:]
	}
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

// everyBranch is fetchFresh's base for all branches at once, held under allRef; a branch by its own name may be newer.
const (
	everyBranch = "*"
	allRef      = "refs/fleet/all/"
	seedRef     = "refs/fleet/seed/" // what the shared clone had: objects the source need not send
)

// errNoBranch is a branch that a task was to go on with and its repo's source does not have.
var errNoBranch = fmt.Errorf("%w: the repo's source has no such branch", ErrBadInput)

// noSuchRef says that a fetch failed because the source does not have the branch.
func noSuchRef(err error) bool { return strings.Contains(err.Error(), "couldn't find remote ref") }

// freshRef holds a base in fleetd's clone as this file fetches it; the merge pipeline never reads it.
func freshRef(base string) string { return "refs/fleet/fresh/" + base }

// seen is what fleetd can tell of a repo before it asks its source.
type seen struct {
	base, copied string // the base branch, and its commit in the shared clone; "" for not known
	rem          remote
	bad          error // why the source cannot be asked, as a token that cannot be read
	never        error // why fleetd never refreshes this repo: nothing to wait for
}

// look reads what fleetd knows of a repo; an error is a reading that failed, which may work when tried again.
func (f *Fleet) look(ctx context.Context, repo, project, branch string) (k seen, err error) {
	defer caught(&err)
	ctx, cancel := context.WithTimeout(ctx, cmp.Or(f.fresh.limit, freshLimit)/3)
	defer cancel()
	if !syncable(repo) {
		k.never = errors.New("it is not directly in the code directory")
		return k, nil
	}
	if _, err := os.Stat(filepath.Join(f.repoDir(repo), ".git")); errors.Is(err, fs.ErrNotExist) {
		k.never = errors.New("it is no git repo in fleetd's code directory")
		return k, nil
	} else if err != nil {
		return k, err
	}
	want, err := f.baseGiven(repo, project)
	if err != nil {
		return k, err
	}
	here := &mirror.Syncer{Code: f.cfg.Code, Remote: hostlink.Spec{}, BaseOf: func(string) string { return want }}
	k.base, k.copied, err = here.Base(ctx, repo)
	if want != "" && errors.Is(err, mirror.ErrNoBase) {
		k.base, err = want, nil // the source may have it
	}
	if err == nil {
		err = safegit.CheckBranch(k.base)
	}
	if err != nil {
		return k, fmt.Errorf("its base branch could not be read: %w", err)
	}
	if branch != "" {
		k.base = branch
		if _, k.copied = here.TipsOf(ctx, repo, branch); k.copied == "" { // a fleet/ branch goes to no mirror
			k.copied, _ = f.commitOf(ctx, f.repoDir(repo), "refs/remotes/origin/"+branch)
		}
	}
	k.rem, _, err = f.source(ctx, repo)
	switch {
	case errors.Is(err, errNoSource):
		k.never = errNoSource
	case errors.Is(err, errUnread):
		return k, err
	default:
		k.bad = err
	}
	return k, nil
}

// baseGiven is the base that a project gives repo: the one named, else an active one on it; "" for none.
func (f *Fleet) baseGiven(repo, project string) (string, error) {
	ps, err := f.db.Projects(false)
	if err != nil {
		return "", err
	}
	base := ""
	for _, p := range ps {
		if p.Repo != repo || p.Base == "" {
			continue
		}
		if p.ID == project {
			return p.Base, nil
		}
		if base == "" && p.State == ledger.ProjectActive {
			base = p.Base
		}
	}
	return base, nil
}

// caught makes a panic an error: a task then waits, and goes out with a line that says so, as for any other failure.
func caught(err *error) {
	if p := recover(); p != nil {
		*err = fmt.Errorf("fleetd failed: %v", p)
	}
}

// part bounds one slow step by a share of the time ctx has left, 1/n of it, and by limit when that is not 0. A dispatch
// has dispatchTimeout for all its steps: a quarter of the rest for each freshen (two, or four with a branch), half of what is left for the host's sync and
// a quarter for its wait, so that about a sixth, or a tenth, is left for the brief itself when every one of them hangs.
func part(ctx context.Context, n int, limit time.Duration) (context.Context, context.CancelFunc) {
	if dl, ok := ctx.Deadline(); ok {
		if d := time.Until(dl) / time.Duration(n); limit == 0 || d < limit {
			limit = d
		}
	} else if limit == 0 {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, limit)
}

// freshen fetches a repo's base and says where it is. It returns nil without an error only where no line is due: no repo,
// or sync.fresh is off. Whatever keeps fleetd from knowing the base, its source or the clone here, is one failure: it
// waits, up to hold since the first, and then gives the copy that is here, if it knows that much, with why. A ctx that
// ends before that gets *NotFresh at once: its caller tries again. A branch other than "" is fetched in the base's place.
func (f *Fleet) freshen(ctx context.Context, repo, project, branch string, hold time.Duration) (*baseAt, error) {
	if !f.cfg.Sync.Freshens() || repo == "" {
		return nil, nil
	}
	named := func(b *baseAt) *baseAt {
		if b.named = branch != ""; b.named {
			b.base = branch // also where the repo could not be read
		}
		return b
	}
	for {
		dl, bounded := ctx.Deadline()
		pctx, cancel := part(ctx, 4, 0)
		defer cancel()
		var k seen
		err := f.unreadNow(repo) // a clone where git hangs is not waited for by each task in turn
		if err == nil {
			if k, err = f.look(pctx, repo, project, branch); err != nil {
				f.unread(repo, err, hold)
			}
		}
		if k.never != nil {
			f.noteNever(repo, k.never)
			return named(f.oldCopy(ctx, repo, k, k.never, time.Time{})), nil
		}
		var r freshRepo
		if err != nil {
			r = f.unreadSince(repo, err)
		} else {
			f.wasRead(repo)
			r = f.fetchFresh(pctx, k.rem, k.bad, repo, k.base, hold, bounded, branch != "")
		}
		if r.err == nil {
			return named(&baseAt{repo: repo, base: k.base, sha: r.SHA, at: r.At}), nil
		}
		if branch != "" && noSuchRef(r.err) {
			return nil, fmt.Errorf("%w: %s of %s", errNoBranch, branch, repo)
		}
		if f.stopping() {
			return nil, ErrStopping
		}
		until := r.failing.Add(hold)
		if ctx.Err() != nil {
			return nil, &NotFresh{Repo: repo, Until: until, Cause: r.err}
		}
		if !time.Now().Before(until) {
			return named(f.oldCopy(ctx, repo, k, r.err, r.At)), nil
		}
		if bounded && dl.Before(until) {
			return nil, &NotFresh{Repo: repo, Until: until, Cause: r.err}
		}
		cancel()
		select {
		case <-ctx.Done():
		case <-f.bgCtx().Done():
			return nil, ErrStopping
		case <-time.After(min(cmp.Or(f.fresh.again, freshAgain), time.Until(until))):
		}
	}
}

// oldCopy is what is here of a repo that was not refreshed; last is when it was fetched, else its commit's own time counts.
func (f *Fleet) oldCopy(ctx context.Context, repo string, k seen, why error, last time.Time) *baseAt {
	b := &baseAt{repo: repo, base: k.base, sha: k.copied, at: last, why: reason(why), never: k.never != nil}
	if last.IsZero() && k.copied != "" {
		var out string
		err := func() (err error) {
			defer caught(&err)
			ctx, cancel := part(ctx, 8, 5*time.Second)
			defer cancel()
			out, err = f.git(ctx, f.repoDir(repo), "show", "-s", "--format=%ct", k.copied)
			return err
		}()
		if n, perr := strconv.ParseInt(strings.TrimSpace(out), 10, 64); err == nil && perr == nil {
			b.at = time.Unix(n, 0)
		}
	}
	return b
}

// noteNever says once in the log that a repo is never refreshed.
func (f *Fleet) noteNever(repo string, why error) {
	s := &f.fresh
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.noted == nil {
		s.noted = map[string]bool{}
	}
	if !s.noted[repo] {
		s.noted[repo] = true
		f.Log("WARNING: repo %s is not refreshed before its tasks: %v", repo, why)
	}
}

// unreadNow is why fleetd could not read a repo here a moment ago, nil when it could or has not tried.
func (f *Fleet) unreadNow(repo string) error {
	s := &f.fresh
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.repos[repo+" "]; r != nil && time.Since(r.tried) < cmp.Or(s.again, freshAgain) {
		return r.err
	}
	return nil
}

// unreadSince is the failure to read a repo here, as noted by unread.
func (f *Fleet) unreadSince(repo string, err error) freshRepo {
	f.fresh.mu.Lock()
	defer f.fresh.mu.Unlock()
	if r := f.fresh.repos[repo+" "]; r != nil {
		return *r
	}
	return freshRepo{err: err, failing: time.Now()} // somebody else could read it just now
}

// unread notes that fleetd could not read a repo here, as a fetch that failed; wasRead that it can again. A failure from
// before a lull says nothing now: tasks wait again.
func (f *Fleet) unread(repo string, err error, hold time.Duration) {
	s := &f.fresh
	s.mu.Lock()
	defer s.mu.Unlock()
	f.loadFresh()
	r := s.repos[repo+" "]
	if r == nil {
		r = &freshRepo{}
		s.repos[repo+" "] = r
	}
	if time.Since(r.tried) > max(hold, time.Minute) {
		r.failing = time.Time{}
	}
	r.tried = time.Now()
	r.fail(err)
}

func (f *Fleet) wasRead(repo string) {
	f.fresh.mu.Lock()
	defer f.fresh.mu.Unlock()
	delete(f.fresh.repos, repo+" ")
}

// freshStart is freshen of a task's base and then, when the task goes on with an existing branch, of that.
func (f *Fleet) freshStart(ctx context.Context, repo, project, branch string) (base, named *baseAt, err error) {
	hold := cmp.Or(f.fresh.hold, FreshHold)
	if base, err = f.freshen(ctx, repo, project, "", hold); err == nil && branch != "" {
		named, err = f.freshen(ctx, repo, project, branch, hold)
	}
	return base, named, err
}

// freshenAll fetches all branches of a repo's source, by itself: no task waits for it, or fails with it.
func (f *Fleet) freshenAll(repo string) {
	f.goPass(&f.fresh.wg, func(ctx context.Context) {
		rem, _, err := f.source(ctx, repo)
		if err != nil {
			return // the base's fetch says so
		}
		if r := f.fetchFresh(ctx, rem, nil, repo, everyBranch, 0, false, false); r.err != nil {
			f.Log("repo %s: its other branches were not all refreshed: %s", repo, reason(r.err))
		}
	})
}

// inTheWay are the refs of dir under prefix that keep it from having one named branch: git has no "a" beside "a/b".
func (f *Fleet) inTheWay(ctx context.Context, dir, prefix, branch string) ([]string, error) {
	args := []string{"for-each-ref", "--format=%(refname)", prefix + branch}
	above := map[string]bool{}
	for i, c := range branch {
		if c == '/' {
			above[prefix+branch[:i]] = true
			args = append(args, prefix+branch[:i])
		}
	}
	out, err := f.git(ctx, dir, args...)
	var got []string
	for _, r := range strings.Fields(out) {
		if above[r] || strings.HasPrefix(r, prefix+branch+"/") {
			got = append(got, r)
		}
	}
	return got, err
}

// aside says which old branch in the shared clone keeps b's from having its name there; "" for none.
func (f *Fleet) aside(ctx context.Context, b *baseAt) string {
	refs, err := f.inTheWay(ctx, f.repoDir(b.repo), "refs/remotes/origin/", b.base)
	if err != nil || len(refs) == 0 {
		return ""
	}
	return strings.TrimPrefix(refs[0], "refs/remotes/origin/")
}

// unreachable is why the commit of a branch cannot get to the worker's host, "" when it can.
func (f *Fleet) unreachable(ctx context.Context, worker string, b *baseAt) string {
	s := f.mirrorOf(worker)
	if s == nil || b.sha == "" {
		return ""
	}
	if f.agentBranch(b.base) {
		if tip, err := f.commitOf(ctx, f.repoDir(b.repo), "refs/fleet/checkouts/"+s.Host+"/heads/"+b.base); err == nil {
			if _, err := f.git(ctx, f.repoDir(b.repo), "merge-base", "--is-ancestor", b.sha, tip); err == nil {
				return "" // one of that host's own agents made it
			}
		}
		return "agents' fleet/ branches are not sent to other hosts"
	}
	if old := f.aside(ctx, b); old != "" {
		return "the old branch " + old + " in the shared clone is in the way of its name"
	}
	return ""
}

// startBranches is mirror.Syncer's Named: the branches of repo that open tasks go on with, but for an agent's own
// fleet/<agent>/ branches, which never go to another host. Any other fleet/ branch (origin's fleet/session/…) goes.
func (f *Fleet) startBranches(repo string) []string {
	bs, err := f.db.StartBranches(repo)
	f.logErr("the branches of tasks on "+repo, err)
	return slices.DeleteFunc(bs, f.agentBranch)
}

// awayFromHome reports whether branch is an agent's own and worker is on a mirror host other than that agent's.
func (f *Fleet) awayFromHome(worker, branch string) bool {
	s := f.mirrorOf(worker)
	return s != nil && f.agentBranch(branch) && f.branchHost(branch) != s.Host
}

// branchHost is the host of the agent whose own branch this is (agentBranch), "" for any other branch.
func (f *Fleet) branchHost(branch string) string {
	if !f.agentBranch(branch) {
		return ""
	}
	a, _, _ := strings.Cut(strings.TrimPrefix(branch, "fleet/"), "/")
	if _, ok := f.cfg.Agents[a]; !ok {
		a = a[:strings.LastIndexByte(a, '-')] // agentBranch: fleet/<agent>-<slot>/
	}
	return f.cfg.Agents[a].Host
}

// mirrorBase is mirror.Syncer's BaseOf for host: repoBase, but an agent's own branch only on that agent's host; on
// any other the mirror keeps the repo's default branch, and a task on that base is refused there (handout).
func (f *Fleet) mirrorBase(host string) func(repo string) string {
	return func(repo string) string {
		if b := f.repoBase(repo); !f.agentBranch(b) || f.branchHost(b) == host {
			return b
		}
		return ""
	}
}

// agentBranch reports whether branch is an agent's: fleet/<agent>/… or fleet/<agent>-<slot>/… of an agent
// fleet.yaml lists.
func (f *Fleet) agentBranch(branch string) bool {
	rest, ok := strings.CutPrefix(branch, "fleet/")
	a, _, sub := strings.Cut(rest, "/")
	if !ok || !sub {
		return false
	}
	if _, ok := f.cfg.Agents[a]; ok {
		return true
	}
	if i := strings.LastIndexByte(a, '-'); i > 0 {
		if _, err := strconv.Atoi(a[i+1:]); err == nil {
			_, ok := f.cfg.Agents[a[:i]]
			return ok
		}
	}
	return false
}

// fromSource is mirror.Syncer's FromSource: what fleetd's clone has from the repo's source.
func (f *Fleet) fromSource(ctx context.Context, repo string) map[string]bool {
	out, err := f.git(ctx, f.cloneDir(repo), "for-each-ref", "--format=%(refname) %(objectname)", freshRef(""), allRef)
	if err != nil {
		return nil
	}
	got := map[string]bool{}
	for l := range strings.Lines(out) {
		l = strings.TrimSpace(l)
		got[strings.TrimPrefix(strings.TrimPrefix(l, freshRef("")), allRef)] = true
	}
	return got
}

// fetchFresh is one fetch of a repo's base, shared by all who ask meanwhile; its answer serves for freshReuse, a failure
// for freshAgain. It takes at most freshLimit; brief callers do not wait on a source that fails, unless it has for hold:
// their task would go out on the old copy, so the newest try decides.
func (f *Fleet) fetchFresh(ctx context.Context, rem remote, bad error, repo, base string, hold time.Duration, brief, named bool) freshRepo {
	s, key := &f.fresh, repo+" "+base
	limit, again := cmp.Or(s.limit, freshLimit), cmp.Or(s.again, freshAgain)
	if base == everyBranch {
		limit, again = allLimit, allLimit
	}
	s.mu.Lock()
	f.loadFresh()
	r := s.repos[key]
	if r == nil {
		r = &freshRepo{}
		s.repos[key] = r
	}
	if r.running == nil {
		// A named branch is often pushed right before its task: what was there, or was not, a moment ago does not serve.
		young := r.SHA != "" && r.err == nil && !named && time.Since(r.At) < cmp.Or(s.reuse, freshReuse)
		if young || r.err != nil && !(named && noSuchRef(r.err)) && time.Since(r.tried) < again {
			defer s.mu.Unlock()
			return *r
		}
		done := make(chan struct{})
		r.running = done
		r.tried = time.Now()
		if !f.goPass(&s.wg, func(bg context.Context) {
			sha, err := "", bad
			if err == nil {
				err = func() (err error) {
					defer caught(&err)
					bg, cancel := context.WithTimeout(bg, limit+seedLimit)
					defer cancel()
					sha, err = f.pullFresh(bg, rem, repo, base, limit)
					return err
				}()
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			defer close(done)
			r.running, r.tried = nil, time.Now()
			if err != nil {
				r.fail(err)
				return
			}
			r.SHA, r.At, r.err, r.failing = sha, r.tried, nil, time.Time{}
			f.saveFresh()
		}) {
			r.running = nil
			r.fail(errors.New("fleetd is stopping"))
			defer s.mu.Unlock()
			return *r
		}
	}
	if brief && r.err != nil && time.Since(r.failing) < hold {
		defer s.mu.Unlock()
		return *r
	}
	done := r.running
	s.mu.Unlock()
	t := time.NewTimer(limit)
	defer t.Stop()
	var why error
	select {
	case <-done:
	case <-ctx.Done():
		why = ctx.Err()
	case <-t.C:
		why = fmt.Errorf("no answer in %s", limit)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if why != nil && r.running == done {
		if ctx.Err() == nil {
			r.fail(why)
		}
		got := *r
		got.err, got.failing = why, cmp.Or(r.failing, time.Now())
		return got
	}
	return *r
}

// fail notes a try that failed. The caller holds the lock.
func (r *freshRepo) fail(err error) {
	r.err = err
	if r.failing.IsZero() {
		r.failing = time.Now()
	}
}

// pullFresh fetches the base into fleetd's clone and moves origin/<base> of the shared clone to it, and nothing else there.
func (f *Fleet) pullFresh(ctx context.Context, rem remote, repo, base string, limit time.Duration) (string, error) {
	dir, err := f.cloneOf(ctx, repo)
	if err != nil {
		return "", err
	}
	ref, seed := freshRef(base), seedRef+base
	specs := []string{"+refs/heads/" + base + ":" + ref}
	seeds := []string{"+refs/remotes/origin/" + base + ":" + seed}
	if base == everyBranch {
		ref = allRef + base
		specs = []string{"+refs/heads/*:" + ref, "^refs/heads/fleet/*"} // agents' branches are theirs
		seeds = append(seeds, "^refs/remotes/origin/fleet/*")
	}
	if had, err := f.git(ctx, dir, "for-each-ref", "--count=1", "--format=%(refname)", strings.TrimSuffix(ref, "/*"), strings.TrimSuffix(seed, "/*")); err == nil && strings.TrimSpace(had) == "" || base == everyBranch && !strings.Contains(had, allRef) { // most of it is here already: the source is asked for the rest
		sctx, cancel := context.WithTimeout(ctx, seedLimit)
		_, _ = f.git(sctx, dir, fetchArgs("file", f.repoDir(repo), seeds...)...)
		cancel()
	}
	if base != everyBranch { // a branch that is gone at the source, by a name that this one's needs or is needed by
		old, err := f.inTheWay(ctx, dir, freshRef(""), base)
		for _, r := range old {
			if err == nil {
				_, err = f.git(ctx, dir, "update-ref", "-d", r)
			}
		}
		if err != nil {
			return "", err
		}
	}
	fctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	began := time.Now()
	args := fetchArgs(rem.proto, rem.url, specs...)
	if base == everyBranch { // a branch gone at the source may stand in the way of a new one's name
		args = slices.Insert(args, slices.Index(args, "fetch")+1, "--prune")
	}
	if _, err := f.remoteGit(fctx, dir, rem, args...); err != nil {
		if fctx.Err() != nil {
			return "", fmt.Errorf("no answer in %s", limit)
		}
		if len(rem.env) > 0 {
			_, token, _ := strings.Cut(rem.env[2], "Basic ")
			plain, _ := base64.StdEncoding.DecodeString(token)
			_, pw, _ := strings.Cut(string(plain), ":")
			err = hide(err, pw, token)
		}
		return "", err
	}
	if base == everyBranch {
		return base, f.advanceAll(ctx, repo, began)
	}
	sha, err := f.commitOf(ctx, dir, ref)
	if err != nil {
		return "", err
	}
	mu := f.originLock(repo)
	mu.Lock()
	defer mu.Unlock()
	if err = f.advanceOrigin(ctx, repo, base, ref); err != nil && f.aside(ctx, &baseAt{repo: repo, base: base}) != "" {
		// The shared clone is not pruned: it gets the commit under a name of fleetd's own, and the brief says so.
		_, err = f.git(ctx, f.repoDir(repo), fetchArgs("file", dir, "+"+ref+":refs/fleet/start/"+sha)...)
	}
	return sha, err
}

// originLock keeps the moves of a shared clone's origin/ branches by this file apart.
func (f *Fleet) originLock(repo string) *sync.Mutex {
	mu, _ := f.fresh.origins.LoadOrStore(repo, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// advanceAll moves the shared clone's origin/ branches to what a fetch of all that began then got. Those that are
// fetched by name since, and the projects' bases, which merges move too, are left out: what it got may be older.
func (f *Fleet) advanceAll(ctx context.Context, repo string, began time.Time) error {
	mu := f.originLock(repo)
	mu.Lock()
	defer mu.Unlock()
	not := map[string]bool{}
	ps, err := f.db.Projects(false)
	if err != nil {
		return err
	}
	for _, p := range ps {
		if p.Repo == repo && p.Base != "" {
			not[p.Base] = true
		}
	}
	f.fresh.mu.Lock()
	for k, r := range f.fresh.repos {
		if name, b, _ := strings.Cut(k, " "); name == repo && b != everyBranch && (r.running != nil || r.At.After(began)) {
			not[b] = true
		}
	}
	f.fresh.mu.Unlock()
	specs := []string{"+" + allRef + "*:refs/remotes/origin/*"}
	for _, b := range sortedKeys(not) {
		specs = append(specs, "^"+allRef+b)
	}
	_, err = f.git(ctx, f.repoDir(repo), fetchArgs("file", f.cloneDir(repo), specs...)...)
	return err
}

func (f *Fleet) freshFile() string { return filepath.Join(f.cfg.StateDir, "links", "fresh.json") }

// loadFresh reads what an earlier fleetd fetched, for its age alone. The caller holds the lock.
func (f *Fleet) loadFresh() {
	s := &f.fresh
	if s.loaded {
		return
	}
	s.loaded, s.repos = true, map[string]*freshRepo{}
	if b, err := os.ReadFile(f.freshFile()); err == nil {
		if err := json.Unmarshal(b, &s.repos); err != nil || s.repos == nil {
			s.repos = map[string]*freshRepo{}
		}
	}
	for k, r := range s.repos {
		if r == nil {
			delete(s.repos, k)
		}
	}
}

// saveFresh keeps what was fetched and when. The caller holds the lock.
func (f *Fleet) saveFresh() {
	kept := map[string]*freshRepo{}
	for k, r := range f.fresh.repos {
		if r.SHA != "" {
			kept[k] = r
		}
	}
	b, err := json.Marshal(kept)
	p := f.freshFile()
	if err == nil {
		err = os.MkdirAll(filepath.Dir(p), 0o700)
	}
	if err == nil {
		err = os.WriteFile(p+".tmp", b, 0o600)
	}
	if err == nil {
		err = os.Rename(p+".tmp", p)
	}
	f.logErr("when repos were fetched", err)
}

func age(at time.Time) string {
	if at.IsZero() {
		return "of unknown age"
	}
	return fmt.Sprintf("%d hours old", int(time.Since(at).Hours()))
}

// where says the base's commit, and how fresh it is.
func (b *baseAt) where() string {
	what := "base"
	if b.named {
		what = "branch"
	}
	at := fmt.Sprintf("%s %s is at commit %s", what, b.base, b.sha)
	if b.sha == "" {
		at = "fleetd does not know the commit of its " + what + " " + cmp.Or(b.base, "branch")
	}
	switch {
	case b.why == errNoSource.Error():
		return fmt.Sprintf("Repo %s: no source known for this repo, so it was not refreshed, this copy is %s: %s.", b.repo, age(b.at), at)
	case b.never:
		return fmt.Sprintf("Repo %s was not refreshed, this copy is %s: %s (%s).", b.repo, age(b.at), at, b.why)
	case b.why != "":
		return fmt.Sprintf("Repo %s could not be refreshed, this copy is %s: %s (%s).", b.repo, age(b.at), at, b.why)
	}
	return fmt.Sprintf("Repo %s: %s, fetched from its source at %s.", b.repo, at, b.at.UTC().Format("2006-01-02 15:04:05 UTC"))
}

// line is what the brief of a task that from gave says of its repo; there is always one.
func (b *baseAt) line(from string) string {
	this, its := "this commit", "its base"
	if b.named {
		this, its = "the commit of branch "+b.base, "branch "+b.base
	}
	do := " Start your worktree from exactly " + this + "; if git does not know it yet, fetch again for up to 5 minutes, then stop and tell " + from + "."
	if b.sha == "" {
		do = " Fetch the repo yourself and start your worktree from the newest commit of " + its + "; if you cannot, stop and tell " + from + "."
	}
	return b.where() + do + " Before your last report fetch again and merge the base in if it moved."
}

// handout makes a task's repo fresh, on the agent's host too, right before the agent gets it, and returns what fleetd
// says of it in the brief: a line on every way out that hands the task on. Only a guest's sandbox and fleetd's own
// reviews, which name their commits, get the host's sync alone. A branch the task is to go on with and that is gone, or
// cannot get to the worker's host, is an error with must; else the task goes on from the base, and the line says why.
func (f *Fleet) handout(ctx context.Context, worker, repo, project, task, from string, must bool, now time.Time) (string, error) {
	branch, err := f.db.TaskStart(task)
	if err != nil {
		return "", err // not started from the base when it may be to go on with a branch
	}
	off := ""           // why the task does not start from its branch
	var base, b *baseAt // b is what the task starts from: its branch, else the base
	if given, _ := f.baseGiven(repo, project); f.awayFromHome(worker, given) {
		return "", fmt.Errorf("%w: the base of %s's project on %s is %s, an agent's own branch, which does not go to %s's host; name an agent on the branch's own host, or push it under another name and make that the base",
			ErrBadInput, task, repo, given, worker)
	}
	if from != fleetdAgent && !f.Sandbox(worker) {
		base, b, err = f.freshStart(ctx, repo, project, branch)
		if errors.Is(err, errNoBranch) && !must {
			b, err = nil, nil
			off = "Branch " + branch + " is no longer at the repo's source, so this names the base instead."
		}
		if err != nil {
			return "", err
		}
		if b != nil && b.named {
			if why := f.unreachable(ctx, worker, b); why != "" && must {
				return "", fmt.Errorf("%w: branch %s cannot get to %s's host: %s. Name an agent on fleetd's own machine, or push the branch under another name", ErrBadInput, branch, worker, why)
			} else if why != "" {
				off = "Branch " + branch + " cannot get to this host (" + why + "), so this names the base instead."
			}
		}
		if off != "" {
			branch = ""
		}
		if base != nil && base.why == "" {
			f.freshenAll(repo)
		}
		if branch == "" {
			b = base
		}
	}
	note, err := f.syncOut(ctx, worker, repo)
	if err != nil || b == nil {
		if err == nil && branch != "" {
			note = strings.TrimSpace("Go on with branch " + branch + "; fleetd did not refresh it. " + note)
		}
		return note, err
	}
	line := b.line(from)
	if b.named {
		line = base.where() + " " + line
	}
	if off != "" {
		line = off + " " + line
	}
	if f.mirrorOf(worker) == nil && b.why == "" {
		if old := f.aside(ctx, b); old != "" {
			line += " The shared clone still has the old branch " + old + ", so " + b.base + " has no name there and a fetch does not bring it: use the commit's id, which is there."
		}
	}
	if b.sha != "" && !f.hostGets(ctx, worker, b) {
		line += " Your host's copy does not have this commit yet."
	}
	_, was, err := f.db.TaskBase(task)
	f.logErr("the base of "+task, err)
	f.logErr("the base of "+task, f.db.SetTaskBase(task, b.base, b.sha))
	if b.why != "" && !b.never && (b.sha == "" || was != b.sha) {
		f.Log("WARNING: task %s went to %s on a copy that may be old. %s", task, worker, b.where())
		if err := f.deliverMsg(ctx, fleetdAgent, from, own(syncNotePrefix+"Task "+task+" went to "+worker+" on a copy that may be old. "+b.where()), task, ledger.KindProgress, now, true); err != nil {
			if held := (*Held)(nil); !errors.As(err, &held) {
				f.Log("tell %s that %s started on an old copy: %v", from, task, err)
			}
		}
	}
	return strings.TrimSpace(line + " " + note), nil
}

// hostGets syncs the worker's host until its mirror has the commit, for at most freshLimit; true where there is no mirror.
func (f *Fleet) hostGets(ctx context.Context, worker string, b *baseAt) bool {
	s := f.mirrorOf(worker)
	if s == nil {
		return true
	}
	ctx, cancel := part(ctx, 4, cmp.Or(f.fresh.limit, freshLimit))
	defer cancel()
	end, _ := ctx.Deadline()
	has := func(tip string) bool {
		if tip == "" || tip == b.sha {
			return tip != ""
		}
		_, err := f.git(ctx, f.repoDir(b.repo), "merge-base", "--is-ancestor", b.sha, tip)
		return err == nil
	}
	for {
		there, here := s.TipsOf(ctx, b.repo, b.base)
		if has(there) {
			return true
		}
		if !has(here) || !f.linkUp(s.Host) || !time.Now().Add(2*time.Second).Before(end) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(2 * time.Second):
		}
		sctx, cancel := context.WithDeadline(ctx, end)
		_, err := f.syncOutNote(sctx, worker, b.repo)
		cancel()
		if err != nil {
			return false
		}
		if now, _ := s.TipsOf(ctx, b.repo, b.base); now != "" && now == there {
			return false // a sync leaves it where it is
		}
	}
}

// baseNotes says of a report's branches that they lack the base commit their task was given, or that fleetd cannot tell.
func (f *Fleet) baseNotes(ctx context.Context, from, text string, now time.Time) []string {
	task := f.reportTask(from, now)
	if task == "" {
		return nil
	}
	t, err := f.db.Task(task)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	base, sha := "", ""
	if err == nil {
		base, sha, err = f.db.TaskBase(task)
	}
	if err != nil {
		return []string{"whether its branch contains the base commit this task was given could not be checked: " + reason(err)}
	}
	if sha == "" {
		return nil // it was given none, and its brief said so
	}
	branches := branchesIn(text, from)
	if len(branches) == 0 && t.Branch != "" {
		branches = []string{t.Branch}
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	dir := f.repoDir(t.Repo)
	var notes []string
	for _, br := range branches {
		tip, err := f.commitOf(ctx, dir, "refs/heads/"+br)
		if err != nil {
			tip, err = f.commitOf(ctx, dir, "refs/remotes/origin/"+br)
		}
		lacks := ""
		if err == nil { // counted, as an exit code may be the git sandbox's
			lacks, err = f.git(ctx, dir, "rev-list", "--count", "--max-count=1", sha, "^"+tip)
		}
		switch {
		case err == nil && strings.TrimSpace(lacks) == "0":
		case err == nil:
			notes = append(notes, fmt.Sprintf("%s does not contain the base commit this task was given (%s at %s): it was not started from it.", br, base, sha))
		default:
			notes = append(notes, fmt.Sprintf("whether %s contains the base commit this task was given (%s at %s) could not be checked: %s", br, base, sha, reason(err)))
		}
	}
	return notes
}

// leadBases fetches the repos of a project and tells its lead where their bases are, "" when there is nothing to tell.
func (f *Fleet) leadBases(ctx context.Context, p ledger.Project) string {
	ctx, cancel := part(ctx, 1, 2*cmp.Or(f.fresh.limit, freshLimit)) // a pass may hold the project's lock meanwhile
	defer cancel()
	repos := []string{p.Repo}
	ts, err := f.db.PlanTasks(p.ID, "")
	f.logErr("the repos of project "+p.ID, err)
	for _, t := range ts {
		if t.Repo != "" && !slices.Contains(repos, t.Repo) {
			repos = append(repos, t.Repo)
		}
	}
	said := make([]string, len(repos))
	var wg sync.WaitGroup
	for i, r := range repos {
		wg.Go(func() {
			b, err := f.freshen(ctx, r, p.ID, "", 0)
			switch {
			case err != nil:
				said[i] = fmt.Sprintf("Repo %s could not be refreshed (%s): fetch it yourself before you plan.", r, reason(err))
			case b != nil:
				said[i] = b.where()
			}
		})
	}
	wg.Wait()
	said = slices.DeleteFunc(said, func(s string) bool { return s == "" })
	if len(said) == 0 {
		return ""
	}
	return strings.Join(said, " ") + " Plan from these commits (origin's base), not from what is checked out in the folder you opened in."
}

// sourceView is a repo's source and when it was last fetched, for a person to read.
func (f *Fleet) sourceView(ctx context.Context, repo, base string) (source string, at time.Time) {
	if !f.cfg.Sync.Freshens() {
		return "not refreshed (sync.fresh is false)", at
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second) // a view does not wait for a git that hangs
	defer cancel()
	rem, from, err := f.source(ctx, repo)
	switch {
	case errors.Is(err, errNoSource):
		source = "no source known for this repo"
	case err != nil:
		source = from + ": " + oneLine(err.Error())
	default:
		source = rem.url + " (" + from + ")"
	}
	f.fresh.mu.Lock()
	defer f.fresh.mu.Unlock()
	f.loadFresh()
	if r := f.fresh.repos[repo+" "+base]; r != nil {
		at = r.At
	}
	return source, at
}

// logSources says at fleetd's start where each repo it knows of is fetched from, and how old its copy is.
func (f *Fleet) logSources(ctx context.Context) {
	if !f.cfg.Sync.Freshens() {
		f.Log("sync.fresh is false: repos are not refreshed before a task")
		return
	}
	known := map[string]bool{}
	f.fresh.mu.Lock()
	f.loadFresh()
	for k := range f.fresh.repos {
		known[k] = true
	}
	f.fresh.mu.Unlock()
	if ps, err := f.db.Projects(false); err == nil {
		for _, p := range ps {
			known[p.Repo+" "+p.Base] = true
		}
	}
	for _, k := range sortedKeys(known) {
		repo, base, _ := strings.Cut(k, " ")
		if !syncable(repo) || base == everyBranch {
			continue
		}
		source, at := f.sourceView(ctx, repo, base)
		last := "never fetched"
		if !at.IsZero() {
			last = "last fetched " + at.UTC().Format("2006-01-02 15:04 UTC") + ", " + age(at)
		}
		f.Log("repo %s, branch %s: source %s, %s", repo, base, source, last)
	}
}
