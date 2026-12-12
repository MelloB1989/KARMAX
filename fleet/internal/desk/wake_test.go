//go:build linux

package desk

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// slowLooks makes the look every SnapEvery too slow to answer in time: only the files can.
func slowLooks(t *testing.T) {
	old, oldRe := SnapEvery, rewatchEvery
	SnapEvery, rewatchEvery = 30*time.Second, 100*time.Millisecond
	t.Cleanup(func() { SnapEvery, rewatchEvery = old, oldRe })
}

// run runs the desk as fleetd does, until the test ends.
func (d *testDesk) run(t *testing.T) {
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { d.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	probe := filepath.Join(d.ClaudeDir, "sessions", "probe.json")
	touched := func(within time.Duration, poke func()) {
		d.snap.kmu.Lock()
		d.snap.dirty = false
		d.snap.kmu.Unlock()
		for deadline := time.Now().Add(within); time.Now().Before(deadline); {
			poke()
			time.Sleep(20 * time.Millisecond)
			d.snap.kmu.Lock()
			dirty := d.snap.dirty
			d.snap.kmu.Unlock()
			if dirty {
				return
			}
		}
	}
	touched(2*time.Second, func() { os.WriteFile(probe, []byte("{}"), 0o600) }) // it watches
	touched(time.Second, func() { os.Remove(probe) })                           // and the probe is gone
	time.Sleep(2 * wakeGap)
}

// waiter is a window's long poll, from version since.
func (d *testDesk) waiter(t *testing.T, since string) <-chan fleetapi.DeskList {
	ctx, cancel := context.WithCancel(bg)
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })
	out := make(chan fleetapi.DeskList, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		l, _ := d.Changes(ctx, since, 30*time.Second)
		out <- l
	}()
	time.Sleep(100 * time.Millisecond) // it waits
	return out
}

func answered(t *testing.T, ch <-chan fleetapi.DeskList, start time.Time, within time.Duration) fleetapi.DeskList {
	t.Helper()
	select {
	case l := <-ch:
		if el := time.Since(start); el > within {
			t.Fatalf("answered after %s, want within %s", el, within)
		}
		return l
	case <-time.After(3 * time.Second):
		t.Fatalf("not answered in 3s, want within %s", within)
	}
	return fleetapi.DeskList{}
}

// setStatus rewrites session name's Claude Code session file with status, in place or by rename.
func (d *testDesk) setStatus(t *testing.T, name, status string, rename bool) {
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
		if id == "" || json.Unmarshal(b, &f) != nil || f["sessionId"] != id {
			continue
		}
		f["status"], f["statusUpdatedAt"] = status, time.Now().UnixMilli()
		b, _ = json.Marshal(f)
		if !rename {
			os.WriteFile(p, b, 0o600)
			return
		}
		os.WriteFile(p+".tmp", b, 0o600)
		os.Rename(p+".tmp", p)
		return
	}
	t.Fatalf("no session file for %s", name)
}

// A status Claude Code writes answers a waiting window at once, not at its next look.
func TestAStatusChangeAnswersALongPollAtOnce(t *testing.T) {
	slowLooks(t)
	d := newTestDesk(t)
	d.create(fleetapi.DeskCreate{Dir: "~", Name: "a"})
	eventually(t, "claude's state", func() bool { return d.all().Sessions[0].Status == fleetapi.StatusIdle })
	d.run(t)
	for i, st := range []string{"busy", "waiting", "idle"} {
		v, _ := d.Changes(bg, "", 0)
		got := d.waiter(t, v.Version)
		start := time.Now()
		d.setStatus(t, "a", st, i%2 == 1)
		if l := answered(t, got, start, 500*time.Millisecond); l.Sessions[0].Status != claudeStatus(st) {
			t.Fatalf("%s: listed %q", st, l.Sessions[0].Status)
		}
	}
}

