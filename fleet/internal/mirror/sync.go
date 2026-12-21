package mirror

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/MelloB1989/karmax/fleet/internal/hostlink"
)

// Remote is a host reached over its link: hostlink.Spec.
type Remote interface {
	// Master fails when the link cannot carry git without a connection of its own.
	Master() error
	Run(ctx context.Context, script string) ([]byte, error)
	GitSSH() string
	URL(path string) string
}

// noHooks is every git fleetd runs, here or on a host: hooks and commands a
// repo's config could name never run.
var noHooks = []string{"-c", "core.hooksPath=/dev/null", "-c", "core.alternateRefsCommand=true", "-c", "receive.autogc=false", "-c", "core.fsmonitor=false", "-c", "log.showSignature=false"}

// overLink keeps fleetd's own git to ssh, never another transport a remote could name.
var overLink = []string{"-c", "protocol.allow=never", "-c", "protocol.ssh.allow=always"}

// git is git on the host with hooks off.
var git = "git " + strings.Join(noHooks, " ")

// guard refuses the mirror at $1 unless it, its every file and mirror_dir are
// the running user's, writable by nobody else, with no symlink and no commondir.
const guard = `m=$1; me=$(id -u)
bad=$({ find "$(dirname -- "$m")" -maxdepth 0 \( -type l -o ! -user "$me" -o -perm -g+w -o -perm -o+w \) -print
  find "$m" \( -type l -o ! -user "$me" -o -perm -g+w -o -perm -o+w -o -name commondir \) -print -quit; } 2>&1; true)
if [ -n "$bad" ]; then echo "fleet: mirror refused: $bad: a symlink, a commondir, not $(id -un)'s, or writable by others" >&2; exit 1; fi
umask 022
`

// as is script run on the host as user (the ssh user when ""), its arguments after it.
func as(user, script string) string {
	c := "sh -c " + q(script) + " sh"
	if user != "" {
		c = "sudo -n -u " + q(user) + " -- " + c
	}
	return c
}

// receivePack and uploadPack are git's programs on the mirror, as code_user and guarded.
func (s *Syncer) receivePack() string { return as(s.CodeUser, guard+`exec `+git+` receive-pack "$m"`) }

func (s *Syncer) uploadPack() string { return as(s.CodeUser, guard+`exec `+git+` upload-pack "$m"`) }

// checkoutPack is upload-pack in the host's checkout, as the agents' user: its
// config is theirs, so nothing else ever reads it.
func (s *Syncer) checkoutPack() string { return as(s.AgentUser, `exec `+git+` upload-pack "$1"`) }

// BootstrapChunk is how many first-parent commits each step of a first push
// carries: a push cut short resumes from the last step that landed.
var BootstrapChunk = 2000

// ErrNotACheckout is a host's checkout path that holds something else.
var ErrNotACheckout = errors.New("not a git checkout")

// Syncer keeps one host's mirrors.
type Syncer struct {
	Host string
	// Code is canonical's root on fleetd's machine; RemoteCode the host's.
	Code, RemoteCode string
	// MirrorDir holds the host's bare mirrors, outside RemoteCode.
	MirrorDir string
	// CodeUser owns the mirrors and AgentUser the checkouts: fleetd runs git
	// in each as its owner (sudo -n -u), as the ssh user when "".
	CodeUser, AgentUser string
	Remote              Remote
	// Owns reports whether a fleet/<agent>/ branch belongs to this host's agents.
	Owns func(ref string) bool
	// OwnsTask reports whether a task is one of this host's: only its
	// snapshot and rescue refs go out to the host and come back.
	OwnsTask func(task string) bool
	// TaskOf names the task a rescued tip of ref is kept under.
	TaskOf func(ref string) string

	once  sync.Once
	sem   chan struct{}
	ready map[string]bool  // repos whose mirror exists and is configured
	bad   map[string]error // checkouts reported once as not a checkout
}

// Result is what one sync did.
type Result struct {
	Updated []Update
	Skipped []Skip
	// Base is canonical's default branch; Canon its tip, Mirror the mirror's after the sync.
	Base, Canon, Mirror string
	// BaseSkipped: the mirror's base branch could not be brought up to canonical.
	BaseSkipped bool
	Notes       []string
}

// MirrorPath is a repo's bare mirror on the host.
func (s *Syncer) MirrorPath(repo string) string {
	return filepath.Join(s.MirrorDir, repo+".git")
}

