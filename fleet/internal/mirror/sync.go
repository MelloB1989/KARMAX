package mirror

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/MelloB1989/karmax/fleet/internal/hostlink"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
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
// the running user's, writable by nobody else, with no symlink and no
// commondir, and every parent of mirror_dir (as named and as resolved) is
// root's or the running user's and writable by nobody else, sticky or not.
func (s *Syncer) guard() string {
	sticky := ""
	if s.TestStickyParents {
		sticky = ` ! \( -user 0 -perm -1000 \)`
	}
	return `m=$1; me=$(id -u); d=$(dirname -- "$m")
bad=$(set +e; { find "$d" -maxdepth 0 \( -type l -o ! -user "$me" -o -perm -g+w -o -perm -o+w \) -print
  p=$(cd -P -- "$d" && pwd -P) || p=$d
  for s in "$d" "$p"; do
    while [ "$s" != / ] && [ "$s" != . ]; do s=$(dirname -- "$s")
      find "$s" -maxdepth 0 \( \( ! -user 0 ! -user "$me" \) -o \( ! -type l \( -perm -g+w -o -perm -o+w \)` + sticky + ` \) \) -print
    done
  done
  find "$m" \( -type l -o ! -user "$me" -o -perm -g+w -o -perm -o+w -o -name commondir \) -print -quit; } 2>&1; true) ||
  { echo "fleet: mirror refused: could not check $m as $(id -un)" >&2; exit 1; }
if [ -n "$bad" ]; then echo "fleet: mirror refused: $bad: a symlink, a commondir, not $(id -un)'s (a parent: not root's either), or writable by others" >&2; exit 1; fi
umask 022
`
}

// as is script run on the host as user (the ssh user when ""), its arguments
// after it, from /: the ssh user's home may be closed to user.
func as(user, script string) string {
	c := "sh -c " + q("cd / || exit 1\n"+script) + " sh"
	if user != "" {
		c = "sudo -n -u " + q(user) + " -- " + c
	}
	return c
}

// receivePack and uploadPack are git's programs on the mirror, as code_user and guarded.
func (s *Syncer) receivePack() string {
	return as(s.CodeUser, s.guard()+`exec `+git+` -c receive.fsckObjects=true receive-pack "$m"`)
}

func (s *Syncer) uploadPack() string {
	return as(s.CodeUser, s.guard()+`exec `+git+` upload-pack "$m"`)
}

// checkoutPack is upload-pack in the host's checkout, in the sandbox: its
// config is the agents', so it runs only where they could run it themselves.
func (s *Syncer) checkoutPack(ctx context.Context, name string, b boxSpec) string {
	return "sh -c " + q(s.boxed(ctx, name, b, untrusted+` upload-pack "$1"`)) + " sh"
}

// CheckUsers asks the host for the uids of the ssh user, code_user and
// agent_user, and fails unless they are three distinct uids, none of them root.
func (s *Syncer) CheckUsers(ctx context.Context) error {
	out, err := s.Remote.Run(ctx, as("", `id -u && id -u -- "$1" && id -u -- "$2"`)+" "+q(s.CodeUser)+" "+q(s.AgentUser))
	if err != nil {
		return fmt.Errorf("users on %s: %w", s.Host, err)
	}
	return distinctUsers(string(out), s.CodeUser, s.AgentUser)
}

// distinctUsers checks id -u's three answers: the ssh user's, code's and agents'.
func distinctUsers(out, code, agent string) error {
	f := strings.Fields(out)
	names := []string{"the ssh user", "code_user " + code, "agent_user " + agent}
	if len(f) != len(names) {
		return fmt.Errorf("users: want three uids from id -u, got %q", strings.Join(f, " "))
	}
	seen := map[int]string{}
	for i, v := range f {
		uid, err := strconv.Atoi(v)
		switch {
		case err != nil:
			return fmt.Errorf("users: %s: uid %q is not a number", names[i], v)
		case uid == 0:
			return fmt.Errorf("users: %s is root (uid 0): give it a user of its own", names[i])
		case seen[uid] != "":
			return fmt.Errorf("users: %s and %s are one uid (%d): each needs its own", seen[uid], names[i], uid)
		}
		seen[uid] = names[i]
	}
	return nil
}

