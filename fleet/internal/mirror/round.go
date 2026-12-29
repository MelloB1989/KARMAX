package mirror

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Outcome is what a round did for one repo. Shared: more than one caller asked for it.
type Outcome struct {
	Result
	Err    error
	Shared bool
}

// SlowError is a host that did not answer in time.
type SlowError struct {
	Host  string
	After time.Duration
	Err   error
}

func (e *SlowError) Error() string {
	return fmt.Sprintf("no output from %s in %s", e.Host, max(e.After.Round(time.Second), time.Second))
}

func (e *SlowError) Unwrap() error { return e.Err }

// maxSlow is how many steps of a round may time out before the rest of its repos fail with them.
const maxSlow = 2

const (
	wayOut = iota
	wayBack
	wayFirst
	ways
)

// maxMore is how many refs beside the first ones a round pushes to a mirror; the rest wait for the next round, so that
// thousands of branches do not keep the host from a brief's.
const maxMore = 200

// round is one turn at the host for every repo asked for before it starts.
type round struct {
	limit time.Duration
	asked map[string]int
	done  chan struct{}
	res   map[string]Outcome
	err   error
}

// SyncOut is Out of repos in one round; see share.
func (s *Syncer) SyncOut(ctx context.Context, limit time.Duration, repos []string) (map[string]Outcome, error) {
	return s.share(ctx, wayOut, limit, repos)
}

// SyncFirst is SyncOut of only what a brief needs: the base, the branches Named gives, and fleetd's own refs.
func (s *Syncer) SyncFirst(ctx context.Context, limit time.Duration, repos []string) (map[string]Outcome, error) {
	return s.share(ctx, wayFirst, limit, repos)
}

// First is Out of only what SyncFirst pushes.
func (s *Syncer) First(ctx context.Context, repo string) (Result, error) {
	return s.one(ctx, repo, s.firstAll)
}

// firstAll is outAll for SyncFirst; the caller holds the lock.
func (s *Syncer) firstAll(ctx context.Context, limit time.Duration, repos []string) map[string]Outcome {
	s.onlyFirst = true
	defer func() { s.onlyFirst = false }()
	return s.outAll(ctx, limit, repos)
}

// turn is what of a mirror's updates this round pushes, the first ones first. The others go by name from where the last
// round ended, so that names the mirror refuses do not keep the rest from it.
func (s *Syncer) turn(repo, base string, ups []Update) []Update {
	first := map[string]bool{heads + base: true}
	if s.Named != nil {
		for _, b := range s.Named(repo) {
			first[heads+b] = true
		}
	}
	var now, more []Update
	for _, u := range ups {
		if first[u.Ref] || isFleetRef(u.Ref) {
			now = append(now, u)
		} else {
			more = append(more, u)
		}
	}
	if s.onlyFirst {
		return now
	}
	if len(more) <= maxMore {
		return append(now, more...)
	}
	slices.SortFunc(more, func(a, b Update) int { return strings.Compare(a.Ref, b.Ref) })
	at := max(0, slices.IndexFunc(more, func(u Update) bool { return u.Ref > s.ended[repo] }))
	more = append(more[at:len(more):len(more)], more[:at]...)[:maxMore]
	if s.ended == nil {
		s.ended = map[string]string{}
	}
	s.ended[repo] = more[maxMore-1].Ref
	return append(now, more...)
}

// SyncBack is Back of repos in one round; see share.
func (s *Syncer) SyncBack(ctx context.Context, limit time.Duration, repos []string) (map[string]Outcome, error) {
	return s.share(ctx, wayBack, limit, repos)
}

