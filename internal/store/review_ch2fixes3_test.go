package store

import (
	"strings"
	"testing"
)

// The telling piece stands right behind a colon or an equals sign, as codes
// often do. The assistant repeats the code alone.
func TestReviewCh2F3ACodeBehindAColonIsCutToo(t *testing.T) {
	for _, said := range []string{"code:4471B", "pin=4471B", "OTP:4471B.", "the code (door/4471B)"} {
		x := &Scrub{Words: []string{said}}
		if got := x.cleanEcho("Noted, 4471B.", ""); strings.Contains(got, "4471B") {
			t.Errorf("%q is deleted, the answer still says %q", said, got)
		}
	}
}

// The other way round: the message has the number in one piece, the answer
// glues it to a name.
func TestReviewCh2F3ACodeTheAnswerGluesIsCut(t *testing.T) {
	x := &Scrub{Words: []string{"the code is 4471B"}}
	for _, answer := range []string{"code:4471B", "code=4471B", "`4471B`", "*4471B*", "4471B's"} {
		if got := x.cleanEcho(answer, ""); strings.Contains(got, "4471B") {
			t.Errorf("the answer still says %q", got)
		}
	}
}

// Two messages in one summary are deleted one after the other, before the
// summary was made again: it is still made again, without either.
func TestReviewCh2F3TwoDeletionsBeforeTheSummaryIsMadeAgain(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	s := reviewStore(t)
	conversation(t, s)
	compactTo(t, s, StoredChatMessage{ID: "s1", Role: "system", Content: "ana gave 4471B; ben eats at 1"})
	deleteM1(t, s)
	if err := s.ScrubWords(Scrub{Chat: "C1", EventIDs: []string{"m2"}, Words: []string{"lunch at 1"}}); err != nil {
		t.Fatal(err)
	}
	ids, err := s.UndoneSummaries("a")
	if err != nil || len(ids) != 1 {
		t.Fatalf("undone: %v, %v", ids, err)
	}
	from, err := s.SummarizedTurns("s1")
	if err != nil || len(from) == 0 {
		t.Fatalf("nothing to make it from: %v", err)
	}
	for _, m := range from {
		if strings.Contains(m.Content, "4471B") || strings.Contains(m.Content, "lunch at 1") {
			t.Errorf("made again from %q", m.Content)
		}
	}
}

// A deletion undid the summary and nothing made it again (the model was away)
// until its texts went after 30 days: it stays empty, and nothing will fill it.
func TestReviewCh2F3AnUndoneSummaryOutlivesItsTexts(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	s := reviewStore(t)
	conversation(t, s)
	compactTo(t, s, StoredChatMessage{ID: "s1", Role: "system", Content: "ana gave 4471B; ben eats at 1"})
	reviewExec(t, s, `UPDATE chat_summarized SET at = 1`)
	deleteM1(t, s) // the texts are still there: the sweep has not come by yet
	if _, err := s.KVPurgeExpired(); err != nil {
		t.Fatal(err)
	}
	ids, err := s.UndoneSummaries("a")
	if err != nil {
		t.Fatal(err)
	}
	if got := reviewText(t, s, `SELECT content FROM chat_history WHERE id = 's1'`); got == "" && len(ids) == 0 {
		t.Error("the summary is empty for good: the hourly sweep took its texts before it was made again")
	}
}
