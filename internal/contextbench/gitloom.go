package contextbench

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/memory"
)

// GitLoomEnv names the variables `karmax contextbench run` reads a GitLoom
// target from when no flag is given.
const (
	GitLoomURLEnv   = "KARMAX_CONTEXTBENCH_GITLOOM"
	GitLoomTokenEnv = "KARMAX_CONTEXTBENCH_GITLOOM_TOKEN"
)

// GitLoom is a throwaway GitLoom instance to run the bench against. Only a
// loopback address is accepted: the bench seeds made-up or private facts
// into it, and that must never be a shared or production store.
type GitLoom struct {
	URL   string
	Token string
	// Wait bounds how long seeded facts may take to become searchable;
	// zero means two minutes.
	Wait time.Duration
}

// CheckLoopback refuses a URL whose host is not a loopback address.
func CheckLoopback(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("gitloom url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("gitloom url %q: want http or https", raw)
	}
	host := u.Hostname()
	if host == "localhost" {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("refusing gitloom url %q: only a loopback address (127.0.0.0/8, ::1, localhost) is allowed", raw)
	}
	return nil
}

// newNamespace is a fresh, random namespace for one run.
func newNamespace() (string, error) {
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "contextbench-" + hex.EncodeToString(b), nil
}

// gitloomConfig is how a world's memory reaches the target.
func (g *GitLoom) config(ns string) memory.GitLoomConfig {
	return memory.GitLoomConfig{APIKey: g.Token, BaseURL: strings.TrimSuffix(g.URL, "/"), Namespace: ns,
		PrimaryLocal: benchAgent, Timeout: 30 * time.Second, Timezone: "UTC"}
}

// remoteNamespace is the GitLoom namespace a local one maps to: the shared
// one is the run's own, any other is suffixed to it (the factory's rule).
func remoteNamespace(ns, local string) string {
	if local == benchAgent {
		return ns
	}
	return ns + "-" + local
}

// gitloomNamespaces is every GitLoom namespace a world over its set writes:
// the shared one and one per member who owns a fact.
func (w *World) gitloomNamespaces() []string {
	out := []string{w.remote.Namespace}
	seen := map[string]bool{}
	for _, f := range w.Set.Facts {
		if f.Owner != "" && !seen[f.Owner] {
			seen[f.Owner] = true
			out = append(out, remoteNamespace(w.remote.Namespace, w.Scopes.MemberNamespace(f.Owner)))
		}
	}
	return out
}

// factNamespace is the GitLoom namespace a fact is written to.
func (w *World) factNamespace(f Fact) string {
	if f.Owner == "" {
		return w.remote.Namespace
	}
	return remoteNamespace(w.remote.Namespace, w.Scopes.MemberNamespace(f.Owner))
}

// claimNamespaces makes sure no namespace the run will use already holds
// anything, and creates each one. A namespace that exists is refused.
func (g *GitLoom) claimNamespaces(ctx context.Context, names []string) error {
	for _, ns := range names {
		c := gitloom.New(g.Token, gitloom.WithBaseURL(strings.TrimSuffix(g.URL, "/")), gitloom.WithNamespace(ns))
		res, err := c.Recall(ctx, "", &gitloom.RecallOptions{Namespace: ns, Limit: 1, Since: time.Unix(1, 0)})
		var api *gitloom.APIError
		switch {
		case err == nil && len(res.Memories) > 0:
			return fmt.Errorf("refusing namespace %s: it already holds memories", ns)
		case err != nil && !(errors.As(err, &api) && api.Status == http.StatusNotFound):
			return fmt.Errorf("check namespace %s: %w", ns, err)
		}
		if err := c.CreateNamespace(ctx, ns); err != nil {
			if errors.As(err, &api) && api.Status == http.StatusConflict {
				return fmt.Errorf("refusing namespace %s: it already exists", ns)
			}
			return fmt.Errorf("create namespace %s: %w", ns, err)
		}
	}
	return nil
}

// waitSearchable waits until the needle of each of facts comes back from a search of
// its namespace, asked of the server itself rather than KARMAX's cache.
func (g *GitLoom) waitSearchable(ctx context.Context, w *World, facts []Fact) error {
	wait := g.Wait
	if wait <= 0 {
		wait = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	pending := map[string]Fact{}
	for _, f := range facts {
		pending[f.ID] = f
	}
	for {
		for _, id := range sortedKeys(pending) {
			f := pending[id]
			target := w.factNamespace(f)
			c := gitloom.New(g.Token, gitloom.WithBaseURL(strings.TrimSuffix(g.URL, "/")), gitloom.WithNamespace(target))
			res, err := c.Recall(ctx, f.needle(), &gitloom.RecallOptions{Namespace: target, Limit: 20})
			if err != nil {
				continue
			}
			for _, m := range res.Memories {
				if present(m.Content+" "+m.Snippet, f.needle()) {
					delete(pending, id)
					break
				}
			}
		}
		if len(pending) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%d facts not searchable after %s (first: %s)", len(pending), wait, sortedKeys(pending)[0])
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// said are the documents the memory rules hold, as facts to wait for.
func (w *World) said() (out []Fact) {
	rows, _ := w.Store.FactValues(benchAgent)
	for _, r := range rows {
		var e memory.MemoryEntry
		// One that ends may be over in the store before it can be found.
		if json.Unmarshal([]byte(r.Entry), &e) == nil && e.ExpiresAt == nil {
			first, _, _ := strings.Cut(e.Content, "\n")
			out = append(out, Fact{ID: r.Path, Text: first})
		}
	}
	return out
}

// newGitLoomWorld builds a world whose memory is a fresh namespace of g:
// claimed (an existing one is refused), seeded through KARMAX's own write
// path, and searchable before it is returned.
func newGitLoomWorld(ctx context.Context, s *Set, o Options) (*World, error) {
	g := o.GitLoom
	if err := CheckLoopback(g.URL); err != nil {
		return nil, err
	}
	if g.Token == "" {
		return nil, fmt.Errorf("no GitLoom token: set %s", GitLoomTokenEnv)
	}
	ns, err := newNamespace()
	if err != nil {
		return nil, err
	}
	// KARMAX talks to the target through a recording proxy, so a miss can
	// be told apart: never searched, searched and not found, or found and
	// cut on the way into the prompt.
	tr, err := startTracer(g.URL)
	if err != nil {
		return nil, err
	}
	cfg := g.config(ns)
	cfg.BaseURL = tr.URL()
	w, err := newWorldWith(s, o, &cfg, func(w *World) error {
		return g.claimNamespaces(ctx, w.gitloomNamespaces())
	})
	if err != nil {
		tr.Close()
		return nil, err
	}
	w.tracer = tr
	if o.Seed != nil {
		if err = w.Factory.FlushOutbox(ctx); err == nil {
			err = g.waitSearchable(ctx, w, w.said())
		}
		if err != nil {
			w.Close()
			return nil, err
		}
		return w, nil
	}
	later := w.replacements()
	written := slices.DeleteFunc(slices.Clone(s.Facts), func(f Fact) bool { _, is := later[f.ID]; return is })
	err = g.waitSearchable(ctx, w, written)
	if err == nil && len(later) > 0 {
		if err = w.correct(ctx); err == nil {
			err = g.waitSearchable(ctx, w, slices.DeleteFunc(slices.Clone(s.Facts), func(f Fact) bool { _, is := later[f.ID]; return !is }))
		}
	}
	if err != nil {
		w.Close()
		return nil, err
	}
	return w, nil
}
