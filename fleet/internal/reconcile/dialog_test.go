package reconcile

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/observe"
)

const unknownDialog = "● ok\n\n  Try the new thing?\n  ❯ 1. Yes\n    2. No\n  enter to confirm · esc to cancel\n"

// A slot without a task that stands at a dialog fleetd does not know, busy
// for Claude Code, is put in a fresh session; the operator is told once.
func TestAnEmptySlotAtAnUnknownDialogIsRotatedAndToldOnce(t *testing.T) {
	st, alerts, rotated := State{Name: "agent-03"}, 0, 0
	for i := range 20 { // 10 minutes, the dialog there again in every session
		o := obs("busy")
		o.Now, o.Screen = t0.Add(time.Duration(i)*30*time.Second), unknownDialog
		var acts []Action
		st, acts = Decide(th(), st, o)
		if r := has(acts, Rotate); r != nil {
			if rotated++; r.Session != "s1" || r.Reason != ReasonDialog || i < 4 {
				t.Fatalf("look %d: %+v", i, r)
			}
		}
		if has(acts, Alert) != nil {
			alerts++
		}
	}
	if rotated == 0 || alerts != 1 {
		t.Fatalf("%d rotations, %d alerts, want some and 1", rotated, alerts)
	}
}

func TestADialogIsLeftToWhoeverItIsFor(t *testing.T) {
	for name, set := range map[string]func(*State, *Obs){
		"a task":           func(s *State, _ *Obs) { s.Task = "T1" },
		"a person there":   func(_ *State, o *Obs) { o.Attached = true },
		"a draft":          func(_ *State, o *Obs) { o.Taken = "a draft stands in its input box" },
		"a permission":     func(_ *State, o *Obs) { o.Screen = "Do you want to proceed?\n" + unknownDialog },
		"no dialog":        func(_ *State, o *Obs) { o.Screen = "──────\n❯ \n──────\n" },
		"a question waits": func(_ *State, o *Obs) { o.Asking = true },
		"an open turn": func(_ *State, o *Obs) {
			if o.Now.Equal(t0) {
				o.Events = []observe.Event{{T: t0.Unix(), Event: "UserPromptSubmit", Session: "s1"}}
			}
		},
		"a turn known by its tools": func(_ *State, o *Obs) {
			if o.Now.Equal(t0) {
				o.Events = []observe.Event{{T: t0.Unix(), Event: "PreToolUse", Session: "s1"}}
			}
		},
		"a turn seen before": func(s *State, o *Obs) {
			if o.Now.Equal(t0) {
				s.SessionID, s.TurnOpen = "s1", true
			}
		},
		"a person left a minute ago": func(s *State, _ *Obs) { s.AttachedAt = t0.Add(-time.Minute) },
		"gone in between": func(_ *State, o *Obs) {
			if o.Now.Equal(t0.Add(time.Minute)) {
				o.Screen = ""
			}
		},
	} {
		st := State{Name: "agent-03"}
		for i := range 6 {
			o := obs("busy")
			o.Now, o.Screen = t0.Add(time.Duration(i)*30*time.Second), unknownDialog
			set(&st, &o)
			var acts []Action
			if st, acts = Decide(th(), st, o); has(acts, Rotate) != nil {
				t.Errorf("%s: rotated at look %d", name, i)
				break
			}
		}
	}
}

// A session in an open turn at an unknown dialog is kept for as long as it
// stands there, and the operator is told once; after its turn it is rotated.
func TestAnOpenTurnAtAnUnknownDialogIsToldNotRotated(t *testing.T) {
	for _, status := range []string{"busy", "idle"} {
		st, alerts := State{Name: "agent-03"}, 0
		for i := range 240 { // 2 hours
			o := obs(status)
			o.Now, o.Screen = t0.Add(time.Duration(i)*30*time.Second), unknownDialog
			if i == 0 {
				o.Events = []observe.Event{{T: t0.Unix(), Event: "UserPromptSubmit", Session: "s1"}}
			}
			var acts []Action
			if st, acts = Decide(th(), st, o); has(acts, Rotate) != nil {
				t.Fatalf("%s: rotated at look %d", status, i)
			}
			if has(acts, Alert) != nil {
				alerts++
			}
		}
		if alerts != 1 {
			t.Errorf("%s: %d alerts, want 1", status, alerts)
		}
		o := obs("busy")
		o.Now, o.Screen = t0.Add(3*time.Hour), unknownDialog
		o.Events = []observe.Event{{T: o.Now.Unix(), Event: "Stop", Session: "s1"}}
		if _, acts := Decide(th(), st, o); has(acts, Rotate) == nil {
			t.Errorf("%s: not rotated once its turn was over", status)
		}
	}
}
