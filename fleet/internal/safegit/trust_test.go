package safegit

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

// trustStore is the ledger's part: what was trusted, by repo.
type trustStore struct {
	mu     sync.Mutex
	t      map[string]Trust
	alerts []string
}

func newTrust(t *testing.T) *trustStore {
	s := &trustStore{t: map[string]Trust{}}
	Configure(Options{
		Trusted: func(repo string) (Trust, bool) { s.mu.Lock(); defer s.mu.Unlock(); tr, ok := s.t[repo]; return tr, ok },
		Alert:   func(_, why string) { s.mu.Lock(); s.alerts = append(s.alerts, why); s.mu.Unlock() },
	})
	t.Cleanup(func() { Configure(Options{}) })
	return s
}

func (s *trustStore) trust(t *testing.T, dir string) {
	t.Helper()
	repo, tr, err := Snapshot(dir)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	s.mu.Lock()
	s.t[repo] = tr
	s.mu.Unlock()
	Retrusted()
}

func state(t *testing.T, dir, want string) Status {
	t.Helper()
	st := Inspect(dir)
	if st.State != want {
		t.Fatalf("state = %s (%v), want %s", st.State, st.Err, want)
	}
	return st
}

func TestTrustLetsSoftKeysPassUntilTheConfigChanges(t *testing.T) {
	dir, _, _ := setup(t)
	s := newTrust(t)
	state(t, dir, "clean")
	setConfig(t, dir, "url.https://user:tok3n@example.com/.insteadOf", "https://example.com/",
		"filter.lfs.clean", "git-lfs clean -- %f", "filter.lfs.smudge", "git-lfs smudge -- %f", "filter.lfs.process", "git-lfs filter-process")
	st := state(t, dir, "untrusted")
	if !errors.Is(Check(dir), ErrUnsafeRepo) || !strings.Contains(st.Err.Error(), "fleetctl repo trust repo") || strings.Contains(st.Err.Error(), "tok3n") {
		t.Fatalf("untrusted: %v", st.Err)
	}

	s.trust(t, dir)
	if err := Check(dir); err != nil {
		t.Fatalf("trusted: %v", err)
	}
	state(t, dir, "trusted")

	s.mu.Lock()
	s.alerts = nil
	s.mu.Unlock()
	setConfig(t, dir, "url.https://user:tok3n@example.com/.insteadOf", "https://example.net/")
	for range 3 {
		if err := Check(dir); !errors.Is(err, ErrUnsafeRepo) {
			t.Fatalf("changed: %v", err)
		}
	}
	st = state(t, dir, "changed")
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.alerts) != 1 {
		t.Fatalf("alerts = %q, want one", s.alerts)
	}
	a := s.alerts[0]
	if !strings.Contains(a, "+config: url.<sha256:") || !strings.Contains(a, "-config: url.<sha256:") || !strings.Contains(a, "insteadof=sha256:") ||
		!strings.Contains(a, "fleetctl repo trust repo") {
		t.Fatalf("alert = %s", a)
	}
	if strings.Contains(a, "example.net") || strings.Contains(a, "tok3n") || strings.Contains(st.Err.Error(), "tok3n") {
		t.Fatalf("alert shows a url value: %s", a)
	}
}

func TestTrustNeverCoversHardKeys(t *testing.T) {
	for _, kv := range [][2]string{
		{"core.fsmonitor", "/bin/true"}, {"core.hooksPath", "/tmp"}, {"include.path", "/tmp/x"}, {"alias.x", "!true"},
		{"gpg.program", "true"}, {"sequence.editor", "true"}, {"core.pager", "less"}, {"merge.x.driver", "true"},
		{"diff.x.textconv", "cat"}, {"diff.x.command", "true"}, {"filter.lfs.smudge", "git-lfs smudge --skip -- %f"},
		{"filter.x.clean", "cat"}, {"core.worktree", "/tmp"}, {"credential.helper", "store"}, {"core.gitProxy", "x"},
		{"extensions.partialClone", "origin"}, {"remote.origin.promisor", "true"}, {"http.cookieFile", "/tmp/c"},
		{"lfs.customtransfer.x.path", "x"}, {"hook.x.command", "true"},
	} {
		t.Run(kv[0], func(t *testing.T) {
			dir, _, _ := setup(t)
			s := newTrust(t)
			setConfig(t, dir, "url.https://example.com/.insteadOf", "https://example.org/")
			s.trust(t, dir)
			state(t, dir, "trusted")
			setConfig(t, dir, kv[0], kv[1])
			if _, _, err := Snapshot(dir); !errors.Is(err, ErrUnsafeRepo) {
				t.Fatalf("snapshot of a hard key: %v", err)
			}
			state(t, dir, "refused")
		})
	}
}

func TestClassify(t *testing.T) {
	for _, c := range []struct {
		key, value string
		want       int
	}{
		{"user.name", "x", safeKey}, {"filter.lfs.required", "true", safeKey},
		{"filter.lfs.process", "git-lfs filter-process", softKey}, {"filter.lfs.process", "git-lfs filter-process --x", hardKey},
		{"url.a.insteadOf", "b", softKey}, {"credential.helper", "store", hardKey}, {"remote.o.proxy", "x", softKey},
		{"core.worktree", "/x", hardKey}, {"core.sshCommand", "ssh", hardKey}, {"core.askPass", "x", hardKey},
		{"core.alternateRefsCommand", "x", hardKey}, {"core.alternateRefsPrefixes", "refs/x", hardKey}, {"core.gitProxy", "x", hardKey},
		{"lfs.customtransfer.x.path", "x", hardKey}, {"lfs.extension.x.clean", "x", hardKey}, {"lfs.url", "https://example.com", safeKey},
		{"extensions.partialClone", "origin", hardKey}, {"remote.origin.promisor", "true", hardKey},
		{"remote.origin.partialclonefilter", "blob:none", hardKey}, {"http.cookieFile", "/x", hardKey}, {"http.saveCookies", "true", hardKey},
		{"http.https://example.com.cookieFile", "/x", hardKey}, {"credential.https://example.com.helper", "store", hardKey},
		{"credential.https://example.com.username", "u", softKey}, {"extensions.worktreeConfig", "true", safeKey},
	} {
		if got := classify(c.key, c.value); got != c.want {
			t.Errorf("classify(%s=%s) = %d, want %d", c.key, c.value, got, c.want)
		}
	}
}
