package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/zap"
)

func TestAttentionItemsAreRecordedOnceAndClaimedOnce(t *testing.T) {
	s := newTestStore(t)
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	due := now.Add(5 * time.Hour)
	it := AttentionItem{ID: "event:1", Level: "urgent", Source: "gchat", Subjects: map[string]string{"sender": "Alex Example"},
		Title: "Alex asked", Thread: "gchat:1", NeedsYou: true, CreatedAt: now, DueAt: due}
	if ok, err := s.AddAttentionItem(it); err != nil || !ok {
		t.Fatalf("add: %v %v", ok, err)
	}
	if ok, _ := s.AddAttentionItem(it); ok {
		t.Error("the same item was recorded twice")
	}
	if got, _ := s.DueAttentionItems(now); len(got) != 0 {
		t.Errorf("due before its time: %+v", got)
	}
	got, err := s.DueAttentionItems(due)
	if err != nil || len(got) != 1 || got[0].Subjects["sender"] != "Alex Example" || !got[0].NeedsYou {
		t.Fatalf("due: %+v %v", got, err)
	}
	if ok, err := s.ClaimAttentionFlush(AttentionFlush{Key: "d1", Content: "digest"}, []string{"event:1"}); err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if ok, _ := s.ClaimAttentionFlush(AttentionFlush{Key: "d1", Content: "digest"}, []string{"event:1"}); ok {
		t.Error("a digest was claimed twice")
	}
	if got, _ := s.DueAttentionItems(due); len(got) != 0 {
		t.Errorf("a claimed item is still held: %+v", got)
	}
	pending, _ := s.PendingAttentionFlushes()
	if len(pending) != 1 {
		t.Fatalf("pending: %+v", pending)
	}
	_ = s.FinishAttentionFlush("d1", due)
	if pending, _ := s.PendingAttentionFlushes(); len(pending) != 0 {
		t.Errorf("a sent digest is pending: %+v", pending)
	}
}

func TestAttentionPrefsAndPages(t *testing.T) {
	s := newTestStore(t)
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	if err := s.PutAttentionPref(AttentionPref{ID: "you:x", Explicit: true, Source: "github", Level: "routine", CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	prefs, _ := s.AttentionPrefs()
	if len(prefs) != 1 || !prefs[0].Explicit || prefs[0].Level != "routine" {
		t.Fatalf("prefs: %+v", prefs)
	}
	if ok, _ := s.RemoveAttentionPref("you:x", now); !ok {
		t.Fatal("not removed")
	}
	if prefs, _ := s.AttentionPrefs(); len(prefs) != 0 {
		t.Errorf("a removed preference is live: %+v", prefs)
	}
	if changed, _ := s.AttentionPrefsChangedSince(now.Add(-time.Hour)); len(changed) != 1 || changed[0].RemovedAt.IsZero() {
		t.Errorf("a removal is not on record: %+v", changed)
	}

	if err := s.RecordAttentionPage(AttentionPage{ID: "p1", ItemID: "event:1", Level: "urgent", SentAt: now}); err != nil {
		t.Fatal(err)
	}
	if open, _ := s.OpenAttentionPages(now.Add(-time.Minute)); len(open) != 1 {
		t.Fatalf("open: %+v", open)
	}
	if ok, _ := s.SetAttentionPageOutcome("p1", "useful", now); !ok {
		t.Fatal("no outcome")
	}
	if ok, _ := s.SetAttentionPageOutcome("p1", "ignored", now); ok {
		t.Error("an outcome was overwritten")
	}
	if counts, _ := s.AttentionPageCounts(now.Add(-time.Hour)); counts["useful"] != 1 {
		t.Errorf("counts: %v", counts)
	}
}

// A database that ran 037 as first written — attention_pages without asks —
// gains the column from its own migration, and keeps working on every boot.
func TestAttentionAsksIsAddedToAnEarlier037(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE attention_pages (
		id          TEXT PRIMARY KEY,
		item_id     TEXT NOT NULL DEFAULT '',
		source      TEXT NOT NULL DEFAULT '',
		type        TEXT NOT NULL DEFAULT '',
		subjects    TEXT NOT NULL DEFAULT '',
		title       TEXT NOT NULL DEFAULT '',
		level       TEXT NOT NULL DEFAULT '',
		reason      TEXT NOT NULL DEFAULT '',
		sent_at     DATETIME NOT NULL,
		outcome     TEXT NOT NULL DEFAULT '',
		outcome_at  DATETIME
	)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	for boot := 0; boot < 2; boot++ {
		s, err := New(path, zap.NewNop())
		if err != nil {
			t.Fatalf("boot %d: migrate: %v", boot, err)
		}
		now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
		if err := s.RecordAttentionPage(AttentionPage{ID: fmt.Sprintf("p%d", boot), Asks: true, SentAt: now}); err != nil {
			t.Fatalf("boot %d: record: %v", boot, err)
		}
		pages, err := s.OpenAttentionPages(now.Add(-time.Hour))
		if err != nil || len(pages) != boot+1 || !pages[0].Asks {
			t.Fatalf("boot %d: pages %+v %v", boot, pages, err)
		}
		s.Close()
	}
}

// A flap claims its condition once; a repeat within the cooldown counts,
// after it the condition pages again, and a release or a clear frees it.
func TestAttentionConditionsAreClaimedOnce(t *testing.T) {
	s := newTestStore(t)
	now := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	if ok, _, err := s.ClaimAttentionCondition("c", "i1", now, time.Hour); err != nil || !ok {
		t.Fatalf("first claim: %v %v", ok, err)
	}
	ok, c, _ := s.ClaimAttentionCondition("c", "i2", now.Add(time.Minute), time.Hour)
	if ok || c.Repeats != 1 || !c.PagedAt.Equal(now) {
		t.Errorf("a repeat claimed: %v %+v", ok, c)
	}
	if ok, _, _ := s.ClaimAttentionCondition("c", "i3", now.Add(time.Hour), time.Hour); !ok {
		t.Error("after the cooldown the condition was not claimable")
	}
	_ = s.ReleaseAttentionCondition("c", "i3")
	if ok, _, _ := s.ClaimAttentionCondition("c", "i4", now.Add(time.Hour+time.Minute), time.Hour); !ok {
		t.Error("a released claim was kept")
	}
	_ = s.ClearAttentionCondition("c")
	if ok, _, _ := s.ClaimAttentionCondition("c", "i5", now.Add(time.Hour+2*time.Minute), time.Hour); !ok {
		t.Error("a cleared condition was kept")
	}
}
