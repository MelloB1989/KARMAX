package desk

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestParseNote(t *testing.T) {
	t.Parallel()
	done := parseNote([]byte("stop 1767225600\n"), nil)
	if done == nil || done.Kind != fleetapi.NoteDone || !done.At.Equal(time.Unix(1767225600, 0)) {
		t.Fatalf("stop: %+v", done)
	}
	needs := parseNote([]byte("notification 1767225660\n"+`{"session_id":"x","message":"Claude needs your permission to use Bash","notification_type":"permission_prompt"}`), done)
	if needs == nil || needs.Kind != fleetapi.NoteNeeds || needs.Text != "needs your permission to use Bash" {
		t.Fatalf("permission: %+v", needs)
	}
	// Claude Code's reminder a minute after a turn ended is not news.
	if got := parseNote([]byte("notification 1767225700\n"+`{"message":"Claude is waiting for your input","notification_type":"idle_prompt"}`), done); got != done {
		t.Fatalf("idle reminder after a turn: %+v", got)
	}
	if got := parseNote([]byte("notification 1767225700\n"+`{"message":"Claude is waiting for your input","notification_type":"idle_prompt"}`), needs); got == needs || got.Text != "is waiting for your input" {
		t.Fatalf("idle reminder after a question: %+v", got)
	}
	for _, b := range []string{"prompt 1767225800\n", "", "nonsense", "stop notanumber\n"} {
		if got := parseNote([]byte(b), needs); got != nil {
			t.Errorf("%q: %+v, want none", b, got)
		}
	}
}

// fleetd writes Claude Code's hooks; a hook run as Claude Code runs it
// leaves the session's note, and a prompt clears it, keeping nothing of it.
func TestClaudeCodesHooksLeaveTheSessionsNote(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	state := filepath.Dir(d.State)
	d.HookScript, d.HookSettings = filepath.Join(state, "desk-hook.sh"), filepath.Join(state, "desk-hooks.json")
	s := d.create(fleetapi.DeskCreate{Dir: "~/code", Name: "api"})
	eventually(t, "claude's start", func() bool { return len(d.starts()) == 1 })
	if got := d.starts()[0]; !strings.HasSuffix(got, "--settings "+d.HookSettings) {
		t.Fatalf("claude started with %q, want its hooks", got)
	}
	if env := d.tmux("show-environment", "-t", "="+s.Name, "FLEET_DESK_SESSION"); env != "FLEET_DESK_SESSION=api" {
		t.Fatalf("the session's environment: %q", env)
	}
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct{ Type, Command string }
		}
	}
	b, _ := os.ReadFile(d.HookSettings)
	if err := json.Unmarshal(b, &settings); err != nil {
		t.Fatalf("settings %s: %v", b, err)
	}
	run := func(event, payload string) {
		t.Helper()
		var cmd string
		for name, hs := range settings.Hooks {
			if strings.EqualFold(name, map[string]string{"notification": "Notification", "stop": "Stop", "prompt": "UserPromptSubmit"}[event]) {
				cmd = hs[0].Hooks[0].Command
			}
		}
		if cmd == "" {
			t.Fatalf("no hook for %s in %s", event, b)
		}
		c := exec.Command("sh", "-c", cmd)
		c.Env = append(os.Environ(), "FLEET_DESK_SESSION=api", "FLEET_DESK_NOTES="+d.notesDir())
		c.Stdin = strings.NewReader(payload)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("%s hook: %v %s", event, err, out)
		}
	}
	note := func() *fleetapi.DeskNote {
		for _, x := range d.list(0) {
			if x.Name == "api" {
				return x.Note
			}
		}
		return nil
	}
	run("notification", `{"message":"Claude needs your permission to use Bash","notification_type":"permission_prompt"}`)
	if n := note(); n == nil || n.Kind != fleetapi.NoteNeeds || n.Text != "needs your permission to use Bash" {
		t.Fatalf("after a notification: %+v", n)
	}
	time.Sleep(1100 * time.Millisecond) // a new second: the file's time changes
	run("prompt", `{"prompt":"a secret plan"}`)
	if n := note(); n != nil {
		t.Fatalf("after a prompt: %+v", n)
	}
	if b, _ := os.ReadFile(filepath.Join(d.notesDir(), "api")); strings.Contains(string(b), "secret") {
		t.Fatalf("the prompt was kept: %q", b)
	}
	run("stop", `{"stop_hook_active":false}`)
	if n := note(); n == nil || n.Kind != fleetapi.NoteDone {
		t.Fatalf("after a turn: %+v", n)
	}
	if err := d.End(bg, "api"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.notesDir(), "api")); !os.IsNotExist(err) {
		t.Fatal("an ended session's note stays")
	}
}

