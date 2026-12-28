package ledger

import "testing"

// Both names have read a task: the one that read further counts, whichever it is, and nothing stays behind.
func TestARenamedSessionKeepsTheFurthestItRead(t *testing.T) {
	db := open(t)
	for _, c := range []struct {
		task, reader string
		seen         int64
	}{{"T1", "old", 90}, {"T1", "new", 5}, {"T2", "old", 5}, {"T2", "new", 90}, {"T3", "old", 7}, {"T4", "new", 8}} {
		if err := db.SetCursor(c.task, c.reader, c.seen); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []string{"old", "new"} {
		if err := db.AddAsker(n, t0); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := db.RenameSession("old", "new"); err != nil {
			t.Fatal(err)
		}
		for task, want := range map[string]int64{"T1": 90, "T2": 90, "T3": 7, "T4": 8} {
			if got, err := db.Cursor(task, "new"); err != nil || got != want {
				t.Errorf("%s: read up to %d, not %d (%v)", task, got, want, err)
			}
		}
		if has, err := db.HasName("old"); err != nil || has {
			t.Errorf("something is left under the old name (%v)", err)
		}
	}
	if has, err := db.HasName("new"); err != nil || !has {
		t.Errorf("nothing under the new name (%v)", err)
	}
}
