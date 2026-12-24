package claudehooks

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

const wakeText = "The last turn ended on a temporary API error, not because the work was done. Continue from where you stopped.\n"

// rig is a Claude Code home with one session, s1, whose turn p1 failed.
type rig struct {
	t                 *testing.T
	home, script, log string
	delays            string
	args              []string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	home := filepath.Join(t.TempDir(), "a home") // a path with a space, everywhere
	r := &rig{t: t, home: home, script: filepath.Join(home, "the hooks", "continue.sh"), log: filepath.Join(home, "s1.jsonl"), delays: "0.05"}
	for _, d := range []string{filepath.Dir(r.script), filepath.Join(home, ".claude", "sessions")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	testexec.WriteScript(t, r.script, string(Continue))
	r.session("s1")
	r.say("p1")
	return r
}

func (r *rig) write(path, text string, flag int) {
	r.t.Helper()
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|flag, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		r.t.Fatal(err)
	}
}

// say adds a user's message to the transcript.
func (r *rig) say(prompt string) {
	r.t.Helper()
	r.write(r.log, `{"type":"user","promptId":"`+prompt+`","message":{"role":"user","content":"go \"error\": \"x\""}}`+"\n", os.O_APPEND)
}

// session is the session the running Claude Code has open.
func (r *rig) session(id string) {
	r.t.Helper()
	r.write(filepath.Join(r.home, ".claude", "sessions", "42.json"), `{"pid":42,"sessionId":"`+id+`","status":"idle"}`, os.O_TRUNC)
}

func payload(over map[string]string, log string) string {
	m := map[string]string{"session_id": "s1", "transcript_path": log, "prompt_id": "p1", "hook_event_name": "StopFailure",
		"error": "server_error", "last_assistant_message": `API Error "error": "invalid_request" "agent_id": "a1"`}
	for k, v := range over {
		if m[k] = v; v == "" {
			delete(m, k)
		}
	}
	b, _ := json.Marshal(m)
	return string(b)
}

// run runs the hook's own command line as Claude Code does, and says whether it woke the session.
func (r *rig) run(over map[string]string) bool {
	r.t.Helper()
	line := StopFailure(r.script).Hooks[0].Command
	for _, a := range r.args {
		line += " " + Quote(a)
	}
	cmd := exec.Command("sh", "-c", line)
	cmd.Env = []string{"HOME=" + r.home, "PATH=" + os.Getenv("PATH"), "FLEET_CONTINUE_DELAYS=" + r.delays}
	cmd.Stdin = strings.NewReader(payload(over, r.log))
	var errb strings.Builder
	cmd.Stderr = &errb
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil && errb.Len() == 0:
		return false
	case errors.As(err, &exit) && exit.ExitCode() == 2 && errb.String() == wakeText:
		return true
	}
	r.t.Fatalf("hook: %v, stderr %q", err, errb.String())
	return false
}

func (r *rig) count() string { return filepath.Join(r.home, ".claude", "fleet", "continue", "s1") }

func TestContinueWakesOnlyOnTemporaryErrors(t *testing.T) {
	t.Parallel()
	agents := "server_error overloaded unknown"
	for _, c := range []struct {
		err, types string
		want       bool
	}{
		{"server_error", "", true}, {"overloaded", "", true}, {"rate_limit", "", true}, {"unknown", "", true},
		{"authentication_failed", "", false}, {"billing_error", "", false}, {"invalid_request", "", false},
		{"account_on_hold", "", false}, {"max_output_tokens", "", false}, {"", "", false},
		{"server_error", agents, true}, {"overloaded", agents, true}, {"unknown", agents, true}, {"rate_limit", agents, false},
	} {
		t.Run(c.err+"/"+c.types, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			if c.types != "" {
				r.args = []string{c.types}
			}
			if got := r.run(map[string]string{"error": c.err}); got != c.want {
				t.Errorf("woken = %v, want %v", got, c.want)
			}
		})
	}
}

