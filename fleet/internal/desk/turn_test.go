package desk

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// background is fleetapi.StatusBackground, spelled out so these tests also build where it is missing.
const background = "background"

// hookedDesk is a test desk whose sessions run with hooks at the paths fleetd gives them.
func hookedDesk(t *testing.T) *testDesk {
	t.Helper()
	d := newTestDesk(t)
	state := filepath.Dir(d.State)
	d.HookScript = filepath.Join(state, "desk-hook.sh")
	d.HookSettings = filepath.Join(state, filepath.Base(New("x", state).HookSettings))
	return d
}

// noteAt sets session's note's time, as if its hook ran then.
func noteAt(t *testing.T, d *testDesk, session string, at time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(d.notesDir(), session), at, at); err != nil {
		t.Fatal(err)
	}
}

func wantStatus(t *testing.T, d *testDesk, what, status string) fleetapi.DeskSession {
	t.Helper()
	s := d.all().Sessions[0]
	if s.Status != status || s.Busy != (status == fleetapi.StatusWorking) {
		t.Fatalf("%s: status %q, busy %v; want %q", what, s.Status, s.Busy, status)
	}
	return s
}

// After a Stop, a session file still busy from before it is work the turn left running, not a turn.
func TestATurnOverWithWorkRunningOnIsBackground(t *testing.T) {
	t.Parallel()
	d := hookedDesk(t)
	d.create(fleetapi.DeskCreate{Dir: "~", Name: "a"})
	eventually(t, "claude's state", func() bool { return d.all().Sessions[0].Status == fleetapi.StatusIdle })
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	step := func(event, payload string, sec int) {
		t.Helper()
		hook(t, d, "a", event, payload)
		noteAt(t, d, "a", base.Add(time.Duration(sec)*time.Second))
	}

	d.writeStatus(t, "a", "busy", base, false)
	step("prompt", `{"prompt":"x"}`, 0)
	wantStatus(t, d, "in its turn", fleetapi.StatusWorking)
	step("stop", `{}`, 40)
	if s := wantStatus(t, d, "its turn over, its file still busy", background); s.Note == nil || s.Note.Kind != fleetapi.NoteDone {
		t.Fatalf("a turn that ended is not a need: %+v", s.Note)
	}
	d.restart()
	wantStatus(t, d, "after a restart", background)
	step("notification", `{"message":"Claude is waiting for your input","notification_type":"idle_prompt"}`, 100)
	wantStatus(t, d, "after the idle reminder", background)
	d.restart()
	wantStatus(t, d, "after the idle reminder and a restart", background)

	d.writeStatus(t, "a", "busy", base.Add(100*time.Second), false)
	wantStatus(t, d, "the file written as the reminder came", background)
	d.writeStatus(t, "a", "busy", base.Add(101*time.Second), false)
	wantStatus(t, d, "the file written after the turn's end", fleetapi.StatusWorking)
	d.restart()
	wantStatus(t, d, "that, after a restart", fleetapi.StatusWorking)

	step("stop", `{}`, 120)
	wantStatus(t, d, "a second turn over", background)
	step("tool", `{"session_id":"s1","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"ls"}}`, 130)
	wantStatus(t, d, "a tool of its own", fleetapi.StatusWorking)
	step("stop", `{}`, 140)
	wantStatus(t, d, "a third turn over", background)
	step("prompt", `{"prompt":"y"}`, 150)
	wantStatus(t, d, "a prompt", fleetapi.StatusWorking)
	step("stop", `{}`, 160)
	wantStatus(t, d, "a fourth turn over", background)
	d.writeStatus(t, "a", "idle", base.Add(170*time.Second), false)
	wantStatus(t, d, "its work done", fleetapi.StatusIdle)
	d.writeStatus(t, "a", "waiting", base.Add(180*time.Second), false)
	wantStatus(t, d, "asking", fleetapi.StatusWaiting)

	// A need while the file says busy is as before: working, the need listed.
	d.writeStatus(t, "a", "busy", base.Add(190*time.Second), false)
	step("notification", `{"message":"Claude needs your permission to use Bash","notification_type":"permission_prompt"}`, 200)
	if s := wantStatus(t, d, "a permission asked", fleetapi.StatusWorking); s.Note == nil || s.Note.Kind != fleetapi.NoteNeeds {
		t.Fatalf("the need: %+v", s.Note)
	}
}

