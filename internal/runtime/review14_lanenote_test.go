package runtime

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// A stop without lanes notes a question "none"; the next process has lanes,
// whose turn answers it and is killed before it closes the row. A process
// without lanes then finds the old note: it must not outweigh the lane's send.
func TestReview14AnOldNoteDoesNotHideALanesAnswer(t *testing.T) {
	for _, ledger := range []string{"1", ""} {
		for name, forget := range map[string]bool{"the note is there": false, "control, no note": true} {
			t.Run(name+", ledger "+ledger, func(t *testing.T) {
				const early = "Ten past nine, from the north pier."
				w := newStopStart(t)
				t.Setenv("KARMAX_COMMS_SEND_ONCE", ledger)
				rt, a, stop := w.start()
				w.ask(rt, a)
				stop()
				if raw, found, _ := w.rt.store.TurnNote("question"); !found {
					t.Fatalf("the stop wrote no note (%q)", raw)
				}

				sent := make(chan struct{}, 9)
				w.first = func(ctx context.Context) {
					if err := w.send(ctx, early); err != nil {
						t.Error(err)
					}
					sent <- struct{}{}
				}
				t.Setenv("KARMAX_COALESCE", "1")
				w.start() // never stopped before the next: it was killed
				select {
				case <-sent:
				case <-time.After(20 * time.Second):
					t.Fatal("the lane's turn did not begin")
				}
				raw, found, _ := w.rt.store.TurnNote("question")
				t.Logf("with the lane at work, the note: %q %v", raw, found)
				if forget {
					must(t, w.rt.store.ForgetTurnNote("question"))
				}

				w.mu.Lock()
				w.hold = false
				w.mu.Unlock()
				t.Setenv("KARMAX_COALESCE", "")
				w.start()
				waitUntil(t, "the question's end", func() bool {
					s := w.status("question")
					return s != store.TurnRunning && s != store.TurnInterrupted
				})
				if e, n := w.count(early), w.count(theAnswer); e != 1 || n != 0 {
					t.Errorf("answered %d time(s) by the lane and %d time(s) more after it; row %s", e, n, w.status("question"))
				}
			})
		}
	}
}