// BootstrapChunk is how many first-parent commits each step of a first push
// carries: a push cut short resumes from the last step that landed.
var BootstrapChunk = 2000

// ErrNotACheckout is a host's checkout path that holds something else.
var ErrNotACheckout = errors.New("not a git checkout")

// ErrNoBase is a repo whose base branch neither config nor canonical names.
var ErrNoBase = errors.New("no base branch")

// Syncer keeps one host's mirrors.
type Syncer struct {
	Host string
	// Code is canonical's root on fleetd's machine; RemoteCode the host's.
	Code, RemoteCode string
	// MirrorDir holds the host's bare mirrors, outside RemoteCode.
	MirrorDir string
	// CodeUser owns the mirrors, and fleetd runs their git as it (sudo -n -u);
	// AgentUser owns the checkouts, whose git runs in Box as it. The ssh user when "".
	CodeUser, AgentUser string
	Box                 Sandbox
	Remote              Remote
	// Owns reports whether a fleet/<agent>/ branch belongs to this host's agents.
	Owns func(ref string) bool
	// OwnsTask reports whether a task is one of this host's: only its
	// snapshot and rescue refs go out to the host and come back.
	OwnsTask func(task string) bool
	// TaskOf names the task a rescued tip of ref is kept under.
	TaskOf func(ref string) string
	// BaseOf is a repo's base branch from config, "" when config names none.
	BaseOf func(repo string) string
	// Named are the branches of repo that go out before a brief, beside the base.
	Named func(repo string) []string
	// Branches are sync.branches: which other branches go (Scope.Patterns).
	Branches []string
	// FromSource are the branches of repo with their commits as last fetched from its source, each "<branch> <commit>".
	// Only to such a commit does a mirror's branch move other than by fast-forward; nil: never.
	FromSource func(ctx context.Context, repo string) map[string]bool
	// Life ends the rounds callers share; nil is never.
	Life context.Context
	// TestStickyParents lets mirror_dir sit under a root-owned sticky dir
	// such as /tmp: for tests only, never set from config.
	TestStickyParents bool

	once      sync.Once
	sem       chan struct{}
	ready     map[string]bool   // repos whose mirror exists and is configured
	bad       map[string]bool   // checkouts already reported as not a checkout
	onlyFirst bool              // the round under way is SyncFirst's; the lock guards it
	ended     map[string]string // repo → the last ref beside the first ones that a round pushed; the lock guards it
	next      [ways]*round      // the round to come, out and back
	nextM     sync.Mutex
	okMu      sync.Mutex
	ok        map[string]string // repos whose checkout last had its base: origin's tip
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
	// Brief is what the briefed agent should know about its checkout's base.
	Brief []string
	// Ready is the base commit the checkout has, "" with NotReady its code when it lacks it.
	Ready, NotReady string
	// Warnings are for fleetd's log alone.
	Warnings []string
	// Held are canonical's local branches that did not go because no remote has them (mirror.Held).
	Held []string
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
	return s.one(ctx, repo, s.outAll)
}

// scope is which branches of repo go to this mirror: base and Named always, the rest by Branches.
func (s *Syncer) scope(repo, base string) Scope {
	sc := Scope{Patterns: s.Branches, Named: []string{base}}
	if s.Named != nil {
		sc.Named = append(sc.Named, s.Named(repo)...)
	}
	return sc
}

