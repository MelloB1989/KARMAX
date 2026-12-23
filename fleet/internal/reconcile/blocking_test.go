package reconcile

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/observe"
)

func screen(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/screens/" + name + ".txt")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The screens are Claude Code 2.1.356's own, captured against a fake API.
func TestBlockingNamesWhatWaitsForAKey(t *testing.T) {
	idle := screen(t, "idle")
	const box = "\n──────────────\n❯ \n──────────────\n  ⏵⏵ bypass permissions on (shift+tab to cycle)\n"
	for _, c := range []struct{ name, screen, want string }{
		{"removal prompt", screen(t, "removal_prompt"), "a permission prompt"},
		{"permission prompt", screen(t, "permission_prompt"), "a permission prompt"},
		{"plan approval", screen(t, "plan_approval"), "a permission prompt"},
		{"question", screen(t, "question"), "a question"},
		{"auto mode check", screen(t, "auto_mode_check"), "a dialog"},
		{"model picker", screen(t, "model_picker"), "a dialog"},
		{"bypass warning", bypassDialog, Dialog(bypassDialog)},
		{"model switch", "Switch model?\n ❯ 1. Yes, switch to opus\n   2. No, keep the current model\n", SwitchDialog},
		{"idle", idle, ""},
		{"usage limit", screen(t, "usage_limit_wide"), ""},
		{"usage limit, narrow pane", screen(t, "usage_limit_narrow"), ""},
		{"usage limit, its line wrapped", box + "  Continuing automatically at 12:48am ·\n  esc to cancel\n  ⏵⏵ bypass permissions on\n", ""},
		{"usage limit, about to go on", box + "  Continuing shortly · esc to cancel\n", ""},
		{"a question under a usage limit", "  Continuing automatically at 12:48am · esc to cancel\n" + screen(t, "question"), "a question"},
		{"empty", "", ""},
		{"a dialog in the transcript", screen(t, "removal_prompt") + box, ""},
		{"a list typed in the box", "● ok\n──────────────\n❯ 1. do this\n  2. then that\n──────────────\n  ⏵⏵ bypass permissions on\n", ""},
		{"text that talks of prompts", "● Do you want to proceed? press esc to cancel" + strings.Repeat("\nline", 4) + box, ""},
	} {
		if got := Blocking(c.screen); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if Blocking(screen(t, "trust_dialog")) == "" {
		t.Error("the trust dialog takes keys")
	}
}

// upAt is agent-03's session s1 seen at a time, last active an hour before t0.
func upAt(at time.Time, status string) Obs {
	o := obs(status)
	o.Now, o.TranscriptMTime = at, t0.Add(-time.Hour)
	return o
}

func failure(kind string) observe.Event {
	ev, _ := observe.ParseEvents(strings.NewReader(`{"t":1,"event":"StopFailure","session":"s1","raw":{"hook_event_name":"StopFailure","error":"` + kind + `"}}`))
	return ev[0]
}

// A temporary API error is recorded and shown; the session's own hook continues it, so nothing is typed meanwhile.
func TestATemporaryAPIErrorIsShownAndNeverPrompted(t *testing.T) {
	for _, kind := range []string{"server_error", "overloaded", "unknown"} {
		o := upAt(t0, "idle")
		o.Events = []observe.Event{failure(kind)}
		st, acts := Decide(th(), State{Name: "agent-03", SessionID: "s1", Task: "T1"}, o)
		if st.APIError != kind || !st.Alerted["api_error"] || st.Phase == Cooling || st.Phase == Disabled {
			t.Errorf("%s: state %+v", kind, st)
		}
		if has(acts, Prompt) != nil || has(acts, Alert) != nil {
			t.Errorf("%s: acts %+v", kind, acts)
		}
		o = upAt(t0.Add(time.Minute), "busy")
		o.Events = []observe.Event{{Event: "UserPromptSubmit", Session: "s1"}, {Event: "Stop", Session: "s1"}}
		if st, _ = Decide(th(), st, o); st.APIError != "" || st.Alerted["api_error"] {
			t.Errorf("%s: still shown after a finished turn", kind)
		}
	}
}

func TestANudgeWaitsForTheHooksWake(t *testing.T) {
	st := State{Name: "agent-03", SessionID: "s1", Task: "T1", Phase: Waiting, LastBusy: t0.Add(-time.Hour), APIError: "server_error", APIErrorAt: t0}
	o := upAt(t0.Add(time.Minute), "idle")
	o.Owes = true
	if _, acts := Decide(th(), st, o); has(acts, Prompt) != nil {
		t.Errorf("prompted a minute after the error: %+v", acts)
	}
	o.Now = t0.Add(wakeWait + time.Second)
	if _, acts := Decide(th(), st, o); has(acts, Prompt) == nil {
		t.Error("a session its hook did not wake is never asked for its report")
	}
}

// Claude Code goes on by itself when the window resets: a turn it finished since needs no second "continue".
func TestNoResetPromptOnceClaudeCarriedOn(t *testing.T) {
	stop := observe.Event{Event: "Stop", Session: "s1"}
	for _, c := range []struct {
		name          string
		first, second []observe.Event // the tick of the limit, and the one after the reset
		want          bool
	}{
		{"nothing since", []observe.Event{stop, failure("rate_limit")}, nil, true},
		{"it finished a turn", []observe.Event{failure("rate_limit")}, []observe.Event{stop}, false},
		{"it ran a tool", []observe.Event{failure("rate_limit")}, []observe.Event{{Event: "PostToolUse", Session: "s1"}}, false},
		{"another session's turn", []observe.Event{failure("rate_limit")}, []observe.Event{{Event: "Stop", Session: "s9"}}, true},
	} {
		o := upAt(t0, "idle")
		o.Events = c.first
		st, _ := Decide(th(), State{Name: "agent-03", SessionID: "s1", Task: "T1"}, o)
		if st.Phase != Cooling {
			t.Fatalf("%s: phase %s", c.name, st.Phase)
		}
		o = upAt(st.CoolingUntil.Add(time.Second), "idle")
		o.Events = c.second
		st, acts := Decide(th(), st, o)
		if p := has(acts, Prompt); (p != nil && strings.Contains(p.Text, "has reset")) != c.want {
			t.Errorf("%s: %+v, want a reset prompt %v", c.name, acts, c.want)
		}
		if st.Phase == Cooling {
			t.Errorf("%s: still cooling", c.name)
		}
	}
}

func TestOneAlertWhenASessionGaveUp(t *testing.T) {
	o := upAt(t0, "idle")
	o.Events = []observe.Event{{Event: "ContinueGaveUp", Session: "s1"}}
	st, acts := Decide(th(), State{Name: "agent-03", SessionID: "s1", Task: "T1"}, o)
	if a := has(acts, Alert); a == nil || !strings.Contains(a.Text, "agent-03") {
		t.Fatalf("acts %+v", acts)
	}
	if _, acts = Decide(th(), st, o); has(acts, Alert) != nil {
		t.Error("alerted twice")
	}
	other := upAt(t0, "idle")
	other.Events = []observe.Event{{Event: "ContinueGaveUp", Session: "s9"}}
	if _, acts = Decide(th(), State{Name: "agent-03", SessionID: "s1"}, other); has(acts, Alert) != nil {
		t.Error("another session's hook alerted for this one")
	}
}

// At the reset the banner may still stand: Claude Code gets a few minutes to go on before it is prompted.
func TestTheResetPromptWaitsForTheBanner(t *testing.T) {
	st := State{Name: "agent-03", SessionID: "s1", Task: "T1", Phase: Cooling, CoolingUntil: t0}
	for _, c := range []struct {
		after time.Duration
		want  bool
	}{{time.Second, false}, {carryOnWait + time.Second, true}} {
		o := upAt(t0.Add(c.after), "idle")
		o.Screen = screen(t, "usage_limit_wide")
		var acts []Action
		if st, acts = Decide(th(), st, o); (has(acts, Prompt) != nil) != c.want {
			t.Errorf("%s after the reset: %+v, want a prompt %v", c.after, acts, c.want)
		}
	}
}
