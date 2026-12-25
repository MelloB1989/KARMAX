package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

const reviewOK = `echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","num_turns":1,"usage":{}}'` + "\n"

func reviewLines(t *testing.T, path string) int {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(b), "\n")
}

// Review: a session that dies without reading leaves no mark: the question is
// not lost, for its trigger is free to be run again.
func TestReviewASessionDeadAtTheStartLeavesNoMark(t *testing.T) {
	for _, way := range bothWays {
		t.Run(way, func(t *testing.T) {
			rt, k, ways := askingRig(t, "exit 1\n")
			err := ways[way](t.Context())
			row := triggerStatus(t, rt, "chat-monitor", "ev")
			if err == nil || row.Acted || row.Status == store.LoopTriggerDone || abandoned(t, rt) != 0 || k.run.asking != 0 {
				t.Errorf("err %v, row %+v, asking %d", err, row, k.run.asking)
			}
		})
	}
}

// Review: the conversation it resumes is gone, so it goes to a second process.
// Only that one has it, marked while it has it and not after.
func TestReviewAQuestionSentAgainToANewConversation(t *testing.T) {
	for _, way := range bothWays {
		for _, ending := range []string{"answers", "dies"} {
			t.Run(way+" "+ending, func(t *testing.T) {
				d := t.TempDir()
				got, gone, goOn, has := filepath.Join(d, "got"), filepath.Join(d, "gone"), filepath.Join(d, "go"), filepath.Join(d, "has")
				last := reviewOK + "cat >/dev/null\n"
				if ending == "dies" {
					last = "exit 1\n"
				}
				rt, k, ways := askingRig(t, `case " $* " in *" --resume "*) touch `+gone+`; echo "No conversation found with session ID: x" >&2; exit 1;; esac
read -r line
echo x >> `+got+`
if [ ! -e `+gone+` ]; then
`+reviewOK+`exit 0
fi
touch `+has+`
while [ ! -e `+goOn+` ]; do sleep 0.05; done
`+last)
				if err := ways[way](t.Context()); err != nil {
					t.Fatal(err)
				}
				time.Sleep(500 * time.Millisecond) // the first process is gone
				ended := make(chan error, 1)
				go func() { ended <- ways[way](t.Context()) }()
				waitForFile(t, has)
				during := triggerStatus(t, rt, "chat-monitor", "ev")
				if err := os.WriteFile(goOn, nil, 0o600); err != nil {
					t.Fatal(err)
				}
				err := <-ended
				after := triggerStatus(t, rt, "chat-monitor", "ev")
				if n := reviewLines(t, got); n != 2 {
					t.Errorf("read %d times, want once in each conversation", n)
				}
				if !during.Acted || after.Acted || (err != nil) != (ending == "dies") || k.run.asking != 0 {
					t.Errorf("err %v, during %+v, after %+v, asking %d", err, during, after, k.run.asking)
				}
			})
		}
	}
}

// Review: a session takes a part of the question and dies. No whole line
// reached it, so it did nothing, and the question must not count as acted.
func TestReviewAPartlyWrittenQuestion(t *testing.T) {
	rt, k, _ := askingRig(t, "head -c 100 >/dev/null\nexit 1\n")
	_, _, err := k.Session("s", "chat").Send(t.Context(), strings.Repeat("long ", 100000))
	row := triggerStatus(t, rt, "chat-monitor", "ev")
	if err == nil || row.Acted || k.run.asking != 0 {
		t.Errorf("err %v, row %+v", err, row)
	}
}

// Review: with every session taken until the caller's time is up, nothing is
// marked, and the caller hears that it was not answered.
func TestReviewAFullPoolLeavesNoMark(t *testing.T) {
	for _, way := range bothWays {
		t.Run(way, func(t *testing.T) {
			rt, k, ways := askingRig(t, "read -r line\n"+reviewOK)
			rt.circles.pool.Max = 1
			free, err := rt.circles.pool.Take(t.Context(), "another chat's")
			if err != nil {
				t.Fatal(err)
			}
			defer free()
			ctx, stop := context.WithTimeout(t.Context(), time.Second)
			defer stop()
			err = ways[way](ctx)
			row := triggerStatus(t, rt, "chat-monitor", "ev")
			if err == nil || row.Acted || k.run.asking != 0 || abandoned(t, rt) != 0 {
				t.Errorf("err %v, row %+v", err, row)
			}
		})
	}
}
