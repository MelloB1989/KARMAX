package store

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// conversation stores two turns of one agent, of which m1 is ana's.
func conversation(t *testing.T, s *Store) {
	t.Helper()
	event, _ := json.Marshal(map[string]string{"channel_id": "C1", "content": "the code is 4471B"})
	fillTable(t, s, "event_log", "x", map[string]string{"event_id": "m1", "payload": string(event)})
	at := time.Now().Add(-time.Hour)
	for i, m := range []StoredChatMessage{
		{ID: "u1", Role: "user", Content: "ana: the code is 4471B", TurnID: "m1"},
		{ID: "a1", Role: "assistant", Content: "noted", TurnID: "m1"},
		{ID: "u2", Role: "user", Content: "ben: lunch at 1", TurnID: "m2"},
		{ID: "a2", Role: "assistant", Content: "noted", TurnID: "m2"},
	} {
		m.AgentID, m.CreatedAt = "a", at.Add(time.Duration(i)*time.Second)
		if err := s.AppendChatMessage(m); err != nil {
			t.Fatal(err)
		}
	}
}

func compactTo(t *testing.T, s *Store, ms ...StoredChatMessage) {
	t.Helper()
	at := time.Now().Add(-time.Minute)
	for i := range ms {
		ms[i].AgentID, ms[i].CreatedAt = "a", at.Add(time.Duration(i)*time.Second)
	}
	if err := s.ReplaceChatHistory("a", ms); err != nil {
		t.Fatal(err)
	}
}