// A busy file reads background only once the turn's end has stood a moment: the turn's own idle stamp may land just after its Stop.
func TestABusyFileReadsBackgroundOnceTheTurnsEndSettles(t *testing.T) {
	t.Parallel()
	d := hookedDesk(t)
	d.create(fleetapi.DeskCreate{Dir: "~", Name: "a"})
	eventually(t, "claude's state", func() bool { return d.all().Sessions[0].Status == fleetapi.StatusIdle })
	stop := time.Now().Add(-time.Hour).Truncate(time.Second)
	var clock atomic.Int64
	clock.Store(stop.UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()) }
	d.Now = now
	d.writeStatus(t, "a", "busy", stop.Add(-time.Minute), false)
	hook(t, d, "a", "stop", `{}`)
	noteAt(t, d, "a", stop)
	wantStatus(t, d, "at its Stop", fleetapi.StatusWorking)
	clock.Store(stop.Add(999 * time.Millisecond).UnixNano())
	wantStatus(t, d, "just after its Stop", fleetapi.StatusWorking)
	clock.Store(stop.Add(time.Second).UnixNano())
	wantStatus(t, d, "a second after its Stop", background)
	d.restart()
	d.Now = now
	wantStatus(t, d, "that, after a restart", background)
	d.writeStatus(t, "a", "idle", stop.Add(1500*time.Millisecond), false)
	wantStatus(t, d, "its work done", fleetapi.StatusIdle)
}

// settingsOf is each hook event's command in a settings file, and its matcher.
func settingsOf(t *testing.T, path string) map[string][2]string {
	t.Helper()
	var s struct {
		Hooks map[string][]struct {
			Matcher string
			Hooks   []struct{ Type, Command string }
		}
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &s) != nil {
		t.Fatalf("settings %s: %v %s", path, err, b)
	}
	out := map[string][2]string{}
	for ev, hs := range s.Hooks {
		if len(hs) == 1 && len(hs[0].Hooks) == 1 && hs[0].Hooks[0].Type == "command" {
			out[ev] = [2]string{hs[0].Hooks[0].Command, hs[0].Matcher}
		}
	}
	return out
}