// setStatus rewrites session name's Claude Code session file with status, in place or by rename.
func (d *testDesk) setStatus(t *testing.T, name, status string, rename bool) {
	t.Helper()
	d.statusFile(t, name).write(status, time.Now(), rename)
}

func (d *testDesk) writeStatus(t *testing.T, name, status string, at time.Time, rename bool) {
	t.Helper()
	d.statusFile(t, name).write(status, at, rename)
}

// sessionFile is a fake Claude Code's session file, found before any clock starts.
type sessionFile struct {
	path string
	f    map[string]any
}

func (d *testDesk) statusFile(t *testing.T, name string) sessionFile {
	t.Helper()
	var id string
	for _, s := range d.all().Sessions {
		if s.Name == name {
			id = s.Claude
		}
	}
	dir := filepath.Join(d.ClaudeDir, "sessions")
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		b, _ := os.ReadFile(p)
		var f map[string]any
		if id != "" && json.Unmarshal(b, &f) == nil && f["sessionId"] == id {
			return sessionFile{p, f}
		}
	}
	t.Fatalf("no session file for %s", name)
	return sessionFile{}
}

func (s sessionFile) write(status string, at time.Time, rename bool) {
	s.f["status"], s.f["statusUpdatedAt"] = status, at.UnixMilli()
	b, _ := json.Marshal(s.f)
	if !rename {
		os.WriteFile(s.path, b, 0o600)
		return
	}
	os.WriteFile(s.path+".tmp", b, 0o600)
	os.Rename(s.path+".tmp", s.path)
}

// A need Claude Code has moved past (it went back to work, or idle) is no longer listed; one it still waits on is.
func TestAnAnsweredNeedIsNotListed(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	state := filepath.Dir(d.State)
	d.HookScript, d.HookSettings = filepath.Join(state, "desk-hook.sh"), filepath.Join(state, "desk-hooks.json")
	d.create(fleetapi.DeskCreate{Dir: "~", Name: "a"})
	eventually(t, "claude's state", func() bool { return d.all().Sessions[0].Status == fleetapi.StatusIdle })
	asked := time.Now().Add(-time.Minute)
	d.writeStatus(t, "a", "waiting", asked.Add(-6*time.Second), false) // the dialog, before its notification
	hook(t, d, "a", "notification", `{"message":"Claude needs your permission to use Bash","notification_type":"permission_prompt"}`)
	os.Chtimes(filepath.Join(d.notesDir(), "a"), asked, asked)
	got := func() fleetapi.DeskSession { t.Helper(); return d.all().Sessions[0] }
	if s := got(); s.Status != fleetapi.StatusWaiting || s.Note == nil || s.Note.Kind != fleetapi.NoteNeeds {
		t.Fatalf("asking: %s %+v", s.Status, s.Note)
	}
	for _, c := range []struct {
		status string
		at     time.Time
		listed bool
	}{
		{"busy", asked.Add(-time.Second), true},           // busy from before it asked
		{"busy", asked.Add(500 * time.Millisecond), true}, // too close to tell
		{"waiting", asked.Add(5 * time.Second), true},     // it still waits
		{"busy", asked.Add(13 * time.Second), false},      // answered: back at work
		{"idle", asked.Add(20 * time.Second), false},      // answered: its turn ended
		{"shell", asked.Add(25 * time.Second), false},
	} {
		d.writeStatus(t, "a", c.status, c.at, false)
		if s := got(); (s.Note != nil) != c.listed || s.Status != claudeStatus(c.status) || s.Shells != (c.status == "shell") {
			t.Errorf("%s at +%s: %s, note %+v; want listed %v", c.status, c.at.Sub(asked), s.Status, s.Note, c.listed)
		}
	}
	d.writeStatus(t, "a", "busy", asked.Add(30*time.Second), false)
	hook(t, d, "a", "stop", `{}`)
	if s := got(); s.Note == nil || s.Note.Kind != fleetapi.NoteDone {
		t.Fatalf("a turn's end is listed whatever the status: %+v", s.Note)
	}
}