// pushOut brings the mirror of repo, whose refs are listed, up to canonical.
func (s *Syncer) pushOut(ctx context.Context, repo, base string, listed map[string]string) (Result, error) {
	dir, m := filepath.Join(s.Code, repo), s.MirrorPath(repo)
	canon, mirror, err := s.localRefs(ctx, dir, s.stage())
	if err != nil {
		return Result{}, err
	}
	if !maps.Equal(mirror, listed) {
		if err := s.fetchMirror(ctx, dir, repo); err != nil {
			return Result{}, err
		}
		if canon, mirror, err = s.localRefs(ctx, dir, s.stage()); err != nil {
			return Result{}, err
		}
	}
	anc := s.ancestor(ctx, dir)
	res := Result{Base: base}
	if !hasHeads(mirror) {
		scratch := "refs/fleet/bootstrap/" + res.Base
		have, err := s.bootstrap(ctx, dir, m, res.Base, Outgoing(canon, anc, nil, s.scope(repo, res.Base))[heads+res.Base], mirror[scratch], anc)
		if err != nil {
			return res, err
		}
		if have != "" {
			mirror[scratch] = have
		}
	}
	moved, left := s.rewritten(ctx, dir, repo, res.Base, canon, mirror, anc)
	res.Brief = append(res.Brief, left...)
	lease := map[string]string{}
	for _, u := range moved {
		lease[u.Ref] = "--force-with-lease=" + u.Ref + ":" + u.Old
		mirror[u.Ref] = u.New // for PlanPush: it is where it belongs
	}
	sc := s.scope(repo, res.Base)
	ups, skips := PlanPush(canon, mirror, anc, s.OwnsTask, sc)
	res.Held = Held(canon, sc)
	for _, n := range Diverged(canon, anc, sc.Named) {
		res.Brief = append(res.Brief, fmt.Sprintf("Branch %s here has commits its remote lacks, and the remote has commits it lacks: origin/%s is the remote's, and origin/%s is %s's own (%s).",
			n, n, Aside(n), s.Host, canon[heads+n]))
	}
	ups = s.turn(repo, res.Base, append(ups, moved...))
	res.Updated, res.Skipped = ups, skips
	var leases []string
	specs := make([]string, 0, len(ups))
	for _, u := range ups {
		specs = append(specs, u.New+":"+u.Ref)
		if l := lease[u.Ref]; l != "" {
			leases = append(leases, l)
		}
	}
	for r := range mirror {
		if strings.HasPrefix(r, "refs/fleet/bootstrap/") {
			specs = append(specs, ":"+r)
		}
	}
	if len(specs) > 0 {
		if err := s.push(ctx, dir, m, append(leases, specs...)...); err != nil {
			return Result{Skipped: skips, Base: res.Base}, err
		}
		if err := s.staged(ctx, dir, ups, mirror); err != nil {
			return res, err
		}
	}
	res.Canon, res.Mirror = Outgoing(canon, anc, nil, sc)[heads+res.Base], mirror[heads+res.Base]
	for _, u := range ups {
		if u.Ref == heads+res.Base {
			res.Mirror = u.New
		}
	}
	res.BaseSkipped = res.Mirror != res.Canon
	return res, nil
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
func (s *Syncer) initScript() string {
	return `set -e; [ ! -L "$1" ] || { echo "fleet: mirror refused: $1 is a symlink" >&2; exit 1; }
[ -e "$1" ] || (umask 022 && ` + git + ` init -q --bare "$1")
` + s.guard() + git + ` --git-dir="$m" config core.hooksPath /dev/null
` + git + ` --git-dir="$m" config receive.denyNonFastForwards false
`
}

// bootstrap is a first push in steps along base's first-parent history, each
// to a scratch ref: a push cut short resumes after the last step that landed.
func (s *Syncer) bootstrap(ctx context.Context, dir, m, base, tip, have string, anc Ancestor) (string, error) {
	if tip == "" {
		return have, nil
	}
	out, err := s.git(ctx, dir, "rev-list", "--first-parent", "--reverse", tip)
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

// push sends specs to the mirror at m; leases, when there are any, come before them.
func (s *Syncer) push(ctx context.Context, dir, m string, specs ...string) error {
	args := []string{"push", "--porcelain", "--no-verify", "--no-recurse-submodules", "--receive-pack=" + s.receivePack()}
	for len(specs) > 0 && strings.HasPrefix(specs[0], "--force-with-lease=") {
		args, specs = append(args, specs[0]), specs[1:]
	}
	args = append(append(args, s.Remote.URL(m)), specs...)
	_, err := s.git(ctx, dir, args...)
	return err
}

// base is the repo's base branch: config's, else origin's HEAD, else
// canonical's own HEAD, else main, else master; each a branch canonical has.
// Canonical may be detached: merges never move a checked-out base.
func (s *Syncer) base(ctx context.Context, dir, repo string) (string, error) {
	has := func(b string) bool {
		if b == "" || b == "HEAD" {
			return false
		}
		_, err1 := s.git(ctx, dir, "rev-parse", "-q", "--verify", heads+b+"^{commit}")
		_, err2 := s.git(ctx, dir, "rev-parse", "-q", "--verify", origin+b+"^{commit}")
		return err1 == nil || err2 == nil
	}
	if s.BaseOf != nil {
		if b := s.BaseOf(repo); b != "" {
			if !has(b) {
				return "", fmt.Errorf("%w: config's base %s is not a branch in canonical", ErrNoBase, b)
			}
			return b, nil
		}
	}
	for _, ref := range []string{"refs/remotes/origin/HEAD", "HEAD"} {
		head, err := s.git(ctx, dir, "symbolic-ref", "-q", ref)
		if b := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(head), origin), heads); err == nil && has(b) {
			return b, nil
		}
	}
	for _, b := range []string{"main", "master"} {
		if has(b) {
			return b, nil
		}
	}
	return "", fmt.Errorf("%w: canonical's HEAD is detached, it has no origin/HEAD, main or master, and config names no base", ErrNoBase)
}