// stage is where canonical keeps its copy of the mirror's refs, and from its
// copy of the agents' refs in the host's checkout.
func (s *Syncer) stage() string { return "refs/fleet/mirrors/" + s.Host + "/" }

func (s *Syncer) from() string { return "refs/fleet/checkouts/" + s.Host + "/" }

// lock takes the syncer, or gives up when ctx ends.
func (s *Syncer) lock(ctx context.Context) error {
	s.once.Do(func() { s.sem = make(chan struct{}, 1) })
	select {
	case s.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("sync %s: waiting for another sync: %w", s.Host, ctx.Err())
	}
}

func (s *Syncer) unlock() { <-s.sem }

// Out brings the host's mirror of repo up to canonical, creating the mirror
// and its checkout on first use, and fast-forwards the checkout's base branch.
func (s *Syncer) Out(ctx context.Context, repo string) (Result, error) {
	if err := s.lock(ctx); err != nil {
		return Result{}, err
	}
	defer s.unlock()
	m := s.MirrorPath(repo)
	if !s.ready[repo] {
		if _, err := s.Remote.Run(ctx, as(s.CodeUser, initScript)+" "+q(m)); err != nil {
			return Result{}, fmt.Errorf("mirror %s on %s: %w", repo, s.Host, err)
		}
		if s.ready == nil {
			s.ready = map[string]bool{}
		}
		s.ready[repo] = true
	}
	dir := filepath.Join(s.Code, repo)
	canon, mirror, err := s.refs(ctx, repo, false)
	if err != nil {
		return Result{}, err
	}
	anc := s.ancestor(ctx, dir)
	res := Result{Base: s.base(ctx, dir)}
	if res.Base != "" && !hasHeads(mirror) {
		scratch := "refs/fleet/bootstrap/" + res.Base
		have, err := s.bootstrap(ctx, dir, m, res.Base, mirror[scratch], anc)
		if err != nil {
			return res, err
		}
		if have != "" {
			mirror[scratch] = have
		}
	}
	ups, skips := PlanPush(canon, mirror, anc, s.OwnsTask)
	res.Updated, res.Skipped = ups, skips
	specs := make([]string, 0, len(ups))
	for _, u := range ups {
		specs = append(specs, u.New+":"+u.Ref)
	}
	for r := range mirror {
		if strings.HasPrefix(r, "refs/fleet/bootstrap/") {
			specs = append(specs, ":"+r)
		}
	}
	if len(specs) > 0 {
		if err := s.push(ctx, dir, m, specs...); err != nil {
			return Result{Skipped: skips, Base: res.Base}, err
		}
		if err := s.staged(ctx, dir, ups, mirror); err != nil {
			return res, err
		}
	}
	if res.Base != "" {
		res.Canon, res.Mirror = Outgoing(canon, anc, nil)[heads+res.Base], mirror[heads+res.Base]
		for _, u := range ups {
			if u.Ref == heads+res.Base {
				res.Mirror = u.New
			}
		}
		res.BaseSkipped = res.Mirror != res.Canon
	}
	notes, err := s.checkout(ctx, repo, res.Base)
	res.Notes = notes
	return res, err
}

// staged records in the stage what a push did to the mirror: its updates
// made, its scratch refs gone.
func (s *Syncer) staged(ctx context.Context, dir string, ups []Update, mirror map[string]string) error {
	var b strings.Builder
	for _, u := range ups {
		fmt.Fprintf(&b, "update %s %s\n", s.stage()+strings.TrimPrefix(u.Ref, "refs/"), u.New)
	}
	for r := range mirror {
		if strings.HasPrefix(r, "refs/fleet/bootstrap/") {
			fmt.Fprintf(&b, "delete %s\n", s.stage()+strings.TrimPrefix(r, "refs/"))
		}
	}
	_, err := s.gitIn(ctx, dir, b.String(), "update-ref", "--stdin")
	return err
}

func hasHeads(refs map[string]string) bool {
	for r := range refs {
		if strings.HasPrefix(r, heads) {
			return true
		}
	}
	return false
}

// initScript makes the mirror at $1, code_user's alone, and keeps hooks off in its own config.
var initScript = `set -e; [ ! -L "$1" ] || { echo "fleet: mirror refused: $1 is a symlink" >&2; exit 1; }
[ -e "$1" ] || (umask 022 && ` + git + ` init -q --bare "$1")
` + guard + git + ` --git-dir="$m" config core.hooksPath /dev/null
` + git + ` --git-dir="$m" config receive.denyNonFastForwards false
`