// share asks for repos in the next round, with whoever else asks before it
// starts. limit bounds each step of the round once it has the host, never its
// wait for it. The error is ctx's end: the round goes on without this caller.
func (s *Syncer) share(ctx context.Context, way int, limit time.Duration, repos []string) (map[string]Outcome, error) {
	if len(repos) == 0 {
		return nil, nil
	}
	s.nextM.Lock()
	r := s.next[way]
	if r == nil {
		r = &round{asked: map[string]int{}, done: make(chan struct{})}
		s.next[way] = r
		life := s.Life
		if life == nil {
			life = context.WithoutCancel(ctx)
		}
		go s.run(life, way, r)
	}
	r.limit = max(r.limit, limit)
	for _, repo := range repos {
		r.asked[repo]++
	}
	s.nextM.Unlock()
	start := time.Now()
	select {
	case <-r.done:
	case <-ctx.Done():
		return nil, fmt.Errorf("%s was busy with another sync for %s: %w", s.Host, time.Since(start).Round(time.Second), ctx.Err())
	}
	out := map[string]Outcome{}
	for _, repo := range repos {
		out[repo] = r.res[repo]
	}
	return out, r.err
}

func (s *Syncer) run(ctx context.Context, way int, r *round) {
	defer close(r.done)
	r.err = s.lock(ctx)
	s.nextM.Lock()
	s.next[way] = nil
	s.nextM.Unlock()
	if r.err != nil {
		return
	}
	defer s.unlock()
	repos := make([]string, 0, len(r.asked))
	for repo := range r.asked {
		repos = append(repos, repo)
	}
	slices.Sort(repos)
	all := s.outAll
	switch way {
	case wayBack:
		all = s.backAll
	case wayFirst:
		all = s.firstAll
	}
	r.res = all(ctx, r.limit, repos)
	for repo, n := range r.asked {
		o := r.res[repo]
		o.Shared = n > 1
		r.res[repo] = o
	}
}

// one is a round of repo alone, its lock and its steps all within ctx.
func (s *Syncer) one(ctx context.Context, repo string, all func(context.Context, time.Duration, []string) map[string]Outcome) (Result, error) {
	if err := s.lock(ctx); err != nil {
		return Result{}, err
	}
	defer s.unlock()
	o := all(ctx, 0, []string{repo})[repo]
	return o.Result, o.Err
}

// steps runs a round's steps, each within limit (0: ctx's own).
type steps struct {
	s     *Syncer
	ctx   context.Context
	limit time.Duration
	slow  int
	last  error
}

func (st *steps) do(fn func(ctx context.Context) error) error {
	if st.slow >= maxSlow {
		return st.last
	}
	ctx, cancel := st.ctx, context.CancelFunc(func() {})
	if st.limit > 0 {
		ctx, cancel = context.WithTimeout(ctx, st.limit)
	}
	defer cancel()
	start := time.Now()
	err := fn(ctx)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		st.slow++
		st.last = &SlowError{Host: st.s.Host, After: time.Since(start), Err: err}
		return st.last
	}
	return err
}

// live are the repos that have not failed.
func live(repos []string, out map[string]Outcome) []string {
	return slices.DeleteFunc(slices.Clone(repos), func(r string) bool { return out[r].Err != nil })
}

func fail(out map[string]Outcome, repos []string, err error) {
	for _, r := range repos {
		o := out[r]
		o.Err = err
		out[r] = o
	}
}

