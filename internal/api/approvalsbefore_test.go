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
// done or not: it is never run, and the operator is told in one message before
// it is marked, so that a process that stops between the two tells again; one
// that reads it after it was marked does not.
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
			// Told first, then marked: told twice is better than never. A
			// process that read before another marked may tell after it, so
			// only the first telling is sure to come before any mark.
			if now, err := first.store.GetProposal(p.ID); len(told) == 1 && (err != nil || now.RunState != "") {
				t.Errorf("%s was marked %q before the operator was told", p.ID, now.RunState)
			}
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
	if len(told) == 0 {
		t.Error("the operator was never told")
	}
	// The first telling names all. One that read while another was marking
	// names what it still found open.
	for i, text := range told {
		if i == 0 && (!strings.Contains(text, "Pay a") || !strings.Contains(text, "Pay b")) || !strings.Contains(text, "Pay ") {
			t.Errorf("told %q", told)
		}
	}
	for _, r := range watched {
		r.mu.Lock()
		if len(r.prompts) != 0 {
			t.Errorf("ran %q", r.prompts)
		}
		r.mu.Unlock()
	}
}

// Only what was approved within the last 7 days is named in the one message;
// all of it becomes unknown, and none is told twice.
func TestOnlyARecentApprovalOfUnknownOutcomeIsTold(t *testing.T) {
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	s := New("127.0.0.1:0", 0, "", "", nil, db, nil, nil, &config.KarmaxConfig{}, zap.NewNop())
	for id, ago := range map[string]time.Duration{"old": 40 * 24 * time.Hour, "new": 2 * 24 * time.Hour} {
		raised(t, s, id, "pay "+id)
		if won, err := db.DecideProposalIfPending(id, "approved", "", "operator"); err != nil || !won {
			t.Fatal(won, err)
		}
		if _, err := db.DB().Exec("UPDATE proposals SET decided_at = ? WHERE id = ?", time.Now().Add(-ago).UTC(), id); err != nil {
			t.Fatal(err)
		}
	}
	var mu sync.Mutex
	var told []string
	s.OnApprovals(func(store.StoredProposal) {}, func(_ store.StoredProposal, text string) {
		mu.Lock()
		defer mu.Unlock()
		told = append(told, text)
	})
	for range 2 {
		if err := s.ResumeApprovals(); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"old", "new"} {
			approvalNow(t, s, id, func(p store.StoredProposal) bool { return p.RunState == store.RunUnknown })
		}
	}
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(told) != 1 || !strings.Contains(told[0], "Pay new") || strings.Contains(told[0], "Pay old") {
		t.Errorf("told %q", told)
	}
}