// bootstrap is a first push in steps along base's first-parent history, each
// to a scratch ref: a push cut short resumes after the last step that landed.
func (s *Syncer) bootstrap(ctx context.Context, dir, m, base, have string, anc Ancestor) (string, error) {
	out, err := s.git(ctx, dir, "rev-list", "--first-parent", "--reverse", "refs/heads/"+base)
	if err != nil {
		return have, err
	}
	commits := strings.Fields(out)
	for i := BootstrapChunk - 1; i < len(commits)-1; i += BootstrapChunk {
		c := commits[i]
		if have != "" && anc(c, have) {
			continue
		}
		if err := s.push(ctx, dir, m, "+"+c+":refs/fleet/bootstrap/"+base); err != nil {
			return have, fmt.Errorf("first push of %s to %s, step %d of %d: %w", base, s.Host, i/BootstrapChunk+1, len(commits)/BootstrapChunk, err)
		}
		have = c
	}
	return have, nil
}

func (s *Syncer) push(ctx context.Context, dir, m string, specs ...string) error {
	args := append([]string{"push", "--porcelain", "--no-verify", "--no-recurse-submodules", "--receive-pack=" + s.receivePack(), s.Remote.URL(m)}, specs...)
	_, err := s.git(ctx, dir, args...)
	return err
}

// base is canonical's default branch: origin's HEAD, else its own.
func (s *Syncer) base(ctx context.Context, dir string) string {
	head, err := s.git(ctx, dir, "symbolic-ref", "-q", "refs/remotes/origin/HEAD")
	if err != nil {
		if head, err = s.git(ctx, dir, "symbolic-ref", "-q", "HEAD"); err != nil {
			return ""
		}
	}
	return strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(head), origin), heads)
}

// checkout points the mirror's HEAD at base, makes the host's checkout (or
// points an existing one's origin at the mirror) and fast-forwards its base
// branch when nobody has it checked out dirty.
func (s *Syncer) checkout(ctx context.Context, repo, base string) ([]string, error) {
	if err := s.bad[repo]; err != nil {
		return []string{err.Error()}, nil
	}
	m, w := s.MirrorPath(repo), filepath.Join(s.RemoteCode, repo)
	if base != "" {
		if _, err := s.Remote.Run(ctx, as(s.CodeUser, guard+git+` --git-dir="$m" symbolic-ref HEAD "$2"`)+" "+q(m)+" "+q(heads+base)); err != nil {
			return nil, fmt.Errorf("mirror %s on %s: HEAD: %w", repo, s.Host, err)
		}
	}
	// The agents' user reads the mirror (code_user's) and owns the checkout,
	// whose pushes land in itself: fleetd takes the agents' branches from there.
	script := "set -e; g() { " + git + ` -c protocol.allow=never -c protocol.file.allow=always -c 'safe.directory=*' "$@"; }; m=` + q(m) + "; w=" + q(w) + "; b=" + q(base) + `
if [ -e "$w/.git" ]; then
  if [ "$(g -C "$w" remote get-url origin 2>/dev/null || true)" != "$m" ]; then
    g -C "$w" remote set-url origin "$m" 2>/dev/null || g -C "$w" remote add origin "$m"
    echo "note: origin of $w pointed elsewhere; it is the mirror now"
  fi
elif [ -d "$w" ] && [ -n "$(ls -A "$w")" ]; then
  echo not-a-checkout; exit 0
else
  umask 002; g clone -q --no-recurse-submodules "$m" "$w"
fi
[ "$(g -C "$w" config remote.origin.pushurl || true)" = "$w" ] || g -C "$w" config remote.origin.pushurl "$w"
[ -n "$b" ] || exit 0
g -C "$w" fetch -q --no-recurse-submodules origin
cur=$(g -C "$w" symbolic-ref -q --short HEAD || true)
if [ "$cur" = "$b" ]; then
  if [ -n "$(g -C "$w" status --porcelain)" ]; then echo "note: $b is checked out dirty in $w: not fast-forwarded"
  else g -C "$w" merge -q --ff-only "origin/$b" 2>/dev/null || echo "note: $b in $w has commits origin lacks: not fast-forwarded"; fi
elif g -C "$w" rev-parse -q --verify "refs/heads/$b" >/dev/null; then
  g -C "$w" fetch -q --no-recurse-submodules origin "$b:$b" 2>/dev/null || echo "note: $b in $w is checked out elsewhere or ahead: not fast-forwarded"
fi
`
	out, err := s.Remote.Run(ctx, as(s.AgentUser, script))
	if err != nil {
		return nil, fmt.Errorf("checkout %s on %s: %w", repo, s.Host, err)
	}
	var notes []string
	for _, l := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		switch {
		case l == "not-a-checkout":
			err := fmt.Errorf("checkout %s on %s: %s is %w and not empty: move it away, and fleetd clones the mirror there", repo, s.Host, w, ErrNotACheckout)
			if s.bad == nil {
				s.bad = map[string]error{}
			}
			s.bad[repo] = err
			return nil, err
		case strings.HasPrefix(l, "note: "):
			notes = append(notes, strings.TrimPrefix(l, "note: "))
		}
	}
	return notes, nil
}