func TestClaudeStatus(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"busy": fleetapi.StatusWorking, "waiting": fleetapi.StatusWaiting, "idle": fleetapi.StatusIdle,
		"shell": fleetapi.StatusIdle, "": fleetapi.StatusIdle, "new-one": fleetapi.StatusIdle} {
		if got := claudeStatus(in); got != want {
			t.Errorf("claudeStatus(%q) = %q, want %q", in, got, want)
		}
	}
}

// hook runs session's hook for event as Claude Code does.
func hook(t *testing.T, d *testDesk, session, event, payload string) {
	t.Helper()
	if !d.hooks() {
		t.Fatal("no hooks")
	}
	c := exec.Command("sh", "-c", shq(d.HookScript)+" "+event)
	c.Env = append(os.Environ(), "FLEET_DESK_SESSION="+session, "FLEET_DESK_NOTES="+d.notesDir())
	c.Stdin = strings.NewReader(payload)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%s hook: %v %s", event, err, out)
	}
}

// When a lead's turns began and ended is kept, line by line; of any other session nothing is.
func TestALeadsTurnsAreKept(t *testing.T) {
	m := &Manager{Notes: t.TempDir()}
	script := filepath.Join(t.TempDir(), "note.sh")
	if err := os.WriteFile(script, []byte(hookScript), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"lead-shop", "api"} {
		for _, ev := range []string{"prompt", "tool", "stop", "tool", "notification", "stop"} {
			c := exec.Command("sh", script, ev)
			c.Env = append(os.Environ(), "FLEET_DESK_SESSION="+s, "FLEET_DESK_NOTES="+m.Notes)
			c.Stdin = strings.NewReader(`{"prompt":"a secret plan"}`)
			if out, err := c.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v %s", ev, err, out)
			}
		}
	}
	events := func(from int64) (string, int64) {
		t.Helper()
		got, next, err := m.LeadTurns("lead-shop", from)
		if err != nil {
			t.Fatal(err)
		}
		var evs []string
		for _, x := range got {
			if time.Since(x.At) > time.Minute {
				t.Errorf("at %v", x.At)
			}
			evs = append(evs, x.Event)
		}
		return strings.Join(evs, " "), next
	}
	evs, next := events(0)
	if evs != "prompt stop tool stop" {
		t.Errorf("%q", evs)
	}
	// Only what is new is read again, and the session's end ends its turn.
	c := exec.Command("sh", script, "prompt")
	c.Env = append(os.Environ(), "FLEET_DESK_SESSION=lead-shop", "FLEET_DESK_NOTES="+m.Notes)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	m.forgetNote("lead-shop")
	m.forgetNote("api")
	if evs, next = events(next); evs != "prompt stop" {
		t.Errorf("then %q", evs)
	}
	if evs, _ = events(next); evs != "" {
		t.Errorf("and again %q", evs)
	}
	if evs, _ = events(next + 1000); evs != "prompt stop tool stop prompt stop" {
		t.Errorf("of a shorter file %q", evs)
	}
	if got, _, err := m.LeadTurns("api", 0); err != nil || len(got) != 0 {
		t.Errorf("of a session that is no lead: %v %v", got, err)
	}
}
