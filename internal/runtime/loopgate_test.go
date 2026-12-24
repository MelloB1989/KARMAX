package runtime

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Every loop compiled into KARMAX is on loopAnswers, with a reason: a new
// one has to say whether it answers people before it ships.
func TestEveryLoopSaysWhetherItAnswersPeople(t *testing.T) {
	name := regexp.MustCompile(`Name:\s+"([a-z0-9-]+)"`)
	var missing []string
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, at := range regexp.MustCompile(`loopkit\.Loop\{`).FindAllStringIndex(src, -1) {
			end := min(len(src), at[1]+400)
			m := name.FindStringSubmatch(src[at[1]:end])
			if m == nil {
				continue
			}
			if c, ok := loopAnswers[m[1]]; !ok || c.why == "" {
				missing = append(missing, f+": "+m[1])
			}
		}
	}
	if len(missing) > 0 {
		t.Errorf("loops that do not say whether they answer people: %q", missing)
	}
	for n, c := range loopAnswers {
		if c.why == "" {
			t.Errorf("%s has no reason", n)
		}
	}
}

// A loop that answers a person on its trigger's event is asked at the wire;
// a reading loop and a scheduled run are not.
func TestOnlyLoopsThatAnswerPeopleAreGated(t *testing.T) {
	c := newClaims(t, "on", "1")
	msg := loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{"event_id": "b1", "event_kind": string(gchatMessageKind)}}
	for _, tc := range []struct {
		loop string
		t    loopkit.Trigger
		want bool
	}{
		{"gchat-watch", msg, true},
		{"gchat-source", msg, false},
		{"memory-review", msg, false},
		{"gchat-watch", loopkit.Trigger{Kind: loopkit.TriggerSchedule}, false},
		{"some-workflow", loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{"event_id": "b2", "event_kind": string(bus.EventTimerFired)}}, false},
	} {
		a, ok := comms.AnsweringOf(c.rt.loopAnswering(t.Context(), tc.loop, tc.t))
		if ok != tc.want || ok && (a.Who != "route" || len(a.Events) != 1) {
			t.Errorf("%s: %+v %v", tc.loop, a, ok)
		}
	}
	off := newClaims(t, "on", "")
	if _, ok := comms.AnsweringOf(off.rt.loopAnswering(t.Context(), "gchat-watch", msg)); ok {
		t.Error("claims off: a loop is gated")
	}
}