// Back takes this host's agents' branches and its tasks' snapshots from the
// host's checkout into canonical. A rebased branch replaces canonical's,
// whose tip is kept under refs/fleet/rescue/<task>/<n> first.
func (s *Syncer) Back(ctx context.Context, repo string) (Result, error) {
	if err := s.lock(ctx); err != nil {
		return Result{}, err
	}
	defer s.unlock()
	canon, mirror, err := s.refs(ctx, repo, true)
	if err != nil {
		return Result{}, err
	}
	dir := filepath.Join(s.Code, repo)
	out, err := s.git(ctx, dir, "worktree", "list", "--porcelain")
	if err != nil {
		return Result{}, err
	}
	checked := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		if b, ok := strings.CutPrefix(l, "branch "); ok {
			checked[b] = true
		}
	}
	elsewhere, err := s.elsewhere(ctx, dir, mirror)
	if err != nil {
		return Result{}, err
	}
	ups, skips := PlanFetch(canon, mirror, s.ancestor(ctx, dir), Fetch{CheckedOut: checked, Owns: s.Owns, OwnsTask: s.OwnsTask, Elsewhere: elsewhere, Host: s.Host})
	var done []Update
	var notes []string
	for _, u := range ups {
		if u.Rescue {
			r, err := s.rescue(ctx, dir, u)
			if err != nil {
				skips = append(skips, Skip{u.Ref, "rebased, but its old tip could not be rescued: " + err.Error()})
				continue
			}
			notes = append(notes, strings.TrimPrefix(u.Ref, heads)+" was rebased on "+s.Host+": taken; canonical's old tip "+short(u.Old)+" is kept at "+r)
		}
		old := u.Old
		if old == "" {
			old = strings.Repeat("0", len(u.New))
		}
		if _, err := s.git(ctx, dir, "update-ref", "-m", "fleet: from "+s.Host+"'s mirror", u.Ref, u.New, old); err != nil {
			skips = append(skips, Skip{u.Ref, err.Error()})
			continue
		}
		done = append(done, u)
	}
	return Result{Updated: done, Skipped: skips, Notes: notes}, nil
}

// rescue keeps u.Old under refs/fleet/rescue/<task>/<n>, n the first free.
func (s *Syncer) rescue(ctx context.Context, dir string, u Update) (string, error) {
	task := "sync"
	if s.TaskOf != nil {
		if t := s.TaskOf(u.Ref); t != "" {
			task = t
		}
	}
	if _, err := s.git(ctx, dir, "check-ref-format", "refs/fleet/rescue/"+task+"/1"); err != nil {
		task = "sync"
	}
	pfx := "refs/fleet/rescue/" + task + "/"
	out, err := s.git(ctx, dir, "for-each-ref", "--format=%(refname)", pfx)
	if err != nil {
		return "", err
	}
	n := 0
	for _, r := range strings.Fields(out) {
		if i, err := strconv.Atoi(strings.TrimPrefix(r, pfx)); err == nil && i > n {
			n = i
		}
	}
	r := pfx + strconv.Itoa(n+1)
	zero := strings.Repeat("0", len(u.Old))
	if _, err := s.git(ctx, dir, "update-ref", "-m", "fleet: rescued before "+s.Host+"'s rebase", r, u.Old, zero); err != nil {
		return "", err
	}
	return r, nil
}

// elsewhere are the agents' branches another host's checkout has at another commit.
func (s *Syncer) elsewhere(ctx context.Context, dir string, mirror map[string]string) (map[string]bool, error) {
	out, err := s.git(ctx, dir, "for-each-ref", "--format=%(objectname) %(refname)", "refs/fleet/checkouts/")
	if err != nil {
		return nil, err
	}
	el := map[string]bool{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		sha, r, ok := strings.Cut(l, " ")
		if !ok || strings.HasPrefix(r, s.from()) {
			continue
		}
		parts := strings.SplitN(strings.TrimPrefix(r, "refs/fleet/checkouts/"), "/", 2)
		if len(parts) != 2 {
			continue
		}
		ref := "refs/" + parts[1]
		if have, ok := mirror[ref]; ok && strings.HasPrefix(ref, agentPfx) && have != sha {
			el[ref] = true
		}
	}
	return el, nil
}

