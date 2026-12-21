package daemon

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// RepoConfig is a repo's git config as the trust prompt shows it.
func (f *Fleet) RepoConfig(name string) (fleetapi.RepoConfig, error) {
	_, _, t, err := f.repoSnapshot(name)
	if err != nil {
		return fleetapi.RepoConfig{}, err
	}
	return fleetapi.RepoConfig{Name: name, Keys: t.Keys, Digest: t.Digest()}, nil
}

func (f *Fleet) repoSnapshot(name string) (dir, repo string, t safegit.Trust, err error) {
	if name == "" || strings.Contains(name, "..") || filepath.IsAbs(name) || strings.HasPrefix(name, "-") {
		return "", "", t, fmt.Errorf("%w: repo %q is not a path under the code root", ErrBadInput, name)
	}
	dir = filepath.Join(f.cfg.Code, name)
	repo, t, err = safegit.Snapshot(dir)
	if errors.Is(err, safegit.ErrUnsafeRepo) {
		return "", "", t, fmt.Errorf("%w: %v", ErrBadInput, err)
	}
	if err != nil {
		return "", "", t, fmt.Errorf("%w: repo %s: %v", ErrBadInput, name, err)
	}
	return dir, repo, t, nil
}

// TrustRepo records a repo's git config as the operator's trusted one, if it
// is still what they were shown (digest): safegit then lets its soft keys
// pass until it changes.
func (f *Fleet) TrustRepo(name, by, digest string, now time.Time) (fleetapi.RepoState, error) {
	dir, repo, t, err := f.repoSnapshot(name)
	if err != nil {
		return fleetapi.RepoState{}, err
	}
	if digest == "" || digest != t.Digest() {
		return fleetapi.RepoState{}, fmt.Errorf("%w: repo %s: its config changed since it was shown; run fleetctl repo trust again", ErrBadInput, name)
	}
	if err := f.db.TrustRepo(ledger.RepoTrust{Repo: repo, Files: t.Files, Keys: t.Keys, By: by, At: now}); err != nil {
		return fleetapi.RepoState{}, err
	}
	safegit.Retrusted()
	f.event("", "fleet.repo.trust", "", map[string]string{"repo": name, "by": by})
	return f.repoState(name, dir), nil
}

// Repos is each repo under the code root, as the git gate sees it.
func (f *Fleet) Repos() ([]fleetapi.RepoState, error) {
	ents, err := os.ReadDir(f.cfg.Code)
	if err != nil {
		return nil, err
	}
	out := []fleetapi.RepoState{}
	for _, e := range ents {
		dir := filepath.Join(f.cfg.Code, e.Name())
		if strings.HasPrefix(e.Name(), ".") || !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
			continue
		}
		out = append(out, f.repoState(e.Name(), dir))
	}
	return out, nil
}

func (f *Fleet) repoState(name, dir string) fleetapi.RepoState {
	st := safegit.Inspect(dir)
	r := fleetapi.RepoState{Name: name, State: st.State, Warn: st.Warn}
	if ue := (*safegit.UnsafeRepoError)(nil); errors.As(st.Err, &ue) {
		r.Reason = ue.Reason
	} else if st.Err != nil {
		r.Reason = st.Err.Error()
	}
	if t, ok, err := f.db.RepoTrusted(st.Repo); err == nil && ok {
		r.TrustedBy, r.TrustedAt = t.By, t.At
	}
	return r
}

// repoTrusted is safegit's lookup of what the operator trusted.
func (f *Fleet) repoTrusted(repo string) (safegit.Trust, bool) {
	t, ok, err := f.db.RepoTrusted(repo)
	if err != nil {
		f.Log("ledger: repo trust %s: %v", repo, err)
		return safegit.Trust{}, false
	}
	return safegit.Trust{Files: t.Files, Keys: t.Keys}, ok
}