func TestContinueNeedsNoTranscript(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.log = filepath.Join(r.home, "none.jsonl")
	if !r.run(map[string]string{"prompt_id": ""}) {
		t.Error("not woken without a transcript to read")
	}
}

// Claude Code continues by itself once a usage limit resets, unless the person pressed Esc: neither is the hook's.
func TestContinueLeavesAUsageLimitThatResets(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		err, msg string
		want     bool
	}{
		{"rate_limit", "You've hit your limit · resets 12:48am (Asia/Kolkata)", false},
		{"rate_limit", `He said "stop" · resets Jan 3 at 9am`, false},
		{"rate_limit", "API Error: Request rejected (429) · Rate limited", true},
		{"rate_limit", "", true},
		{"server_error", "You've hit your limit · resets 12:48am", true},
	} {
		r := newRig(t)
		if got := r.run(map[string]string{"error": c.err, "last_assistant_message": c.msg}); got != c.want {
			t.Errorf("%s %q: woken = %v, want %v", c.err, c.msg, got, c.want)
		}
		if _, err := os.Stat(r.count()); (err == nil) != c.want {
			t.Errorf("%s %q: counted %v, want %v", c.err, c.msg, err == nil, c.want)
		}
	}
}

func TestContinueLeavesASubagentsFailure(t *testing.T) {
	t.Parallel()
	if newRig(t).run(map[string]string{"agent_id": "a1"}) {
		t.Error("a subagent's failure woke the main session")
	}
}

// Someone moved on during the wait: the session is left be. Each case changes something after the hook began.
func TestContinueLeavesASessionSomeoneContinued(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		over  map[string]string
		after func(*rig)
		want  bool
	}{
		"typed a message":            {after: func(r *rig) { r.say("p2") }},
		"typed, no prompt ids":       {over: map[string]string{"prompt_id": ""}, after: func(r *rig) { r.say("p2") }},
		"cleared the conversation":   {after: func(r *rig) { r.session("s2") }},
		"closed Claude Code":         {after: func(r *rig) { os.Remove(filepath.Join(r.home, ".claude", "sessions", "42.json")) }},
		"a late line of the turn":    {after: func(r *rig) { r.say("p1") }, want: true},
		"only the assistant's lines": {after: func(r *rig) { r.write(r.log, `{"type":"assistant"}`+"\n", os.O_APPEND) }, want: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.delays = "1"
			done := make(chan bool)
			go func() { done <- r.run(c.over) }()
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				if fi, err := os.Stat(r.count()); err == nil && fi.Size() > 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the hook never began")
				}
			}
			c.after(r)
			if got := <-done; got != c.want {
				t.Errorf("woken = %v, want %v", got, c.want)
			}
		})
	}
}

// The user's settings and the desk's both carry the hook, each with its own copy of the script.
func TestContinueWakesOnceForTwoHooks(t *testing.T) {
	t.Parallel()
	for _, ids := range []bool{true, false} {
		r := newRig(t)
		over := map[string]string{}
		if !ids {
			over["prompt_id"] = ""
		}
		var wg sync.WaitGroup
		woken := make([]bool, 6)
		for i := range woken {
			wg.Add(1)
			go func() { defer wg.Done(); woken[i] = r.run(over) }()
		}
		wg.Wait()
		n := 0
		for _, w := range woken {
			if w {
				n++
			}
		}
		if b, _ := os.ReadFile(r.count()); n != 1 || len(b) != 1 {
			t.Errorf("prompt ids %v: woken %d times, counted %d, want once", ids, n, len(b))
		}
		r.say("p2")
		if !r.run(map[string]string{"prompt_id": "p2"}) {
			t.Errorf("prompt ids %v: the next failure woke nothing", ids)
		}
	}
}