// outAll is Out of repos: their mirrors' refs listed over one ssh, a fetch
// and a push for those that differ, then every checkout in one sandbox.
func (s *Syncer) outAll(ctx context.Context, limit time.Duration, repos []string) map[string]Outcome {
	st := &steps{s: s, ctx: ctx, limit: limit}
	out := map[string]Outcome{}
	if err := s.Remote.Master(); err != nil {
		fail(out, repos, err)
		return out
	}
	bases := map[string]string{}
	for _, repo := range repos {
		err := st.do(func(ctx context.Context) error {
			if !s.ready[repo] {
				if _, err := s.Remote.Run(ctx, as(s.CodeUser, s.initScript())+" "+q(s.MirrorPath(repo))); err != nil {
					return fmt.Errorf("mirror %s on %s: %w", repo, s.Host, err)
				}
				if s.ready == nil {
					s.ready = map[string]bool{}
				}
				s.ready[repo] = true
			}
			base, err := s.base(ctx, filepath.Join(s.Code, repo), repo)
			if err != nil {
				return fmt.Errorf("sync %s to %s: %w", repo, s.Host, err)
			}
			bases[repo] = base
			return nil
		})
		out[repo] = Outcome{Err: err}
	}
	todo := live(repos, out)
	if len(todo) == 0 {
		return out
	}
	var parts []part
	if err := st.do(func(ctx context.Context) (err error) { parts, err = s.listMirrors(ctx, todo, bases); return err }); err != nil {
		fail(out, todo, err)
		return out
	}
	for i, repo := range todo {
		if parts[i].err != nil {
			fail(out, []string{repo}, fmt.Errorf("mirror %s on %s: %w", repo, s.Host, parts[i].err))
			continue
		}
		var o Outcome
		o.Err = st.do(func(ctx context.Context) (err error) {
			o.Result, err = s.pushOut(ctx, repo, bases[repo], parseRefs(parts[i].out))
			return err
		})
		out[repo] = o
	}
	todo = live(repos, out)
	if len(todo) == 0 {
		return out
	}
	var b boxSpec
	var warn []string
	err := st.do(func(ctx context.Context) (err error) {
		if b, warn, err = s.prepBox(ctx); err != nil {
			return err
		}
		vars := make([]string, len(todo))
		for i, repo := range todo {
			vars[i] = s.checkoutVars(repo, bases[repo])
		}
		parts, err = s.boxAll(ctx, "checkout", todo, b, vars, checkoutScript)
		return err
	})
	for i, repo := range todo {
		o := out[repo]
		if i == 0 {
			o.Warnings = append(o.Warnings, warn...)
		}
		switch {
		case err != nil:
			o.Err = err
		case parts[i].err != nil:
			o.Err = parts[i].err
		default:
			o.Err = st.do(func(ctx context.Context) error { return s.checkedOut(ctx, repo, b, parts[i].out, &o.Result) })
		}
		// A sandbox that failed says nothing of the checkout: its last answer stands.
		s.okMu.Lock()
		if s.ok == nil {
			s.ok = map[string]string{}
		}
		switch {
		case o.Ready != "":
			s.ok[repo] = o.Ready
		case o.NotReady != "":
			delete(s.ok, repo)
		}
		s.okMu.Unlock()
		out[repo] = o
	}
	return out
}

// backAll is Back of repos: their checkouts' refs listed in one sandbox, then
// a fetch for those with something new.
func (s *Syncer) backAll(ctx context.Context, limit time.Duration, repos []string) map[string]Outcome {
	st := &steps{s: s, ctx: ctx, limit: limit}
	out := map[string]Outcome{}
	if err := s.Remote.Master(); err != nil {
		fail(out, repos, err)
		return out
	}
	var b boxSpec
	var warn []string
	var parts []part
	err := st.do(func(ctx context.Context) (err error) {
		if b, warn, err = s.prepBox(ctx); err != nil {
			return err
		}
		vars := make([]string, len(repos))
		for i, repo := range repos {
			vars[i] = "w=" + q(filepath.Join(s.RemoteCode, repo)) + "\n"
		}
		parts, err = s.boxAll(ctx, "branches", repos, b, vars, listScript)
		return err
	})
	for i, repo := range repos {
		var o Outcome
		switch {
		case err != nil:
			o.Err = err
		case parts[i].err != nil:
			o.Err = parts[i].err
		default:
			o.Err = st.do(func(ctx context.Context) (err error) {
				o.Result, err = s.takeBack(ctx, repo, b, parseRefs(parts[i].out))
				return err
			})
		}
		if i == 0 {
			o.Warnings = append(o.Warnings, warn...)
		}
		out[repo] = o
	}
	return out
}

// listScript prints the agents' branches and the snapshots in the checkout $w.
var listScript = `export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_PAGER=cat
cd / && cd "$w" && exec ` + untrusted + ` for-each-ref --format='%(objectname) %(refname)' refs/heads/fleet refs/fleet/snap`

// mirrorsScript points the HEAD of each mirror (arguments: mirror, ref, ...) at its ref and prints the mirror's refs.
func (s *Syncer) mirrorsScript() string {
	return `i=0
while [ $# -gt 1 ]; do
  o=$( (h=$2; ` + s.guard() + git + ` --git-dir="$m" symbolic-ref HEAD "$h" || exit 1
` + git + ` --git-dir="$m" for-each-ref --format='%(objectname) %(refname)' refs/heads refs/tags refs/fleet/snap refs/fleet/rescue refs/fleet/bootstrap) 2>&1 ); rc=$?
  printf '%s\n\nfleet-rc %s\n' "$o" "$rc" | sed "s/^/$i /"
  i=$((i+1)); shift 2
done`
}

