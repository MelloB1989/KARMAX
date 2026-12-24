package contextbench

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"go.uber.org/zap"
)

// Result is one bench run: ids and numbers only, never the text of a prompt
// or a fact.
type Result struct {
	Set string `json:"set"`
	// Backend is the memory the builders searched: BackendLocal or
	// BackendGitLoom.
	Backend  string          `json:"backend"`
	Started  time.Time       `json:"started"`
	Cases    int             `json:"cases"`
	Pairs    int             `json:"pairs"`
	Repeat   int             `json:"repeat"`
	Surfaces []SurfaceResult `json:"surfaces"`
}

// Memory backends a run can search.
const (
	// BackendLocal is KARMAX's own store, searched by its keyword fallback.
	BackendLocal = "local"
	// BackendGitLoom is a GitLoom instance, as production searches.
	BackendGitLoom = "gitloom"
)

// backend is the run's backend; a run saved before backends were named was
// local.
func (r *Result) backend() string {
	if r.Backend == "" {
		return BackendLocal
	}
	return r.Backend
}

// Options tune a run.
type Options struct {
	// Surfaces to run; nil means Surfaces().
	Surfaces []Surface
	// Only runs the surfaces with these names; empty means all.
	Only []string
	// Repeat runs every case this many times and judges it by its worst run;
	// below 1 means 1. A builder that breaks ties at random fails a case only
	// some of the time.
	Repeat int
	// GitLoom runs against a throwaway GitLoom instead of KARMAX's own store.
	GitLoom *GitLoom
	// Corrections has a fact that replaces another reach the store as a
	// correction of it, as when somebody told KARMAX it had changed. Without
	// it both are written and nothing says which is so.
	Corrections bool
	// Facts turns the memory rules on, with Decider to compare facts.
	Facts   memory.FactsConfig
	Decider memory.Reconciler
	// Seed fills the memory in place of the set's facts.
	Seed func(context.Context, *World) error
	Log  *zap.Logger
}

// envMu serialises runs: a run points the process's HOME, PATH and proxy at
// its own world for its whole length.
var envMu sync.Mutex

// Run seeds a world from s, runs every surface over every case and scores
// what reached the prompt.
//
// For the length of the run HOME is the world's own, PATH starts with the
// stand-in claude, and every HTTP proxy points at a closed local port, so a
// builder can neither read the real home nor reach the network.
func Run(ctx context.Context, s *Set, o Options) (*Result, error) {
	envMu.Lock()
	defer envMu.Unlock()
	backend := BackendLocal
	var w *World
	var err error
	if o.GitLoom != nil {
		backend = BackendGitLoom
		w, err = newGitLoomWorld(ctx, s, o)
	} else {
		w, err = newWorldWith(s, o, nil, nil)
	}
	if err != nil {
		return nil, err
	}
	defer w.Close()
	bin, err := writeStub()
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(bin)
	if err := w.settle(); err != nil {
		return nil, err
	}
	restore := setEnv(map[string]string{
		"HOME":        w.Home,
		"PATH":        bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HTTP_PROXY":  "http://127.0.0.1:9",
		"HTTPS_PROXY": "http://127.0.0.1:9",
		"http_proxy":  "http://127.0.0.1:9",
		"https_proxy": "http://127.0.0.1:9",
		"ALL_PROXY":   "http://127.0.0.1:9",
		"NO_PROXY":    "",
		"no_proxy":    "",
	})
	defer restore()

	surfaces := o.Surfaces
	if surfaces == nil {
		surfaces = Surfaces()
	}
	only := map[string]bool{}
	for _, n := range o.Only {
		only[strings.TrimSpace(n)] = true
	}
	r := &Result{Set: s.Name, Backend: backend, Started: time.Now().UTC().Truncate(time.Second), Cases: len(s.Cases), Pairs: s.Pairs(), Repeat: max(o.Repeat, 1)}
	for _, sf := range surfaces {
		if len(only) > 0 && !only[sf.Name()] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r.Surfaces = append(r.Surfaces, scoreSurface(s, sf.Name(), o.Repeat, func(c Case) (string, *Trace, error) {
			cw, err := w.Fork()
			if err != nil {
				return "", nil, err
			}
			defer cw.Close()
			defer setEnv(map[string]string{"HOME": cw.Home})()
			if w.tracer != nil {
				w.tracer.start()
			}
			text, err := sf.Build(ctx, cw, c)
			var tr *Trace
			if w.tracer != nil {
				tr = w.tracer.finish()
			}
			return text, tr, err
		}))
	}
	return r, nil
}

// setEnv sets vars and returns what puts them back.
func setEnv(vars map[string]string) func() {
	type old struct {
		v  string
		ok bool
	}
	saved := map[string]old{}
	for k, v := range vars {
		pv, ok := os.LookupEnv(k)
		saved[k] = old{pv, ok}
		if err := os.Setenv(k, v); err != nil {
			panic(fmt.Sprintf("contextbench: set %s: %v", k, err))
		}
	}
	return func() {
		for k, o := range saved {
			if o.ok {
				os.Setenv(k, o.v)
			} else {
				os.Unsetenv(k)
			}
		}
	}
}