// A hook's note answers a waiting window at once, though its directory was made after fleetd started.
func TestAHookNoteAnswersALongPollAtOnce(t *testing.T) {
	slowLooks(t)
	d := newTestDesk(t)
	state := filepath.Dir(d.State)
	d.HookScript, d.HookSettings = filepath.Join(state, "desk-hook.sh"), filepath.Join(state, "desk-hooks.json")
	d.create(fleetapi.DeskCreate{Dir: "~", Name: "a"})
	eventually(t, "claude's state", func() bool { return d.all().Sessions[0].Status == fleetapi.StatusIdle })
	if _, err := os.Stat(d.notesDir()); !os.IsNotExist(err) {
		t.Fatalf("the notes directory is there already: %v", err)
	}
	d.run(t)
	for _, c := range []struct{ event, payload, want string }{
		{"notification", `{"message":"Claude needs your permission to use Bash","notification_type":"permission_prompt"}`, fleetapi.NoteNeeds},
		{"stop", `{}`, fleetapi.NoteDone},
	} {
		v, _ := d.Changes(bg, "", 0)
		got := d.waiter(t, v.Version)
		start := time.Now()
		hook(t, d, "a", c.event, c.payload)
		l := answered(t, got, start, 500*time.Millisecond)
		if n := l.Sessions[0].Note; n == nil || n.Kind != c.want {
			t.Fatalf("after %s: note %+v", c.event, n)
		}
	}
}

// Claude Code's .key files and dot-named temporary files are not a change.
func TestOtherFilesDoNotAnswerALongPoll(t *testing.T) {
	slowLooks(t)
	d := newTestDesk(t)
	d.create(fleetapi.DeskCreate{Dir: "~", Name: "a"})
	eventually(t, "claude's state", func() bool { return d.all().Sessions[0].Status == fleetapi.StatusIdle })
	os.MkdirAll(d.notesDir(), 0o700)
	calls := filepath.Join(t.TempDir(), "calls")
	real, _ := exec.LookPath("tmux")
	wrap := filepath.Join(t.TempDir(), "tmux")
	os.WriteFile(wrap, []byte("#!/bin/sh\necho \"$*\" >> '"+calls+"'\nexec '"+real+"' \"$@\"\n"), 0o755)
	d.Tmux = wrap
	d.run(t)
	v, _ := d.Changes(bg, "", 0)
	got := d.waiter(t, v.Version)
	os.Remove(calls)
	os.WriteFile(filepath.Join(d.ClaudeDir, "sessions", "123.abc.key"), []byte("k"), 0o600)
	os.WriteFile(filepath.Join(d.ClaudeDir, "sessions", ".123.json.tmp"), []byte("{}"), 0o600)
	os.WriteFile(filepath.Join(d.notesDir(), ".a.123"), []byte("stop 1\n"), 0o600)
	select {
	case l := <-got:
		t.Fatalf("answered %+v", l)
	case <-time.After(600 * time.Millisecond):
	}
	if b, _ := os.ReadFile(calls); strings.Contains(string(b), "list-sessions") {
		t.Fatalf("the list was made again:\n%s", b)
	}
}

// Without the files, a window that took a fresh list still looks when the list is due, not a SnapEvery later.
func TestALateWindowLooksWhenTheListIsDue(t *testing.T) {
	d := newTestDesk(t)
	d.create(fleetapi.DeskCreate{Dir: "~", Name: "a"})
	eventually(t, "claude's state", func() bool { return d.all().Sessions[0].Status == fleetapi.StatusIdle })
	first, _ := d.Changes(bg, "", 0)
	early := d.waiter(t, first.Version)
	time.Sleep(SnapEvery - 200*time.Millisecond)
	late := d.waiter(t, first.Version)
	time.Sleep(250 * time.Millisecond) // past the early one's look
	start := time.Now()
	d.setStatus(t, "a", "busy", false)
	answered(t, early, start, SnapEvery+400*time.Millisecond)
	if l := answered(t, late, start, SnapEvery+400*time.Millisecond); l.Sessions[0].Status != fleetapi.StatusWorking {
		t.Fatalf("listed %q", l.Sessions[0].Status)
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