// checkoutVars are what checkoutScript needs to know of repo.
func (s *Syncer) checkoutVars(repo, base string) string {
	m := s.MirrorPath(repo)
	// The checkout's pushes land in itself: fleetd takes the agents' branches from there.
	return "set -e; m=" + q(m) + "; w=" + q(filepath.Join(s.RemoteCode, repo)) + "; b=" + q(base) + "; u=" + q(mirrorPack(m)) + "\n"
}

// checkedOut reads into res what checkoutScript printed for repo; every word in
// res is fleetd's.
func (s *Syncer) checkedOut(ctx context.Context, repo string, b boxSpec, out []byte, res *Result) error {
	base, w := res.Base, filepath.Join(s.RemoteCode, repo)
	what := fmt.Sprintf("checkout %s on %s", repo, s.Host)
	codes, err := parseCodes(out)
	if err != nil {
		return &BoxError{What: what, Detail: err.Error()}
	}
	if len(codes) > 0 && codes[0].code == "not-a-checkout" {
		res.NotReady = "not-a-checkout"
		// A forged line could say so: fleetd asks again, with no git in the box.
		name := boxName(repo)
		out, err := s.runBox(ctx, what, name, s.boxed(ctx, name, b, "sh -c "+q(s.checkoutVars(repo, base)+probeScript+"echo 'fleet-sync: checkout -'\n")))
		if err != nil {
			return err
		}
		if pc, err := parseCodes(out); err != nil || len(pc) != 1 || pc[0].code != "not-a-checkout" {
			return &BoxError{What: what, Detail: fmt.Sprintf("the sandbox said not-a-checkout and the probe did not: %q", clipText(string(out), 200))}
		}
		if s.bad[repo] {
			res.Notes = append(res.Notes, fmt.Sprintf("%s on %s is still %v: left alone", w, s.Host, ErrNotACheckout))
			return nil
		}
		if s.bad == nil {
			s.bad = map[string]bool{}
		}
		s.bad[repo] = true
		return fmt.Errorf("%s: %s is %w and not empty (or a symlink): move it away, and fleetd makes a checkout of the mirror there", what, w, ErrNotACheckout)
	}
	delete(s.bad, repo)
	res.NotReady = "empty"
	for _, c := range codes {
		at := ""
		if c.sha != "" {
			at = " (at " + short(c.sha) + ")"
		}
		switch c.code {
		case "repointed":
			res.Notes = append(res.Notes, "origin of "+w+" pointed elsewhere; it is the mirror now")
		case "no-checkout":
			res.NotReady = "no-checkout"
		case "ok":
			if c.sha != res.Mirror {
				res.NotReady = "behind"
				continue
			}
			res.Ready, res.NotReady = c.sha, ""
		case "dirty":
			res.Brief = append(res.Brief, fmt.Sprintf("%s is checked out dirty in %s%s: not fast-forwarded; run git merge --ff-only origin/%s when it is clean", base, w, at, base))
		case "ahead":
			res.Brief = append(res.Brief, fmt.Sprintf("%s in %s%s has commits origin lacks: not fast-forwarded", base, w, at))
		case "held":
			res.Notes = append(res.Notes, fmt.Sprintf("%s in %s is checked out elsewhere or ahead: not fast-forwarded", base, w))
		default:
			return &BoxError{What: what, Detail: "the sandbox printed " + c.code + " out of place"}
		}
	}
	return nil
}

// boxCode is one line the sandbox prints: fleet-sync: <code> <sha or ->.
type boxCode struct{ code, sha string }