func TestContinueBacksOff(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		failures int    // before this one
		want     string // the delay it sleeps
	}{{0, "30"}, {1, "60"}, {2, "120"}, {3, "240"}, {4, "300"}, {5, "300"}, {99, "300"}} {
		r := newRig(t)
		bin := t.TempDir()
		slept := filepath.Join(bin, "slept")
		fake := filepath.Join(bin, "sleep")
		testexec.WriteScript(t, fake, "#!/bin/sh\necho \"$1\" >'"+slept+"'\n")
		if err := os.MkdirAll(filepath.Dir(r.count()), 0o755); err != nil {
			t.Fatal(err)
		}
		r.write(r.count(), strings.Repeat("\n", c.failures), 0)
		cmd := exec.Command("sh", r.script)
		cmd.Env = []string{"HOME=" + r.home, "PATH=" + bin + ":" + os.Getenv("PATH")}
		cmd.Stdin = strings.NewReader(payload(nil, r.log))
		cmd.Run()
		if b, _ := os.ReadFile(slept); strings.TrimSpace(string(b)) != c.want {
			t.Errorf("after %d failures it slept %q, want %s", c.failures, b, c.want)
		}
	}
}

func TestContinueGivesUpAndStartsAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	told := filepath.Join(r.home, "told")
	tell := filepath.Join(r.home, "tell it.sh")
	testexec.WriteScript(t, tell, "#!/bin/sh\ncat >>'"+told+"'\n")
	r.args = []string{"server_error", tell}
	if err := os.MkdirAll(filepath.Dir(r.count()), 0o755); err != nil {
		t.Fatal(err)
	}
	r.write(r.count(), strings.Repeat("\n", 99), 0)
	fail := func(n int) bool {
		p := fmt.Sprintf("q%d", n)
		r.say(p)
		return r.run(map[string]string{"prompt_id": p})
	}
	if !fail(100) {
		t.Error("the 100th failure was not woken")
	}
	if _, err := os.Stat(told); err == nil {
		t.Error("it said it gave up before it did")
	}
	if fail(101) || fail(102) {
		t.Error("woken past 100")
	}
	if b, _ := os.ReadFile(told); string(b) != `{"hook_event_name":"ContinueGaveUp","session_id":"s1"}`+"\n" {
		t.Errorf("told %q, want once", b)
	}
	quiet := func(d time.Duration) {
		at := time.Now().Add(-d)
		if err := os.Chtimes(r.count(), at, at); err != nil {
			t.Fatal(err)
		}
	}
	quiet(18 * time.Minute)
	if fail(103) {
		t.Error("18 quiet minutes started the count again")
	}
	quiet(22 * time.Minute)
	if !fail(104) {
		t.Error("22 quiet minutes did not start the count again")
	}
	if b, _ := os.ReadFile(r.count()); len(b) != 1 {
		t.Errorf("the count is %d after the reset, want 1", len(b))
	}
}

func TestDenyAnswersWhereNobodyMayBe(t *testing.T) {
	t.Parallel()
	const want = `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"This needed the operator's approval, so it was not run. Do it another way (a removal: name the exact path). If it must be this command, ask the operator: with AskUserQuestion, or fleetctl ask if you are a fleet agent."}}}` + "\n"
	e := PermissionRequest()
	if e.Matcher != "Bash" {
		t.Errorf("matcher %q: the picker must stay", e.Matcher)
	}
	for mode, want := range map[string]string{"bypassPermissions": want, "auto": want, "": want, "plan": "", "default": "", "acceptEdits": ""} {
		in, _ := json.Marshal(map[string]any{"permission_mode": mode, "tool_name": "Bash",
			"tool_input": map[string]string{"command": `echo '"permission_mode":"default"'; rm -rf "$(echo x)"`}})
		cmd := exec.Command("sh", "-c", e.Hooks[0].Command)
		cmd.Stdin = strings.NewReader(string(in))
		out, err := cmd.Output()
		if err != nil || string(out) != want {
			t.Errorf("mode %q: %q, %v; want %q", mode, out, err, want)
		}
	}
}