func deleteM1(t *testing.T, s *Store) {
	t.Helper()
	if err := s.ScrubWords(Scrub{Chat: "C1", EventIDs: []string{"m1"}, Words: []string{"the code is 4471B"}, Since: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
}

// A summary, and a summary of that summary, is undone by the deletion of a
// message it was made from, and made again without it.
func TestADeletionUndoesTheSummaryMadeFromTheMessage(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	s := reviewStore(t)
	conversation(t, s)
	compactTo(t, s, StoredChatMessage{ID: "s1", Role: "system", Content: "ana gave 4471B"},
		StoredChatMessage{ID: "k1", Role: "user", Content: "ben: lunch at 1"}, StoredChatMessage{ID: "k2", Role: "assistant", Content: "noted"})
	if got := reviewText(t, s, `SELECT turn_id FROM chat_history WHERE id = 'k2'`); got != "m2" {
		t.Errorf("the kept answer belongs to turn %q, want the newest of its words, m2", got)
	}
	compactTo(t, s, StoredChatMessage{ID: "s2", Role: "system", Content: "4471B from ana; ben eats at 1"})
	if got, err := s.SummarizedTurns("s2"); err != nil || len(got) != 4 || got[0].Content != "ana: the code is 4471B" || got[2].Content != "ben: lunch at 1" {
		t.Fatalf("the second summary was made from %+v (%v)", got, err)
	}
	mark, _ := s.ChatScrubbed("a")
	deleteM1(t, s)
	if now, _ := s.ChatScrubbed("a"); now == mark {
		t.Error("a session that holds the summary is not told to read again")
	}
	if ms, err := s.LoadChatHistory("a", 0); err != nil || len(ms) != 0 {
		t.Errorf("the model still reads %+v (%v)", ms, err)
	}
	ids, err := s.UndoneSummaries("a")
	if err != nil || len(ids) != 1 || ids[0] != "s2" {
		t.Fatalf("to make again: %v (%v)", ids, err)
	}
	from, _ := s.SummarizedTurns("s2")
	for _, m := range from {
		if strings.Contains(m.Content, "4471B") {
			t.Errorf("it would be made again from %q", m.Content)
		}
	}
	changed := append([]StoredChatMessage(nil), from...)
	changed[0].Content = "as it was before another deletion"
	if ok, err := s.RemakeSummary("s2", "old words", changed); ok || err != nil {
		t.Errorf("a summary of turns changed meanwhile is stored (%v)", err)
	}
	if ok, err := s.RemakeSummary("s2", "ben eats at 1", from); !ok || err != nil {
		t.Fatalf("not made again: %v", err)
	}
	deleteM1(t, s) // looked for again, as every minute
	if ms, _ := s.LoadChatHistory("a", 0); len(ms) != 1 || ms[0].Content != "ben eats at 1" {
		t.Errorf("the model reads %+v", ms)
	}
}

// A summary made while revisions were off is linked to nothing: a deletion
// leaves it. Once a later one is made of it, it stands for its turns there.
func TestAnEarlierSummaryIsNotLostToADeletion(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "")
	s := reviewStore(t)
	conversation(t, s)
	compactTo(t, s, StoredChatMessage{ID: "s1", Role: "system", Content: "cat arrives friday"})
	if got := reviewText(t, s, `SELECT COUNT(*) FROM chat_summarized`); got != "0" {
		t.Errorf("%s rows with revisions off", got)
	}
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	if err := s.AppendChatMessage(StoredChatMessage{ID: "u3", AgentID: "a", Role: "user", Content: "ana: the code is 4471B", TurnID: "m1", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	compactTo(t, s, StoredChatMessage{ID: "s2", Role: "system", Content: "cat friday, code 4471B"})
	deleteM1(t, s)
	from, _ := s.SummarizedTurns("s2")
	if ids, _ := s.UndoneSummaries("a"); len(ids) != 1 || len(from) != 2 || from[0].Content != "cat arrives friday" || strings.Contains(from[1].Content, "4471B") {
		t.Errorf("to make again: %v, from %+v", ids, from)
	}
}

// The texts are over a month old: the summary cannot be made again, so it
// stays, and loses the message's words and telling pieces alone.
func TestASummaryThatCannotBeMadeAgainIsCut(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	s := reviewStore(t)
	conversation(t, s)
	compactTo(t, s, StoredChatMessage{ID: "s1", Role: "system", Content: "ana gave 4471B; ben eats at 1"})
	reviewExec(t, s, `UPDATE chat_summarized SET at = 1`)
	if _, err := s.KVPurgeExpired(); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendChatMessage(StoredChatMessage{ID: "u3", AgentID: "a", Role: "user", Content: "ben: and 2", TurnID: "m3", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	compactTo(t, s, StoredChatMessage{ID: "s2", Role: "system", Content: "4471B from ana; ben eats at 1 and 2"})
	deleteM1(t, s)
	if ms, _ := s.LoadChatHistory("a", 0); len(ms) != 1 || ms[0].Content != "(deleted) from ana; ben eats at 1 and 2" {
		t.Errorf("the model reads %+v", ms)
	}
	if from, _ := s.SummarizedTurns("s2"); len(from) != 2 || from[0].Content != "ana gave (deleted); ben eats at 1" {
		t.Errorf("a later one would be made from %+v", from)
	}
}

// The assistant's repeat of a code goes with the message; a code that another
// message of the turn also has stays, and so do a loop's other values.
func TestAnEchoIsCutByItsTellingPieces(t *testing.T) {
	x := &Scrub{Words: []string{"the code is 4471B, call 5550001"}}
	for text, want := range map[string]string{
		"Noted, 4471B.":                      "Noted, (deleted).",
		"the code is noted":                  "the code is noted",
		`{"door":"4471B","n":5550001,"x":7}`: `{"door":"(deleted)","n":null,"x":7}`,
		"14471B":                             "14471B",
	} {
		if got := x.cleanEcho(text, ""); got != want {
			t.Errorf("%q becomes %q, want %q", text, got, want)
		}
	}
	if got := x.cleanEcho("Noted, 4471B.", "me: mine is 4471B too"); got != "Noted, 4471B." {
		t.Errorf("another's words are cut: %q", got)
	}
}

// Known places: the words go everywhere but in what the other messages said,
// and the places still fit afterwards.
func TestADeletionKeepsToItsPlaceInTheTurn(t *testing.T) {
	const head, ana, mid, op, tail = "Memory: call me at 5\n\n", "ana: call me at 5", "\n\n", "me: call me at 5", "\n\nrules"
	s := reviewStore(t)
	event, _ := json.Marshal(map[string]string{"channel_id": "C1", "content": "call me at 5"})
	fillTable(t, s, "lane_events", "x", map[string]string{"event_id": "m1", "batch_id": "b1", "event_json": string(event)})
	if err := s.AppendChatMessage(StoredChatMessage{ID: "u", AgentID: "a", Role: "user", TurnID: "b1", Content: head + ana + mid + op + tail,
		Places: []Place{{"m1", len(head), len(ana)}, {"m2", len(head + ana + mid), len(op)}}}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.ScrubWords(Scrub{Chat: "C1", EventIDs: []string{"m1"}, Words: []string{"call me at 5"}, Since: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if got, want := reviewText(t, s, `SELECT content FROM chat_history`), "Memory: (deleted)\n\nana: (deleted)\n\nme: call me at 5\n\nrules"; got != want {
			t.Fatalf("the turn holds %q, want %q", got, want)
		}
	}
}

// A chat's summary goes when the message may be in it, and only then.
func TestADeletionDropsTheChatsSummary(t *testing.T) {
	now := time.Now()
	for name, c := range map[string]struct {
		chat string
		made time.Time
		goes bool
	}{
		"made since":              {"C1", now.Add(-time.Minute), true},
		"under way":               {"C1", now.Add(time.Minute), true},
		"made before the message": {"C1", now.Add(-2 * time.Hour), false},
		"made after the deletion": {"C1", now.Add(time.Hour), false},
		"another chat's":          {"C2", now.Add(-time.Minute), false},
	} {
		s := reviewStore(t)
		conversation(t, s)
		if err := s.UpsertChatSummary(ChatSummary{ChatJID: c.chat, Summary: "4471B", SummarizedAt: c.made}); err != nil {
			t.Fatal(err)
		}
		if err := s.ScrubWords(Scrub{Chat: "C1", EventIDs: []string{"m1"}, Words: []string{"the code is 4471B"}, Since: now.Add(-time.Hour), Deleted: now}); err != nil {
			t.Fatal(err)
		}
		if left := reviewText(t, s, `SELECT COUNT(*) FROM chat_summaries`) == "1"; left == c.goes {
			t.Errorf("%s: left %v", name, left)
		}
	}
}

// A loop's short-term value loses the words of the message it was written for.
func TestADeletionCleansWhatALoopKept(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	s := reviewStore(t)
	conversation(t, s)
	for _, k := range [][2]string{{"for m1", "m1"}, {"for m2", "m2"}, {"on a timer", ""}} {
		if err := s.KVSetFrom("loop.x", k[0], "seen: the code is 4471B", time.Hour, k[1]); err != nil {
			t.Fatal(err)
		}
	}
	deleteM1(t, s)
	for key, want := range map[string]string{"for m1": "seen: (deleted)", "for m2": "seen: the code is 4471B", "on a timer": "seen: the code is 4471B"} {
		if got, _, _ := s.KVGet("loop.x", key); got != want {
			t.Errorf("%s holds %q, want %q", key, got, want)
		}
	}
	if err := s.KVDelete("loop.x", "for m1"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.KVPurgeExpired(); err != nil {
		t.Fatal(err)
	}
	if got := reviewText(t, s, `SELECT COUNT(*) FROM kv_sources`); got != "1" {
		t.Errorf("%s links left, want 1", got)
	}
}

// A code behind a name is cut, but a date's year is not: it says nothing of
// the message.
func TestOnlyTheTellingPieceOfAWordIsCut(t *testing.T) {
	x := &Scrub{Words: []string{"code:4471B on 2026-12-24"}}
	if got, want := x.cleanEcho("4471B, for the 2026 budget", ""), "for the 2026 budget"; strings.Contains(got, "4471B") || !strings.Contains(got, want) {
		t.Errorf("%q", got)
	}
}