var (
	codeLine  = regexp.MustCompile(`^fleet-sync: ([a-z-]+) (-|[0-9a-f]{40}|[0-9a-f]{64})$`)
	codeNames = map[string]bool{"not-a-checkout": true, "checkout": true, "repointed": true, "no-checkout": true, "dirty": true, "ahead": true, "held": true, "ok": true}
)

// parseCodes reads the sandbox's output strictly: one line that is not a
// known code fails it whole, and nothing of it is trusted.
func parseCodes(out []byte) ([]boxCode, error) {
	if len(out) == 0 {
		return nil, nil
	}
	var codes []boxCode
	for i, l := range strings.Split(strings.TrimSuffix(string(out), "\n"), "\n") {
		m := codeLine.FindStringSubmatch(l)
		if m == nil || !codeNames[m[1]] {
			return nil, fmt.Errorf("the sandbox printed line %d, no code: %q", i+1, clipText(l, 200))
		}
		c := boxCode{code: m[1]}
		if m[2] != "-" {
			c.sha = m[2]
		}
		codes = append(codes, c)
	}
	return codes, nil
}

func clipText(s string, n int) string { return s[:min(len(s), n)] }

// mirrorPack is the checkout's upload-pack on the mirror at m: m is code_user's,
// and git passes neither -c nor GIT_CONFIG_* to a local upload-pack.
func mirrorPack(m string) string { return git + " -c safe.directory=" + q(m) + " upload-pack" }

// untrusted is every git fleetd has run in a checkout the agents own, in the
// sandbox, whose config is theirs: no command it names runs, and no transport but a local path.
var untrusted = git + " -c merge.verifySignatures=false -c gpg.program=/bin/false -c gpg.openpgp.program=/bin/false" +
	" -c gpg.x509.program=/bin/false -c gpg.ssh.program=/bin/false -c gc.auto=0 -c maintenance.auto=false" +
	" -c submodule.recurse=false -c fetch.recurseSubmodules=false -c core.pager=cat -c 'safe.directory=*'" +
	" -c protocol.allow=never -c protocol.file.allow=always" + denyProtocols

var denyProtocols = func() string {
	var b strings.Builder
	for _, p := range []string{"ext", "fd", "http", "https", "ftp", "ftps", "ssh", "git"} {
		b.WriteString(" -c protocol." + p + ".allow=never")
	}
	return b.String()
}()

// checkoutScript runs in the sandbox as the agents' user: it makes (git init)
// or repoints the checkout $w of the mirror $m, fetches the mirror's branches
// into its refs/remotes/origin through upload-pack $u, and brings base $b up
// to them: checked out by an empty checkout, checked out and clean by a
// fast-forward merge, else by fetch (which refuses a branch checked out
// anywhere). It ends with ok and origin's base when HEAD has a commit.
// Whatever its config names runs only in the sandbox, and it prints codes
// alone, which fleetd reads strictly (parseCodes).
var checkoutScript = probeScript + `export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_PAGER=cat GIT_ALLOW_PROTOCOL=file
g() { ` + untrusted + ` "$@"; }
if [ -e "$w/.git" ]; then :
else
  umask 002; g init -q --template= "$w"; [ -z "$b" ] || g -C "$w" symbolic-ref HEAD "refs/heads/$b"
fi
cd "$w"
if [ "$(g config remote.origin.url || true)" != "$m" ]; then
  g remote set-url origin "$m" 2>/dev/null || g remote add origin "$m"
  echo "fleet-sync: repointed -"
fi
[ "$(g config remote.origin.pushurl || true)" = "$w" ] || g config remote.origin.pushurl "$w"
g fetch -q --no-tags --no-write-fetch-head --no-recurse-submodules --upload-pack="$u" "$m" '+refs/heads/*:refs/remotes/origin/*'
if ! g rev-parse -q --verify HEAD >/dev/null; then
  if g rev-parse -q --verify "refs/heads/$b" >/dev/null; then g checkout -q "$b"; else g checkout -q -B "$b" --track "origin/$b"; fi >/dev/null 2>&1 ||
    echo "fleet-sync: no-checkout -"
elif [ "$(g symbolic-ref -q --short HEAD || true)" = "$b" ]; then
  if [ "$(g rev-parse HEAD)" = "$(g rev-parse "refs/remotes/origin/$b")" ]; then :
  elif [ -n "$(g status --porcelain --ignore-submodules=all)" ]; then
    echo "fleet-sync: dirty $(g rev-parse HEAD)"
  else
    g merge -q --ff-only "refs/remotes/origin/$b" >/dev/null 2>&1 || echo "fleet-sync: ahead $(g rev-parse HEAD)"
  fi
elif g rev-parse -q --verify "refs/heads/$b" >/dev/null; then
  g fetch -q --no-tags --no-write-fetch-head --no-recurse-submodules --upload-pack="$u" "$m" "refs/heads/$b:refs/heads/$b" 2>/dev/null ||
    echo "fleet-sync: held -"
fi
if g rev-parse -q --verify HEAD >/dev/null; then echo "fleet-sync: ok $(g rev-parse "refs/remotes/origin/$b")"; fi
`

