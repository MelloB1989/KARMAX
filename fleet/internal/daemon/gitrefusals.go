package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// refusalWindow is how long refusals are gathered into one notice.
const refusalWindow = time.Minute

// refusalsNamed is how many repos a notice names; the log has them all.
const refusalsNamed = 5

type gitRefusal struct{ repo, why string }

type refusalState struct {
	mu      sync.Mutex
	wg      sync.WaitGroup
	pending []gitRefusal
	window  time.Duration // 0 is refusalWindow; tests replace it
}

// gitRefused logs a refused repo, and has you told of it if you never were for this reason.
func (f *Fleet) gitRefused(repo, why string) {
	f.Log("git refused %s: %s", repo, why)
	told, err := f.db.WasRefusalTold(repo, why)
	if err != nil {
		f.Log("ledger: git refusal %s: %v", repo, err) // the gate says it again in an hour
		return
	}
	if told {
		return
	}
	s := &f.refusals
	s.mu.Lock()
	defer s.mu.Unlock()
	r := gitRefusal{repo, why}
	if slices.Contains(s.pending, r) {
		return
	}
	s.pending = append(s.pending, r)
	if len(s.pending) > 1 {
		return // the pass that is waiting tells it too
	}
	if !f.goPass(&s.wg, f.tellRefusals) {
		s.pending = nil
	}
}

// tellRefusals waits out the window and sends one notice of what it gathered. Only what was sent is recorded as
// told: a restart or a failed send leaves the rest to the gate's next check.
func (f *Fleet) tellRefusals(ctx context.Context) {
	s := &f.refusals
	window := s.window
	if window == 0 {
		window = refusalWindow
	}
	t := time.NewTimer(window)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return
	case <-t.C:
	}
	s.mu.Lock()
	rs := s.pending
	s.pending = nil
	s.mu.Unlock()

	text := refusalNotice(rs)
	if f.notify != nil {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if err := f.notify.Notify(ctx, text); err != nil {
			f.Log("alert: git refusals: %v", err)
			return
		}
	}
	f.event("", "fleet.alert", "", map[string]string{"text": text})
	for _, r := range rs {
		if err := f.db.RefusalTold(r.repo, r.why, time.Now()); err != nil {
			f.Log("ledger: git refusal %s: %v", r.repo, err)
		}
	}
}

func refusalNotice(rs []gitRefusal) string {
	if len(rs) == 1 {
		return "git refused " + rs[0].repo + ": " + rs[0].why
	}
	var repos []string
	for _, r := range rs {
		if !slices.Contains(repos, r.repo) {
			repos = append(repos, r.repo)
		}
	}
	if len(repos) == 1 {
		var whys []string
		for _, r := range rs {
			whys = append(whys, r.why)
		}
		return "git refused " + repos[0] + ": " + strings.Join(whys, "; ")
	}
	named, more := repos, ""
	if n := len(repos) - refusalsNamed; n > 0 {
		named, more = repos[:refusalsNamed], fmt.Sprintf("\nand %d more", n)
	}
	return fmt.Sprintf("git refused %d repos (fleetctl repo ls shows those under the code root; fleetd's log has all, with why):\n%s%s",
		len(repos), strings.Join(named, "\n"), more)
}
