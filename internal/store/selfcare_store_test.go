package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/zap"
)

func selfcareStore(t *testing.T) *Store {
	t.Helper()
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestSelfcareRowsAreSavedTogether(t *testing.T) {
	s := selfcareStore(t)
	if err := s.SaveSelfcare(SelfcareRow{Kind: "fault", ID: "a", At: 1, Doc: "{}"}, SelfcareRow{Kind: "state", ID: "cursor", At: 2, Doc: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSelfcare(SelfcareRow{Kind: "fault", ID: "a", At: 3, Doc: "{\"n\":1}"}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.SelfcareRows("fault")
	if err != nil || len(rows) != 1 || rows[0].At != 3 || rows[0].Doc != "{\"n\":1}" {
		t.Fatalf("rows = %+v, %v", rows, err)
	}
	if err := s.SaveSelfcare(); err != nil {
		t.Errorf("saving nothing: %v", err)
	}
}

// Two windows that meet must neither skip a row nor read it twice.
func TestOutcomeWindowsMeetExactly(t *testing.T) {
	s := selfcareStore(t)
	t0 := time.Now().Add(-time.Hour)
	for i, st := range []string{"ok", "failed", "dead", "interrupted", "waiting"} {
		id := string(rune('a' + i))
		if err := s.StartLoopRun(LoopRun{ID: id, Loop: "l", StartedAt: t0}); err != nil {
			t.Fatal(err)
		}
		if err := s.FinishLoopRun(id, "l", st, "why "+st, 1, nil); err != nil {
			t.Fatal(err)
		}
		at := t0.Add(time.Duration(i) * time.Minute)
		if _, err := s.exec(`UPDATE loop_runs SET finished_at = ? WHERE id = ?`, at, id); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for i := 0; i < 5; i++ {
		rows, err := s.RunOutcomes(t0.Add(time.Duration(i)*time.Minute), t0.Add(time.Duration(i+1)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			got = append(got, r.Error)
			if r.Name != "l" || r.OK != (r.Error == "why ok") || !r.Began.Equal(t0) {
				t.Errorf("row %+v", r)
			}
		}
	}
	if len(got) != 3 {
		t.Errorf("read %q: parked and interrupted runs are neither good nor bad", got)
	}
}

func TestTurnOutcomes(t *testing.T) {
	s := selfcareStore(t)
	for _, st := range []string{TurnOK, TurnFailed, TurnHandedOff} {
		if _, err := s.StartAgentTurn(AgentTurn{ID: st, AgentID: "main", EventID: st, Attempt: 1}); err != nil {
			t.Fatal(err)
		}
		if err := s.FinishAgentTurn(st, st, "e"); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := s.TurnOutcomes(time.Now().Add(-time.Minute), time.Now().Add(time.Minute))
	if err != nil || len(rows) != 2 || rows[0].Name != "main" {
		t.Errorf("rows = %+v, %v", rows, err)
	}
}

// An event a subscriber got past is a success, unless it was given up on.
func TestDeliveryOutcomes(t *testing.T) {
	s := selfcareStore(t)
	for _, id := range []string{"e1", "e2", "e3", "e4"} {
		kind := "comms.message"
		if id == "e4" {
			kind = "other"
		}
		seq, err := s.AppendLogEvent(LogEvent{ID: id, Workspace: DefaultWorkspace, Kind: kind, CreatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		if id == "e1" {
			if err := s.RecordDeadLetter(DeadLetter{Subscriber: "router", EventSeq: seq, EventID: id, Kind: kind, Attempts: 3, LastError: "nobody home"}); err != nil {
				t.Fatal(err)
			}
		}
		if id == "e2" {
			if err := s.SetConsumerOffset("router", DefaultWorkspace, seq); err != nil {
				t.Fatal(err)
			}
		}
	}
	rows, err := s.DeliveryOutcomes(time.Now().Add(-time.Minute), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	var good, bad int
	for _, r := range rows {
		if r.Name != "router/comms.message" {
			t.Errorf("row %+v", r)
		}
		if r.OK {
			good++
		} else {
			bad++
		}
	}
	if good != 1 || bad != 1 {
		t.Errorf("%d good, %d bad: %+v", good, bad, rows)
	}
}

// A copy of a database in use holds what was committed and leaves the source
// alone.
func TestCopySQLite(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "a b?.db")
	s, err := New("file:"+filepath.Join(dir, "live.db")+"?_journal_mode=WAL", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.SaveSelfcare(SelfcareRow{Kind: "k", ID: "in the wal", Doc: "x"}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(filepath.Join(dir, "live.db"))
	dst := filepath.Join(dir, "it's a copy.db")
	if err := CopySQLite("file:"+filepath.Join(dir, "live.db")+"?_journal_mode=WAL", dst); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "live.db"))
	if string(before) != string(after) {
		t.Error("copying changed the source")
	}
	c, err := New(dst, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if rows, err := c.SelfcareRows("k"); err != nil || len(rows) != 1 {
		t.Errorf("the copy holds %+v, %v", rows, err)
	}
	// A database nobody has open has no write-ahead files to share.
	s.Close()
	if err := CopySQLite(filepath.Join(dir, "live.db"), filepath.Join(dir, "closed.db")); err != nil {
		t.Errorf("copying a closed database: %v", err)
	}
	if err := CopySQLite(src, filepath.Join(dir, "x.db")); err == nil {
		t.Error("a source that is not there was copied")
	}
	if _, err := os.Stat(src); err == nil {
		t.Error("looking for a source created it")
	}
	if err := CopySQLite("postgres://h/db", filepath.Join(dir, "y.db")); err == nil {
		t.Error("a server database was accepted")
	}
}
