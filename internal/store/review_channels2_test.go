package store

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

func reviewStore(t *testing.T) *Store {
	t.Helper()
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func reviewExec(t *testing.T, s *Store, q string, args ...any) {
	t.Helper()
	if _, err := s.DB().Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

func reviewText(t *testing.T, s *Store, q string) (got string) {
	t.Helper()
	if err := s.DB().QueryRow(q).Scan(&got); err != nil {
		t.Fatal(err)
	}
	return got
}

// Somebody in any chat writes the words of a standing job, of a waiting
// approval and of an old one, then deletes the message.
func TestReviewCh2AStrangersDeletionLeavesOtherRecordsAlone(t *testing.T) {
	s := reviewStore(t)
	const words = "Send the monthly statement to the accountant"
	old := time.Now().Add(-90 * 24 * time.Hour).UTC().Format("2006-01-02 15:04:05")
	reviewExec(t, s, `INSERT INTO scheduled_jobs (id, name, cron, agent_id, payload, created_at) VALUES ('j', 'statement', '0 9 1 * *', 'a', ?, ?)`, `{"prompt":"`+words+`"}`, old)
	reviewExec(t, s, `INSERT INTO proposals (id, agent_id, title, proposed_action, status, created_at) VALUES ('p', 'a', 't', ?, 'pending', ?)`, `{"tool":"gmail.send","args":{"body":"`+words+`"}}`, old)
	reviewExec(t, s, `INSERT INTO proposals (id, agent_id, title, proposed_action, status, created_at) VALUES ('q', 'a', 't', ?, 'approved', ?)`, words, old)
	if err := s.ScrubWords(Scrub{Chat: "stranger@example", EventIDs: []string{"comms:wa/m9"}, Words: []string{words}, Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for what, q := range map[string]string{
		"standing job":     `SELECT payload FROM scheduled_jobs WHERE id = 'j'`,
		"waiting approval": `SELECT proposed_action FROM proposals WHERE id = 'p'`,
		"old approval":     `SELECT proposed_action FROM proposals WHERE id = 'q'`,
	} {
		if got := reviewText(t, s, q); !strings.Contains(got, words) {
			t.Errorf("the %s, 90 days older than the message, now reads %s", what, got)
		}
	}
}

// Two messages with one beginning: the one that stays keeps its words.
func TestReviewCh2AMessageWithTheSameBeginningStays(t *testing.T) {
	s := reviewStore(t)
	const begin = "Payment received from Example Traders Pvt Ltd against invoice "
	reviewExec(t, s, `INSERT INTO chat_history (id, agent_id, role, content) VALUES ('h', 'a', 'user', ?)`, begin+"4711: 90,000")
	if err := s.ScrubWords(Scrub{Chat: "C1", Words: []string{begin + "4712: 15,000"}, Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := reviewText(t, s, `SELECT content FROM chat_history`); got != begin+"4711: 90,000" {
		t.Errorf("another payment's row now reads %q", got)
	}
}

func TestReviewCh2WhatOneScrubCosts(t *testing.T) {
	if testing.Short() {
		t.Skip()
	}
	s := reviewStore(t)
	pad := strings.Repeat("some other words that nobody deleted ", 40)
	tx, err := s.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	for i := range 20000 {
		if _, err := tx.Exec(`INSERT INTO chat_history (id, agent_id, role, content) VALUES (?, 'a', 'user', ?)`, fmt.Sprint(i), pad); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO kv_memory (grp, key, value) VALUES ('g', ?, ?)`, fmt.Sprint(i), pad); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	if err := s.ScrubWords(Scrub{Chat: "C1", Words: []string{"a message with \"quotes\" that was deleted"}, Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	t.Logf("one deleted message, 40,000 rows of 1.5 KB: %s with the write lock held", time.Since(began))
}
