package store

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The conversation was summed up before revisions were switched on. One
// message in it is deleted: the whole summary is blanked and, with no texts
// kept, never made again.
func TestReviewCh2F2OneDeletionLosesTheWholeEarlierSummary(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "")
	s := reviewStore(t)
	conversation(t, s)
	compactTo(t, s, StoredChatMessage{ID: "s1", Role: "system", Content: "ana gave 4471B; ben eats at 1; 198 other things"})
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	deleteM1(t, s)
	ids, err := s.UndoneSummaries("a")
	if err != nil {
		t.Fatal(err)
	}
	if got := reviewText(t, s, `SELECT content FROM chat_history WHERE id = 's1'`); got == "" && len(ids) == 0 {
		t.Error("the summary is empty and nothing will make it again: ben's lunch and all else in it is lost, and nobody is told")
	}
}

// Ana deletes "the code is 4471B". The assistant had answered with the code
// alone, and a loop had kept the code alone.
func TestReviewCh2F2TheSecretItselfStaysWhereItWasSaidShorter(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	s := reviewStore(t)
	conversation(t, s)
	reviewExec(t, s, `UPDATE chat_history SET content = 'Noted, 4471B.' WHERE id = 'a1'`)
	if err := s.KVSetFrom("loop.x", "ana", `{"door_code":"4471B"}`, time.Hour, "m1"); err != nil {
		t.Fatal(err)
	}
	compactTo(t, s, StoredChatMessage{ID: "s1", Role: "system", Content: "ana gave 4471B"})
	deleteM1(t, s)
	turns, err := s.SummarizedTurns("s1")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range turns {
		if strings.Contains(m.Content, "4471B") {
			t.Errorf("the new summary is made from the %s's %q", m.Role, m.Content)
		}
	}
	if got, _, _ := s.KVGet("loop.x", "ana"); strings.Contains(got, "4471B") {
		t.Errorf("the loop still holds %s", got)
	}
}

// The text of summed-up turns is said to be kept 30 days. Only a later
// compaction of the same agent removes it.
func TestReviewCh2F2KeptTextGoesAfterThirtyDays(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	s := reviewStore(t)
	conversation(t, s)
	compactTo(t, s, StoredChatMessage{ID: "s1", Role: "system", Content: "sum"})
	reviewExec(t, s, `UPDATE chat_summarized SET at = ?`, time.Now().Add(-90*24*time.Hour).Unix())
	if _, err := s.KVPurgeExpired(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KARMAX_COMMS_REVISIONS", "")
	if got := reviewText(t, s, `SELECT COUNT(*) FROM chat_summarized WHERE content <> ''`); got != "0" {
		t.Errorf("%s texts are still there after 90 days", got)
	}
}

// Both switches off: a loop that keeps one value and a compaction leave rows
// main does not write, and those of a living value are never removed.
func TestReviewCh2F2OffWritesNothingNew(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "")
	s := reviewStore(t)
	conversation(t, s)
	for i := range 200 {
		if err := s.KVSetFrom("loop.x", "last seen", "x", 0, fmt.Sprint("e", i)); err != nil {
			t.Fatal(err)
		}
	}
	compactTo(t, s, StoredChatMessage{ID: "s1", Role: "system", Content: "sum"})
	if _, err := s.KVPurgeExpired(); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"kv_sources", "chat_summarized"} {
		if got := reviewText(t, s, `SELECT COUNT(*) FROM `+table); got != "0" {
			t.Errorf("switch off: %s rows in %s", got, table)
		}
	}
}