// probeScript runs no git: it says not-a-checkout when $w is a symlink or a
// directory with files and no .git in it.
var probeScript = `cd /
if [ -L "$w" ] || { [ ! -e "$w/.git" ] && [ -d "$w" ] && [ -n "$(ls -A "$w")" ]; }; then echo "fleet-sync: not-a-checkout -"; exit 0; fi
`

// Back takes this host's agents' branches and its tasks' snapshots from the
// host's checkout into canonical. A rebased branch replaces canonical's,
// whose tip is kept under refs/fleet/rescue/<task>/<n> first.
func (s *Syncer) Back(ctx context.Context, repo string) (Result, error) {
	return s.one(ctx, repo, s.backAll)
}

// takeBack takes repo's refs, listed in the host's checkout, into canonical.
func (s *Syncer) takeBack(ctx context.Context, repo string, b boxSpec, listed map[string]string) (Result, error) {
	dir := filepath.Join(s.Code, repo)
	if err := s.fetchCheckout(ctx, dir, repo, b, listed); err != nil {
		return Result{}, err
	}
	canon, mirror, err := s.localRefs(ctx, dir, s.from())
	if err != nil {
		return Result{}, err
	}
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
	if base, _ = s.base(ctx, dir, repo); base == "" {
		return "", "", ""
	}
	mirror, canon = s.TipsOf(ctx, repo, base)
	return base, mirror, canon
}

// TipsOf is Tips of one branch.
func (s *Syncer) TipsOf(ctx context.Context, repo, branch string) (mirror, canon string) {
	dir := filepath.Join(s.Code, repo)
	out, _ := s.git(ctx, dir, "for-each-ref", "--format=%(objectname) %(refname)",
		heads+branch, origin+branch, s.stage()+"heads/"+branch)
	refs := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if sha, r, ok := strings.Cut(l, " "); ok {
			refs[r] = sha
		}
	}
	return refs[s.stage()+"heads/"+branch], Outgoing(refs, s.ancestor(ctx, dir), nil, Scope{Named: []string{branch}})[heads+branch]
}

// Base is Tips' base and canon, with the reason when canonical cannot be read or has none.
func (s *Syncer) Base(ctx context.Context, repo string) (base, canon string, err error) {
	dir := filepath.Join(s.Code, repo)
	if _, err := s.git(ctx, dir, "rev-parse", "--git-dir"); err != nil { // base takes a git that fails for a ref that is not there
		return "", "", err
	}
	if base, err = s.base(ctx, dir, repo); err != nil {
		return "", "", err
	}
	_, _, canon = s.Tips(ctx, repo)
	return base, canon, nil
}

// Ready is the base commit the host's checkout of repo had at its last sync, "" when it lacked it.
func (s *Syncer) Ready(repo string) string {
	s.okMu.Lock()
	defer s.okMu.Unlock()
	return s.ok[repo]
}

