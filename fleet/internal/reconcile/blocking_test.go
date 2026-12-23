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