func (s *Syncer) listMirrors(ctx context.Context, repos []string, bases map[string]string) ([]part, error) {
	script := as(s.CodeUser, s.mirrorsScript())
	for _, r := range repos {
		script += " " + q(s.MirrorPath(r)) + " " + q(heads+bases[r])
	}
	out, err := s.Remote.Run(ctx, script)
	if err != nil {
		return nil, fmt.Errorf("mirrors on %s: %w", s.Host, err)
	}
	return splitParts(out, len(repos))
}

// boxAll runs script for each repo, led by its vars, one after another in one
// sandbox. The script is sent once: Linux takes no argument over 128 KiB.
func (s *Syncer) boxAll(ctx context.Context, what string, repos []string, b boxSpec, vars []string, script string) ([]part, error) {
	name, of := repos[0], repos[0]
	secs := s.boxSecs(ctx)
	if n := len(repos); n > 1 {
		name, of = "round", fmt.Sprintf("%d repos", n)
		secs = max(secs/2, 1) // one that hangs leaves the others time
	}
	what += " of %s on " + s.Host
	loop := "s=" + q(script) + `
r() { { e=$(timeout -s KILL ` + strconv.Itoa(secs) + ` sh -c "$2$s" 2>&1 >&4 4>&-); rc=$?
[ "$rc" = 0 ] || printf '%s' "$e" | tail -c 500
printf '\nfleet-rc %s\n' "$rc"; } 4>&1 | sed "s/^/$1 /"; }
`
	for i, v := range vars {
		loop += "r " + strconv.Itoa(i) + " " + q(v) + "\n"
	}
	name = boxName(name)
	out, err := s.runBox(ctx, fmt.Sprintf(what, of), name, s.boxed(ctx, name, b, "sh -c "+q(loop)))
	if err != nil {
		return nil, err
	}
	parts, err := splitParts(out, len(repos))
	if err != nil {
		return nil, &BoxError{What: fmt.Sprintf(what, of), Detail: err.Error()}
	}
	for i, p := range parts {
		if p.err != nil {
			parts[i].err = &BoxError{What: fmt.Sprintf(what, repos[i]), Detail: p.err.Error()}
		}
	}
	return parts, nil
}

// part is what a script that loops over repos printed for one of them.
type part struct {
	out []byte
	err error
}

var (
	partLine = regexp.MustCompile(`^([0-9]{1,6}) (.*)$`)
	partEnd  = regexp.MustCompile(`(?s)^(.*)\nfleet-rc ([0-9]+)\n$`)
)

// splitParts reads n repos' output, each line led by its repo's number and
// each repo's ended by its exit code; a line that is nobody's fails it whole.
func splitParts(out []byte, n int) ([]part, error) {
	texts := make([]strings.Builder, n)
	for i, l := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		m := partLine.FindStringSubmatch(l)
		k := n
		if m != nil {
			k, _ = strconv.Atoi(m[1])
		}
		if k >= n {
			return nil, fmt.Errorf("line %d is no repo's: %q", i+1, clipText(l, 200))
		}
		texts[k].WriteString(m[2] + "\n")
	}
	parts := make([]part, n)
	for i := range parts {
		m := partEnd.FindStringSubmatch(texts[i].String())
		switch {
		case m == nil:
			parts[i].err = fmt.Errorf("cut short: %q", clipText(texts[i].String(), 200))
		case m[2] != "0":
			parts[i].err = fmt.Errorf("exit %s: %s", m[2], strings.TrimSpace(m[1]))
		default:
			parts[i].out = []byte(m[1])
		}
	}
	return parts, nil
}

var refLine = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64}) (refs/\S+)$`)

func parseRefs(out []byte) map[string]string {
	refs := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if m := refLine.FindStringSubmatch(l); m != nil {
			refs[m[2]] = m[1]
		}
	}
	return refs
}