// Tip is the branch in the host's checkout as last synced, "" when canonical has never seen it there.
func (s *Syncer) Tip(ctx context.Context, repo, branch string) string {
	out, err := s.git(ctx, filepath.Join(s.Code, repo), "rev-parse", "-q", "--verify", s.from()+"heads/"+branch)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// Seen are the agents' branches in the host's checkout of repo as last
// synced, and canonical's own, from canonical alone.
func (s *Syncer) Seen(ctx context.Context, repo string) (theirs, canon map[string]string) {
	out, _ := s.git(ctx, filepath.Join(s.Code, repo), "for-each-ref", "--format=%(objectname) %(refname)", s.from()+"heads/fleet", heads+"fleet")
	theirs, canon = map[string]string{}, map[string]string{}
	for r, sha := range parseRefs([]byte(out)) {
		if t, ok := strings.CutPrefix(r, s.from()); ok {
			theirs["refs/"+t] = sha
		} else {
			canon[r] = sha
		}
	}
	return theirs, canon
}

// fetchMirror fetches the mirror's refs into their stage.
func (s *Syncer) fetchMirror(ctx context.Context, dir, repo string) error {
	st := s.stage()
	_, err := s.git(ctx, dir, "-c", "transfer.fsckObjects=true", "fetch", "-q", "--no-tags", "--prune", "--no-write-fetch-head", "--no-recurse-submodules",
		"--upload-pack="+s.uploadPack(), s.Remote.URL(s.MirrorPath(repo)),
		"+refs/heads/*:"+st+"heads/*", "+refs/tags/*:"+st+"tags/*", "+refs/fleet/snap/*:"+st+"fleet/snap/*",
		"+refs/fleet/rescue/*:"+st+"fleet/rescue/*", "+refs/fleet/bootstrap/*:"+st+"fleet/bootstrap/*")
	return err
}

// localRefs are canonical's refs and those of the stage st, by the names they have on the host.
func (s *Syncer) localRefs(ctx context.Context, dir, st string) (canon, theirs map[string]string, err error) {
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

// fetchCheckout fetches into its stage only those of the refs listed in the
// host's checkout that Takeable passes and the stage lacks, each by name; the
// stage loses the rest.
func (s *Syncer) fetchCheckout(ctx context.Context, dir, repo string, b boxSpec, listed map[string]string) error {
	st := s.from()
	_, have, err := s.localRefs(ctx, dir, st)
	if err != nil {
		return err
	}
	var specs, gone strings.Builder
	for _, r := range sorted(listed) {
		if Takeable(r, s.OwnsTask) && have[r] != listed[r] {
			fmt.Fprintf(&specs, "+%s:%s\n", r, st+strings.TrimPrefix(r, "refs/"))
		}
	}
	if specs.Len() > 0 {
		name := boxName(repo)
		if _, err := s.gitIn(ctx, dir, specs.String(), "-c", "transfer.fsckObjects=true", "fetch", "-q", "--no-tags", "--no-write-fetch-head",
			"--no-recurse-submodules", "--upload-pack="+s.checkoutPack(ctx, name, b), "--stdin", s.Remote.URL(filepath.Join(s.RemoteCode, repo))); err != nil {
			s.boxDone(ctx, name)
			return &BoxError{What: fmt.Sprintf("branches of %s on %s", repo, s.Host), Detail: err.Error(), Err: err}
		}
	}
	for r := range have {
		if _, ok := listed[r]; !ok || !Takeable(r, s.OwnsTask) {
			fmt.Fprintf(&gone, "delete %s\n", st+strings.TrimPrefix(r, "refs/"))
		}
	}
	if gone.Len() == 0 {
		return nil
	}
	_, err = s.gitIn(ctx, dir, gone.String(), "update-ref", "--stdin")
	return err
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

// gitIn is git with stdin, through safegit, in canonical.
func (s *Syncer) gitIn(ctx context.Context, dir, stdin string, args ...string) (string, error) {
	var out, errb bytes.Buffer
	ssh := s.Remote.GitSSH()
	cmd, err := safegit.Command(ctx, dir, []string{"GIT_SSH_COMMAND=" + ssh, "GIT_ALLOW_PROTOCOL=ssh"},
		append(append(append(append([]string{}, noHooks...), overLink...), "-c", "core.sshCommand="+ssh), args...)...)
	if err != nil {
		return "", err
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &out, &errb
	if err := cmd.Run(); err != nil {
		sub := args[0]
		for i := 0; i+2 < len(args) && args[i] == "-c"; i += 2 {
			sub = args[i+2]
		}
		return out.String(), fmt.Errorf("git %s: %w: %s", sub, err, strings.TrimSpace(errb.String()+out.String()))
	}
	return out.String(), nil
}

func short(sha string) string { return sha[:min(len(sha), 12)] }

func q(s string) string { return hostlink.Quote(s) }