// runHook runs a hook's command line as Claude Code does, for session, with payload on its stdin.
func runHook(t *testing.T, d *testDesk, cmd, session, payload string) {
	t.Helper()
	for try := 0; ; try++ {
		c := exec.Command("sh", "-c", cmd)
		c.Env = append(os.Environ(), "FLEET_DESK_SESSION="+session, "FLEET_DESK_NOTES="+d.notesDir())
		c.Stdin = strings.NewReader(payload)
		out, err := c.CombinedOutput()
		// A process another test starts at the moment the script is written holds
		// it open for writing until its own exec: not the hook's failure.
		if err != nil && strings.Contains(string(out), "Text file busy") && try < 50 {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if err != nil || len(out) > 0 {
			t.Fatalf("%s: %v %q", cmd, err, out)
		}
		return
	}
}

// A tool the session's own turn runs says a turn is on, writing its note once; a subagent's tool says nothing.
func TestTheToolHookMarksATurnOnceAndNotASubagents(t *testing.T) {
	t.Parallel()
	d := hookedDesk(t)
	if !d.hooks() {
		t.Fatal("no hooks")
	}
	hs := settingsOf(t, d.HookSettings)
	tool, ok := hs["PreToolUse"]
	if !ok || !strings.HasSuffix(tool[0], " tool"+neverFails) || tool[1] != "*" {
		t.Fatalf("PreToolUse hook %q in %v", tool, hs)
	}
	note := filepath.Join(d.notesDir(), "b")
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	read := func() (string, time.Time) {
		t.Helper()
		b, _ := os.ReadFile(note)
		fi, err := os.Stat(note)
		if err != nil {
			t.Fatal(err)
		}
		ev, _, _ := strings.Cut(string(b), " ")
		return ev, fi.ModTime()
	}
	own := `{"session_id":"s1","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"echo '{\"agent_id\":\"x\"}'"}}`
	sub := `{"session_id":"s1","agent_id":"a7f3","agent_type":"Explore","hook_event_name":"PreToolUse","tool_name":"Read","tool_input":{"file_path":"/x"}}`

	runHook(t, d, hs["Stop"][0], "b", `{}`)
	os.Chtimes(note, old, old)
	runHook(t, d, tool[0], "b", sub)
	if ev, at := read(); ev != "stop" || !at.Equal(old) {
		t.Fatalf("a subagent's tool wrote %s at %s", ev, at)
	}
	runHook(t, d, tool[0], "b", own)
	if ev, _ := read(); ev != "tool" {
		t.Fatalf("its own tool, after a stop: %s", ev)
	}
	os.Chtimes(note, old, old)
	runHook(t, d, tool[0], "b", own)
	runHook(t, d, tool[0], "b", `{"tool_input":{"content":"`+strings.Repeat("x", 4<<20)+`"}}`)
	if ev, at := read(); ev != "tool" || !at.Equal(old) {
		t.Fatalf("the next tools wrote the note again: %s at %s", ev, at)
	}
	runHook(t, d, hs["UserPromptSubmit"][0], "b", `{"prompt":"z"}`)
	os.Chtimes(note, old, old)
	runHook(t, d, tool[0], "b", own)
	if ev, at := read(); ev != "prompt" || !at.Equal(old) {
		t.Fatalf("a tool after a prompt wrote %s at %s", ev, at)
	}
	runHook(t, d, hs["Notification"][0], "b", `{"message":"Claude needs your permission to use Bash","notification_type":"permission_prompt"}`)
	runHook(t, d, tool[0], "b", own)
	if ev, _ := read(); ev != "tool" {
		t.Fatalf("a tool after a need: %s", ev)
	}
}

// A session started with the old hooks (three events, desk-hooks.json) keeps that file and runs the new script for them as before.
func TestSessionsStartedWithTheOldHooksKeepThem(t *testing.T) {
	t.Parallel()
	d := hookedDesk(t)
	state := filepath.Dir(d.State)
	oldSettings := filepath.Join(state, "desk-hooks.json")
	if d.HookSettings == oldSettings {
		t.Fatalf("new hooks are written over the file running sessions were started with: %s", d.HookSettings)
	}
	cmd := func(ev string) string { return shq(d.HookScript) + " " + ev }
	old, _ := json.MarshalIndent(map[string]any{"hooks": map[string]any{
		"Notification":     []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": cmd("notification"), "timeout": 10}}}},
		"Stop":             []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": cmd("stop"), "timeout": 10}}}},
		"UserPromptSubmit": []any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": cmd("prompt"), "timeout": 10}}}},
	}}, "", "  ")
	os.MkdirAll(state, 0o700)
	if err := os.WriteFile(oldSettings, old, 0o600); err != nil {
		t.Fatal(err)
	}
	d.create(fleetapi.DeskCreate{Dir: "~", Name: "a"})
	eventually(t, "claude's start", func() bool { return len(d.starts()) == 1 })
	if got := d.starts()[0]; !strings.HasSuffix(got, "--settings "+d.HookSettings) {
		t.Fatalf("a new session started with %q", got)
	}
	if b, _ := os.ReadFile(oldSettings); string(b) != string(old) {
		t.Fatalf("the old settings changed:\n%s", b)
	}
	eventually(t, "claude's state", func() bool { return d.all().Sessions[0].Status == fleetapi.StatusIdle })

	hs := settingsOf(t, oldSettings)
	base := time.Now().Add(-time.Hour).Truncate(time.Second)
	run := func(ev, payload string, sec int) {
		t.Helper()
		runHook(t, d, hs[ev][0], "a", payload)
		noteAt(t, d, "a", base.Add(time.Duration(sec)*time.Second))
	}
	run("Notification", `{"message":"Claude needs your permission to use Bash","notification_type":"permission_prompt"}`, 0)
	if s := d.all().Sessions[0]; s.Note == nil || s.Note.Kind != fleetapi.NoteNeeds || s.Note.Text != "needs your permission to use Bash" {
		t.Fatalf("a notification: %+v", s.Note)
	}
	d.writeStatus(t, "a", "busy", base.Add(10*time.Second), false)
	run("UserPromptSubmit", `{"prompt":"a secret plan"}`, 10)
	if s := wantStatus(t, d, "a prompt", fleetapi.StatusWorking); s.Note != nil {
		t.Fatalf("a prompt: %+v", s.Note)
	}
	if b, _ := os.ReadFile(filepath.Join(d.notesDir(), "a")); strings.Contains(string(b), "secret") {
		t.Fatalf("the prompt was kept: %q", b)
	}
	run("Stop", `{}`, 30)
	if s := wantStatus(t, d, "a turn over, its work running on", background); s.Note == nil || s.Note.Kind != fleetapi.NoteDone {
		t.Fatalf("a stop: %+v", s.Note)
	}
	d.writeStatus(t, "a", "idle", base.Add(40*time.Second), false)
	wantStatus(t, d, "its work done", fleetapi.StatusIdle)
}
