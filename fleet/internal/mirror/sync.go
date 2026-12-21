package mirror

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/MelloB1989/karmax/fleet/internal/hostlink"
)

// Remote is a host reached over its link: hostlink.Spec.
type Remote interface {
	Run(ctx context.Context, script string) ([]byte, error)
	GitSSH() string
	URL(path string) string
}

// Syncer keeps one host's mirrors.
type Syncer struct {
	Host string
	// Code is canonical's root on fleetd's machine; RemoteCode the host's.
	Code, RemoteCode string
	Remote           Remote

	mu    sync.Mutex
	ready map[string]bool // repos whose mirror and checkout exist
}

// Result is what one sync did.
type Result struct {
	Updated []Update
	Skipped []Skip
}

// MirrorPath is a repo's bare mirror on the host.
func (s *Syncer) MirrorPath(repo string) string {
	return filepath.Join(s.RemoteCode, ".mirror", repo+".git")
}

// stage is where canonical keeps its copy of the mirror's refs.
func (s *Syncer) stage() string { return "refs/fleet/mirrors/" + s.Host + "/" }

// Out brings the host's mirror of repo up to canonical, creating the mirror
// and its checkout on first use.
func (s *Syncer) Out(ctx context.Context, repo string) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ready := s.ready[repo]
	if !ready {
		if _, err := s.Remote.Run(ctx, "test -d "+q(s.MirrorPath(repo))+" || git init -q --bare "+q(s.MirrorPath(repo))); err != nil {
			return Result{}, fmt.Errorf("mirror %s on %s: %w", repo, s.Host, err)
		}
	}
	canon, mirror, err := s.refs(ctx, repo)
	if err != nil {
		return Result{}, err
	}
	dir := filepath.Join(s.Code, repo)
	ups, skips := PlanPush(canon, mirror, s.ancestor(ctx, dir))
	if len(ups) > 0 {
		args := []string{"push", "--porcelain", "--no-verify", s.Remote.URL(s.MirrorPath(repo))}
		for _, u := range ups {
			spec := u.New + ":" + u.Ref
			if u.Force {
				spec = "+" + spec
			}
			args = append(args, spec)
		}
		if _, err := s.git(ctx, dir, args...); err != nil {
			return Result{Skipped: skips}, err
		}
	}
	if !ready {
		if err := s.checkout(ctx, repo, dir); err != nil {
			return Result{Updated: ups, Skipped: skips}, err
		}
		if s.ready == nil {
			s.ready = map[string]bool{}
		}
		s.ready[repo] = true
	}
	return Result{Updated: ups, Skipped: skips}, nil
}

// checkout points the mirror's HEAD at canonical's default branch and clones
// the host's checkout from it when there is none.
func (s *Syncer) checkout(ctx context.Context, repo, dir string) error {
	head, err := s.git(ctx, dir, "symbolic-ref", "-q", "refs/remotes/origin/HEAD")
	if err != nil {
		head, err = s.git(ctx, dir, "symbolic-ref", "-q", "HEAD")
	}
	script := ""
	if err == nil {
		b := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(head), origin), heads)
		script = "git --git-dir=" + q(s.MirrorPath(repo)) + " symbolic-ref HEAD " + q(heads+b) + " && "
	}
	w := filepath.Join(s.RemoteCode, repo)
	script += "{ test -e " + q(w+"/.git") + " || git clone -q " + q(s.MirrorPath(repo)) + " " + q(w) + "; }"
	if _, err := s.Remote.Run(ctx, script); err != nil {
		return fmt.Errorf("checkout %s on %s: %w", repo, s.Host, err)
	}
	return nil
}

// Back takes the agents' branches and fleetd's refs from the host's mirror into canonical.
func (s *Syncer) Back(ctx context.Context, repo string) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	canon, mirror, err := s.refs(ctx, repo)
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
	ups, skips := PlanFetch(canon, mirror, s.ancestor(ctx, dir), checked)
	var done []Update
	for _, u := range ups {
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
	return Result{Updated: done, Skipped: skips}, nil
}

// refs are canonical's refs and the mirror's, freshly fetched into the stage.
func (s *Syncer) refs(ctx context.Context, repo string) (canon, mirror map[string]string, err error) {
	dir := filepath.Join(s.Code, repo)
	st := s.stage()
	_, err = s.git(ctx, dir, "fetch", "-q", "--no-tags", "--prune", "--no-write-fetch-head", s.Remote.URL(s.MirrorPath(repo)),
		"+refs/heads/*:"+st+"heads/*", "+refs/tags/*:"+st+"tags/*",
		"+refs/fleet/snap/*:"+st+"fleet/snap/*", "+refs/fleet/rescue/*:"+st+"fleet/rescue/*")
	if err != nil {
		return nil, nil, err
	}
	out, err := s.git(ctx, dir, "for-each-ref", "--format=%(objectname) %(refname)")
	if err != nil {
		return nil, nil, err
	}
	canon, mirror = map[string]string{}, map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		sha, r, ok := strings.Cut(l, " ")
		if !ok {
			continue
		}
		switch {
		case strings.HasPrefix(r, st):
			mirror["refs/"+strings.TrimPrefix(r, st)] = sha
		case strings.HasPrefix(r, "refs/fleet/mirrors/"):
		default:
			canon[r] = sha
		}
	}
	return canon, mirror, nil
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
	var out, errb bytes.Buffer
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_SSH_COMMAND="+s.Remote.GitSSH(), "GIT_TERMINAL_PROMPT=0")
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(errb.String()+out.String()))
	}
	return out.String(), nil
}

func q(s string) string { return hostlink.Quote(s) }