// Tips are canonical's base branch and the mirror's as last synced, from
// canonical alone: mirror is "" when the host never had the repo.
func (s *Syncer) Tips(ctx context.Context, repo string) (base, mirror, canon string) {
	dir := filepath.Join(s.Code, repo)
	if base = s.base(ctx, dir); base == "" {
		return "", "", ""
	}
	out, _ := s.git(ctx, dir, "for-each-ref", "--format=%(objectname) %(refname)",
		heads+base, origin+base, s.stage()+"heads/"+base)
	refs := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if sha, r, ok := strings.Cut(l, " "); ok {
			refs[r] = sha
		}
	}
	return base, refs[s.stage()+"heads/"+base], Outgoing(refs, s.ancestor(ctx, dir), nil)[heads+base]
}

// Tip is the branch in the host's checkout as last synced, "" when canonical has never seen it there.
func (s *Syncer) Tip(ctx context.Context, repo, branch string) string {
	out, err := s.git(ctx, filepath.Join(s.Code, repo), "rev-parse", "-q", "--verify", s.from()+"heads/"+branch)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// refs are canonical's refs and, freshly fetched into their stage, the
// mirror's or (checkout) the agents' branches and snapshots in the host's checkout.
func (s *Syncer) refs(ctx context.Context, repo string, checkout bool) (canon, theirs map[string]string, err error) {
	if err := s.Remote.Master(); err != nil {
		return nil, nil, err
	}
	dir := filepath.Join(s.Code, repo)
	st := s.stage()
	args := []string{"fetch", "-q", "--no-tags", "--prune", "--no-write-fetch-head", "--no-recurse-submodules"}
	if checkout {
		st = s.from()
		args = append(args, "--upload-pack="+s.checkoutPack(), s.Remote.URL(filepath.Join(s.RemoteCode, repo)),
			"+refs/heads/fleet/*:"+st+"heads/fleet/*", "+refs/fleet/snap/*:"+st+"fleet/snap/*")
	} else {
		args = append(args, "--upload-pack="+s.uploadPack(), s.Remote.URL(s.MirrorPath(repo)),
			"+refs/heads/*:"+st+"heads/*", "+refs/tags/*:"+st+"tags/*", "+refs/fleet/snap/*:"+st+"fleet/snap/*",
			"+refs/fleet/rescue/*:"+st+"fleet/rescue/*", "+refs/fleet/bootstrap/*:"+st+"fleet/bootstrap/*")
	}
	if _, err = s.git(ctx, dir, args...); err != nil {
		return nil, nil, err
	}
	out, err := s.git(ctx, dir, "for-each-ref", "--format=%(objectname) %(refname)")
	if err != nil {
		return nil, nil, err
	}
	canon, theirs = map[string]string{}, map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		sha, r, ok := strings.Cut(l, " ")
		if !ok {
			continue
		}
		switch {
		case strings.HasPrefix(r, st):
			theirs["refs/"+strings.TrimPrefix(r, st)] = sha
		case strings.HasPrefix(r, "refs/fleet/mirrors/"), strings.HasPrefix(r, "refs/fleet/checkouts/"):
		default:
			canon[r] = sha
		}
	}
	return canon, theirs, nil
}

func (s *Syncer) ancestor(ctx context.Context, dir string) Ancestor {
	return func(a, b string) bool {
		if a == b {
			return true
		}
		_, err := s.git(ctx, dir, "merge-base", "--is-ancestor", a, b)
		return err == nil
	}
}

func (s *Syncer) git(ctx context.Context, dir string, args ...string) (string, error) {
	return s.gitIn(ctx, dir, "", args...)
}

// gitIn is git with stdin.
func (s *Syncer) gitIn(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", append(append(append(append([]string{}, noHooks...), overLink...), "-C", dir), args...)...)
	cmd.Env = append(os.Environ(), "GIT_SSH_COMMAND="+s.Remote.GitSSH(), "GIT_TERMINAL_PROMPT=0")
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()+out.String()))
	}
	return out.String(), nil
}

func short(sha string) string { return sha[:min(len(sha), 12)] }

func q(s string) string { return hostlink.Quote(s) }
