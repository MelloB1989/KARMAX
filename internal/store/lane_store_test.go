package store

import (
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

func laneStore(t *testing.T) *Store {
	t.Helper()
	s, err := New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func addLane(t *testing.T, s *Store, id, lane string, pos int64) {
	t.Helper()
	if _, err := s.StartAgentTurn(AgentTurn{ID: "t-" + id, AgentID: "a", EventID: id, EventKind: "k", EventJSON: "{}", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	st, err := s.AddLaneEvent(LaneEvent{EventID: id, AgentID: "a", Lane: lane, Pos: pos, EventJSON: `{"id":"` + id + `"}`})
	if err != nil || st != LaneAdded {
		t.Fatalf("add %s: %v %v", id, st, err)
	}
}

func rowStatus(t *testing.T, s *Store, id string) string {
	t.Helper()
	row, ok, err := s.AgentTurnByEvent(id)
	if err != nil || !ok {
		t.Fatalf("turn row %s: %v %v", id, ok, err)
	}
	return row.Status
}

// An event is stored once: a second delivery is told whether the first is
// still waiting or already over.
func TestALaneEventIsStoredOnce(t *testing.T) {
	s := laneStore(t)
	addLane(t, s, "e1", "l", 1)
	if st, err := s.AddLaneEvent(LaneEvent{EventID: "e1", AgentID: "a", Lane: "l", Pos: 9}); err != nil || st != LaneOpen {
		t.Fatalf("again: %v %v, want open", st, err)
	}
	if err := s.CloseLaneEvent("e1", LaneDone, ""); err != nil {
		t.Fatal(err)
	}
	if st, err := s.AddLaneEvent(LaneEvent{EventID: "e1", AgentID: "a", Lane: "l", Pos: 9}); err != nil || st != LaneClosed {
		t.Fatalf("after closing: %v %v, want closed", st, err)
	}
	if st := rowStatus(t, s, "e1"); st != TurnOK {
		t.Errorf("the journal says %q, want ok", st)
	}
}

// A batch takes its events and gives them back, in one step each way.
func TestABatchOpensAndClosesWithItsEvents(t *testing.T) {
	s := laneStore(t)
	for i := int64(1); i <= 3; i++ {
		addLane(t, s, fmt.Sprintf("e%d", i), "l", i)
	}
	if err := s.SetLaneEventScreened("e1", `{"id":"e1","meta":{"x":"y"}}`, "item-1", time.Time{}); err != nil {
		t.Fatal(err)
	}
	b := TurnBatch{ID: "b1", AgentID: "a", EventIDs: []string{"e1", "e2"}, Lanes: []string{"l"}, StartedAt: time.Now()}
	if err := s.StartTurnBatch(b); err != nil {
		t.Fatal(err)
	}
	evs, bs, err := s.OpenLanes("a")
	if err != nil || len(evs) != 3 || len(bs) != 1 {
		t.Fatalf("open: %d events, %d batches, %v", len(evs), len(bs), err)
	}
	if evs[0].EventID != "e1" || evs[0].BatchID != "b1" || !evs[0].Screened || evs[0].Item != "item-1" ||
		!strings.Contains(evs[0].EventJSON, `"x"`) || evs[0].Attempts != 1 || evs[2].BatchID != "" || evs[2].Attempts != 0 {
		t.Fatalf("events %+v", evs)
	}
	if !reflect.DeepEqual(bs[0].EventIDs, b.EventIDs) || bs[0].Attempt != 1 || !reflect.DeepEqual(bs[0].Lanes, b.Lanes) {
		t.Fatalf("batch %+v", bs[0])
	}
	// The same batch started again is the next attempt.
	if err := s.StartTurnBatch(b); err != nil {
		t.Fatal(err)
	}
	if _, bs, _ = s.OpenLanes("a"); bs[0].Attempt != 2 {
		t.Fatalf("attempt %d, want 2", bs[0].Attempt)
	}
	if err := s.FinishTurnBatch("b1", LaneDone, ""); err != nil {
		t.Fatal(err)
	}
	evs, bs, _ = s.OpenLanes("a")
	if len(evs) != 1 || evs[0].EventID != "e3" || len(bs) != 0 {
		t.Fatalf("after finishing: %+v %+v", evs, bs)
	}
	for _, id := range []string{"e1", "e2"} {
		if st := rowStatus(t, s, id); st != TurnOK {
			t.Errorf("%s: %q, want ok", id, st)
		}
	}
	if st := rowStatus(t, s, "e3"); st != TurnRunning {
		t.Errorf("e3: %q, want running", st)
	}
	var body string
	if err := s.db.QueryRow(`SELECT event_json FROM lane_events WHERE event_id = 'e1'`).Scan(&body); err != nil || body != "" {
		t.Errorf("a finished event keeps its text: %q %v", body, err)
	}
}

// A row a task took over keeps saying so when the batch ends.
func TestFinishingABatchKeepsAHandedOffRow(t *testing.T) {
	s := laneStore(t)
	addLane(t, s, "e1", "l", 1)
	if err := s.StartTurnBatch(TurnBatch{ID: "b", AgentID: "a", EventIDs: []string{"e1"}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TakeOverRequest(Task{RequestID: "e1", AgentID: "a", Title: "x", Goal: "y"}, "long"); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishTurnBatch("b", LaneDone, ""); err != nil {
		t.Fatal(err)
	}
	if st := rowStatus(t, s, "e1"); st != TurnHandedOff {
		t.Errorf("%q, want handed_off", st)
	}
}

// Split gives a batch's events back to their lanes, remembering how often
// each was in a turn that died.
func TestSplittingABatchPutsItsEventsBack(t *testing.T) {
	s := laneStore(t)
	addLane(t, s, "e1", "l", 1)
	addLane(t, s, "e2", "l", 2)
	b := TurnBatch{ID: "b", AgentID: "a", EventIDs: []string{"e1", "e2"}}
	_ = s.StartTurnBatch(b)
	_ = s.StartTurnBatch(b)
	if err := s.SplitTurnBatch("b", true); err != nil {
		t.Fatal(err)
	}
	evs, bs, _ := s.OpenLanes("a")
	if len(bs) != 0 || len(evs) != 2 || evs[0].BatchID != "" || evs[0].Attempts != 2 || evs[1].Attempts != 2 {
		t.Fatalf("%+v %+v", evs, bs)
	}
}

// What lanes own is hidden from the older recovery, which would run it again
// or call it abandoned; releasing it hands it back whole.
func TestTheOldRecoveryDoesNotSeeWhatLanesOwn(t *testing.T) {
	s := laneStore(t)
	addLane(t, s, "e1", "l", 1)
	if _, err := s.StartAgentTurn(AgentTurn{ID: "o", AgentID: "a", EventID: "other", EventKind: "k", EventJSON: "{}", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	got, err := s.ReapStaleTurns(time.Now(), 3)
	if err != nil || len(got) != 1 || got[0].EventID != "other" {
		t.Fatalf("reaped %+v %v, want only the other", got, err)
	}
	if err := s.FinishAgentTurn("other", TurnOK, ""); err != nil { // handed on, and done
		t.Fatal(err)
	}
	n, err := s.ReleaseLanes("a")
	if err != nil || n != 1 {
		t.Fatalf("released %d %v", n, err)
	}
	time.Sleep(2 * time.Millisecond)
	if got, _ = s.ReapStaleTurns(time.Now(), 3); len(got) != 1 || got[0].EventID != "e1" || got[0].Status != TurnInterrupted {
		t.Fatalf("after release: %+v", got)
	}
	if evs, _, _ := s.OpenLanes("a"); len(evs) != 0 {
		t.Fatalf("still in a lane: %+v", evs)
	}
}

// A process without lanes finished what they had waiting: lanes do not run it
// again, and its row keeps saying how it ended.
func TestWhatWasFinishedElsewhereIsClosed(t *testing.T) {
	s := laneStore(t)
	for i, id := range []string{"ok", "failed", "open"} {
		addLane(t, s, id, "l", int64(i))
	}
	_ = s.StartTurnBatch(TurnBatch{ID: "b", AgentID: "a", EventIDs: []string{"ok", "failed"}})
	_ = s.FinishAgentTurn("ok", TurnOK, "")
	_ = s.FinishAgentTurn("failed", TurnFailed, "no luck")
	if n, err := s.CloseFinishedLanes("a"); err != nil || n != 2 {
		t.Fatalf("closed %d %v, want 2", n, err)
	}
	if evs, _, _ := s.OpenLanes("a"); len(evs) != 1 || evs[0].EventID != "open" {
		t.Fatalf("open: %+v", evs)
	}
	if err := s.FinishTurnBatch("b", LaneDone, ""); err != nil {
		t.Fatal(err)
	}
	if st := rowStatus(t, s, "failed"); st != TurnFailed {
		t.Fatalf("the failed one says %q", st)
	}
}

// A turn that failed without ending the process is not held against its events.
func TestSplittingAFailedTurnForgetsIt(t *testing.T) {
	s := laneStore(t)
	addLane(t, s, "e1", "l", 1)
	_ = s.StartTurnBatch(TurnBatch{ID: "b", AgentID: "a", EventIDs: []string{"e1"}})
	if err := s.SplitTurnBatch("b", false); err != nil {
		t.Fatal(err)
	}
	if evs, _, _ := s.OpenLanes("a"); len(evs) != 1 || evs[0].Attempts != 0 || evs[0].BatchID != "" {
		t.Fatalf("%+v", evs)
	}
}

// A message that waited is handed back as begun now: what was said in its chat
// while it waited is no answer to it. One that was in a turn keeps its start.
func TestReleasingSaysWhenEachBegan(t *testing.T) {
	s := laneStore(t)
	addLane(t, s, "waited", "l", 1)
	addLane(t, s, "begun", "l", 2)
	old := time.Now().Add(-time.Hour)
	if _, err := s.exec(`UPDATE agent_turns SET started_at = ?`, old); err != nil {
		t.Fatal(err)
	}
	_ = s.StartTurnBatch(TurnBatch{ID: "b", AgentID: "a", EventIDs: []string{"begun"}})
	begun, _, _ := s.AgentTurnByEvent("begun")
	if time.Since(begun.StartedAt) > time.Minute {
		t.Fatalf("its turn started at %v by the journal", begun.StartedAt)
	}
	time.Sleep(5 * time.Millisecond)
	from := time.Now()
	if _, err := s.ReleaseLanes("a"); err != nil {
		t.Fatal(err)
	}
	if row, _, _ := s.AgentTurnByEvent("waited"); row.StartedAt.Before(from) {
		t.Errorf("the one that waited began at %v", row.StartedAt)
	}
	if row, _, _ := s.AgentTurnByEvent("begun"); !row.StartedAt.Before(from) {
		t.Errorf("the one in a turn began at %v", row.StartedAt)
	}
}

func TestTurnSendsSayWhatWentAndWhatMayHave(t *testing.T) {
	s := laneStore(t)
	for i, id := range []string{"s1", "s2", "s3"} {
		if err := s.BeginTurnSend(TurnSend{ID: id, BatchID: "b", ChannelID: "wa", Chat: "c", Thread: "t", Content: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	_ = s.EndTurnSend("s1", true)
	_ = s.EndTurnSend("s2", false)
	got, err := s.TurnSends("b")
	if err != nil || len(got) != 3 {
		t.Fatalf("%+v %v", got, err)
	}
	if got[0].Status != SendSent || got[1].Status != SendFailed || got[2].Status != SendUnknown || got[0].Thread != "t" {
		t.Fatalf("%+v", got)
	}
}

func TestMovingAnItemMovesOnlyWhatWaits(t *testing.T) {
	s := laneStore(t)
	addLane(t, s, "e1", "l", 1)
	addLane(t, s, "e2", "l", 2)
	_ = s.SetLaneEventScreened("e1", "{}", "old", time.Time{})
	_ = s.SetLaneEventScreened("e2", "{}", "old", time.Time{})
	_ = s.CloseLaneEvent("e1", LaneDone, "")
	if n, err := s.MoveLaneItem("a", "old", "new"); err != nil || n != 1 {
		t.Fatalf("%d %v", n, err)
	}
	evs, _, _ := s.OpenLanes("a")
	if evs[0].Item != "new" {
		t.Fatalf("%+v", evs)
	}
}

func TestPruningLanesKeepsWhatIsOpenAndWhatDied(t *testing.T) {
	s := laneStore(t)
	for i, id := range []string{"done", "open", "dead"} {
		addLane(t, s, id, "l", int64(i))
	}
	_ = s.StartTurnBatch(TurnBatch{ID: "b", AgentID: "a", EventIDs: []string{"done"}})
	_ = s.BeginTurnSend(TurnSend{ID: "s", BatchID: "b"})
	_ = s.FinishTurnBatch("b", LaneDone, "")
	_ = s.CloseLaneEvent("dead", LaneDead, "gave up")
	if _, err := s.PruneLanes(time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]int{
		`SELECT COUNT(*) FROM lane_events`: 2, `SELECT COUNT(*) FROM turn_batches`: 0, `SELECT COUNT(*) FROM turn_sends`: 0} {
		var n int
		if err := s.db.QueryRow(q).Scan(&n); err != nil || n != want {
			t.Errorf("%s = %d %v, want %d", q, n, err, want)
		}
	}
}

// A database that is really full refuses the row and says so; nothing is
// half written, and it works again once there is room.
func TestAFullDatabaseRefusesWhole(t *testing.T) {
	s := laneStore(t)
	addLane(t, s, "e1", "l", 1)
	addLane(t, s, "e2", "l", 2)
	var pages int
	if err := s.db.QueryRow(`PRAGMA page_count`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	var max int
	if err := s.db.QueryRow(fmt.Sprintf(`PRAGMA max_page_count = %d`, pages)).Scan(&max); err != nil {
		t.Fatal(err)
	}
	big := strings.Repeat("x", 1<<20)
	if _, err := s.AddLaneEvent(LaneEvent{EventID: "e3", AgentID: "a", Lane: "l", Pos: 3, EventJSON: big}); err == nil {
		t.Fatal("a full database took the event")
	}
	if err := s.StartTurnBatch(TurnBatch{ID: "b", AgentID: "a", EventIDs: []string{"e1", "e2"}, Lanes: []string{big}}); err == nil {
		t.Fatal("a full database took the batch")
	}
	evs, bs, err := s.OpenLanes("a")
	if err != nil || len(bs) != 0 || len(evs) != 2 || evs[0].BatchID != "" || evs[0].Attempts != 0 {
		t.Fatalf("half a claim was left: %+v %+v %v", evs, bs, err)
	}
	if err := s.db.QueryRow(`PRAGMA max_page_count = 1000000`).Scan(&max); err != nil {
		t.Fatal(err)
	}
	if st, err := s.AddLaneEvent(LaneEvent{EventID: "e3", AgentID: "a", Lane: "l", Pos: 3, EventJSON: big}); err != nil || st != LaneAdded {
		t.Fatalf("with room again: %v %v", st, err)
	}
}

// Switched off and on again, with the event still not finished: the recovery
// sends it back, and it must be taken.
func TestAReleasedEventCanBeTakenAgain(t *testing.T) {
	s := laneStore(t)
	add := func(status string) string {
		got, err := s.AddLaneEvent(LaneEvent{EventID: "e1", AgentID: "a", Lane: "l", Pos: 1, EventJSON: "{}", Status: status})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	add("")
	if n, err := s.ReleaseLanes("a"); err != nil || n != 1 {
		t.Fatalf("released %d %v", n, err)
	}
	if got := add(""); got != LaneAdded {
		t.Fatalf("taken again: %s", got)
	}
	if evs, _, err := s.OpenLanes("a"); err != nil || len(evs) != 1 || evs[0].EventJSON != "{}" {
		t.Fatalf("open: %+v %v", evs, err)
	}
}

// Its turn ended before the disk would take it, so it is stored over.
func TestAnEventCanBeStoredClosed(t *testing.T) {
	s := laneStore(t)
	if got, err := s.AddLaneEvent(LaneEvent{EventID: "e1", AgentID: "a", Lane: "l", Status: LaneDone}); err != nil || got != LaneAdded {
		t.Fatal(got, err)
	}
	if got, _ := s.AddLaneEvent(LaneEvent{EventID: "e1", AgentID: "a", Lane: "l"}); got != LaneClosed {
		t.Fatalf("a repeat of it is %s", got)
	}
}

// A process that never had lanes writes nothing about them when it starts.
func TestReleasingNothingWritesNothing(t *testing.T) {
	s := laneStore(t)
	if _, err := s.exec(`PRAGMA query_only = ON`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ReleaseLanes("a"); err != nil || n != 0 {
		t.Fatalf("released %d %v, want nothing and no write", n, err)
	}
	if _, err := s.exec(`PRAGMA query_only = OFF`); err != nil {
		t.Fatal(err)
	}
	// A turn with none of its events open is still something to close.
	if _, err := s.exec(`INSERT INTO turn_batches (id, agent_id, lanes, event_ids, status, attempt, started_at) VALUES ('b', 'a', '[]', '[]', 'open', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReleaseLanes("a"); err != nil {
		t.Fatal(err)
	}
	var st string
	if err := s.queryRow(`SELECT status FROM turn_batches WHERE id = 'b'`).Scan(&st); err != nil || st != laneReleased {
		t.Fatalf("the open turn is %q %v, want released", st, err)
	}
}
