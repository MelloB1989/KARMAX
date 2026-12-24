package api

import (
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// What was approved before runs were kept, and is not done, is not known to be
// done or not: it is never run, and the operator is told once, in one message,
// however many KARMAX processes start on the same database.
func TestWhatWasApprovedBeforeRunsWereKeptIsUnknown(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.db")
	open := func() *Server {
		db, err := store.New(path, zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return New("127.0.0.1:0", 0, "", "", nil, db, nil, nil, &config.KarmaxConfig{}, zap.NewNop())
	}
	first, second := open(), open()
	for _, id := range []string{"a", "b"} {
		raised(t, first, id, "pay 5")
		if won, err := first.store.DecideProposalIfPending(id, "approved", "", "operator"); err != nil || !won {
			t.Fatal(won, err)
		}
	}
	// What a process read before another moved it: the one that read late
	// must not tell again.
	var read []store.StoredProposal
	for _, id := range []string{"a", "b"} {
		p, err := first.store.GetProposal(id)
		if err != nil {
			t.Fatal(err)
		}
		read = append(read, *p)
	}
	var mu sync.Mutex
	var told []string
	var watched []*runs
	for _, s := range []*Server{first, second} {
		watched = append(watched, watchRuns(s))
		s.OnApprovals(func(store.StoredProposal) {}, func(p store.StoredProposal, text string) {
			mu.Lock()
			defer mu.Unlock()
			told = append(told, text)
		})
	}
	var wg sync.WaitGroup
	for _, s := range []*Server{first, second, first} {
		wg.Go(func() {
			if err := s.ResumeApprovals(); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	second.endBeforeRuns(read)
	for _, id := range []string{"a", "b"} {
		approvalNow(t, first, id, func(p store.StoredProposal) bool { return p.RunState == store.RunUnknown })
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 1 || !strings.Contains(told[0], "Pay a") || !strings.Contains(told[0], "Pay b") {
		t.Errorf("told %q", told)
	}
	for _, r := range watched {
		r.mu.Lock()
		if len(r.prompts) != 0 {
			t.Errorf("ran %q", r.prompts)
		}
		r.mu.Unlock()
	}
}
