package desk

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func (d *testDesk) namesNow() []string {
	d.t.Helper()
	var out []string
	for _, s := range d.list(0) {
		if s.Running {
			out = append(out, s.Name)
		}
	}
	return out
}

// used gives a session's conversation a transcript, so that it can be resumed.
func (d *testDesk) used(id string) {
	d.t.Helper()
	dir := filepath.Join(d.ClaudeDir, "projects", "-code")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		d.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte("{}\n"), 0o600); err != nil {
		d.t.Fatal(err)
	}
}

// The tmux server dies while the machine runs on: its sessions come back in their conversations, as after a reboot,
// whether fleetd ran on or starts anew.
func TestADeadServersSessionsComeBackInTheSameBoot(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		d := newTestDesk(t)
		lead := d.create(fleetapi.DeskCreate{Name: "lead-shop", Dir: "~/code", Command: "claude --model opus"})
		d.create(fleetapi.DeskCreate{Name: "notes", Dir: "~", Command: "shell"})
		d.used(lead.Claude)
		d.list(0)
		d.tmux("kill-server")
		if restart {
			d.restart()
		}
		if got := d.namesNow(); !slices.Equal(got, []string{"lead-shop", "notes"}) {
			t.Fatalf("restart=%v: after the server's death %v", restart, got)
		}
		eventually(t, "the lead resumed", func() bool {
			return slices.Contains(d.starts(), "--resume "+lead.Claude+" "+Dangerous+" --model opus")
		})
		// The new server is watched like the first.
		d.tmux("kill-server")
		if got := d.namesNow(); !slices.Equal(got, []string{"lead-shop", "notes"}) {
			t.Fatalf("restart=%v: after the second death %v", restart, got)
		}
	}
}

// A session that was closed stays closed, the last one too: the server outlives it, so nothing takes it for a death.
func TestClosedSessionsStayClosedWhateverTheServerDoes(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	d.create(fleetapi.DeskCreate{Name: "a", Dir: "~", Command: "shell"})
	d.create(fleetapi.DeskCreate{Name: "b", Dir: "~", Command: "shell"})
	d.list(0)
	d.tmux("kill-session", "-t", "=a") // as an exit typed in it
	if got := d.namesNow(); !slices.Equal(got, []string{"b"}) {
		t.Fatalf("%v", got)
	}
	d.tmux("kill-session", "-t", "=b")
	if got := d.namesNow(); len(got) != 0 {
		t.Fatalf("the last session came back: %v", got)
	}
	d.restart()
	if got := d.namesNow(); len(got) != 0 {
		t.Fatalf("it came back with fleetd: %v", got)
	}
	d.create(fleetapi.DeskCreate{Name: "c", Dir: "~", Command: "shell"})
	if err := d.End(context.Background(), "c"); err != nil {
		t.Fatal(err)
	}
	d.tmux("kill-server")
	if got := d.namesNow(); len(got) != 0 {
		t.Fatalf("an ended session came back with the server: %v", got)
	}
}

// The socket's file is gone while the server lives: nothing is made again beside what runs, and nothing is forgotten.
// Once the server has its socket again, all is as before.
func TestALivingServerWithoutItsSocketIsNoRestart(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	lead := d.create(fleetapi.DeskCreate{Name: "lead-shop", Dir: "~/code", Command: "claude --model opus"})
	d.used(lead.Claude)
	d.list(0)
	eventually(t, "the lead's first start", func() bool { return len(d.starts()) > 0 }) // it writes it once it runs
	starts := len(d.starts())
	socket := strings.TrimSpace(d.tmux("display-message", "-p", "#{socket_path}"))
	pid, _, _ := strings.Cut(d.st.Server, ".")
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	defer exec.Command("kill", "-USR1", pid).Run() // the test's end finds the server by its socket
	l, err := d.List(context.Background(), 0)
	if err != nil || len(l.Sessions) != 1 || !l.Sessions[0].Unseen || !strings.Contains(l.Sessions[0].Error, "kill -USR1 "+pid) {
		t.Fatalf("%+v %v", l.Sessions, err)
	}
	if _, err := d.Create(context.Background(), fleetapi.DeskCreate{Name: "b", Dir: "~", Command: "shell"}); err == nil {
		t.Fatal("a second server was started")
	}
	if err := exec.Command("kill", "-USR1", pid).Run(); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the socket is back", func() bool { _, err := os.Stat(socket); return err == nil })
	if got := d.namesNow(); !slices.Equal(got, []string{"lead-shop"}) || len(d.starts()) != starts {
		t.Fatalf("%v, %d starts", got, len(d.starts()))
	}
}

// A transcript over what was once the limit is copied whole.
func TestABigTranscriptIsCopiedAsAStream(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	id := "0b5e7c1a-1111-4222-8333-944455556666"
	d.used(id)
	const size = 65 << 20
	if err := os.Truncate(filepath.Join(d.ClaudeDir, "projects", "-code", id+".jsonl"), size); err != nil {
		t.Fatal(err)
	}
	var n counter
	if err := d.CopyTranscript(context.Background(), "", id, &n); err != nil || n != size {
		t.Fatalf("%d bytes, %v", n, err)
	}
	var b bytes.Buffer
	if _, err := (&atMost{w: &b, left: 3}).Write([]byte("four")); err == nil || b.Len() != 0 {
		t.Fatal("no limit")
	}
}

// A lead's transcript in its own user's home is copied through sudo, the newest one of its id; one that is not there
// or that this fleetd may not read says so.
func TestATranscriptOfAnotherUserIsCopiedThroughSudo(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	home := t.TempDir()
	d.Sudo = sudoShim(t, home, t.TempDir(), filepath.Join(t.TempDir(), "sudo.log"))
	id := "0b5e7c1a-1111-4222-8333-944455556666"
	for dir, body := range map[string]string{"-old": "old", "-code": strings.Repeat("x", 3<<20)} {
		p := filepath.Join(home, ".claude", "projects", dir)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, id+".jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(home, ".claude", "projects", "-old", id+".jsonl"), old, old); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var n counter
	if err := d.CopyTranscript(ctx, leadUser, id, &n); err != nil || n != 3<<20 {
		t.Fatalf("%d bytes, %v", n, err)
	}
	if err := d.CopyTranscript(ctx, leadUser, "1c2d3e4f-0000-4000-8000-000000000000", &n); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := d.CopyTranscript(ctx, "other", id, &n); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused sudo is not a missing transcript: %v", err)
	}
}

type counter int64

func (c *counter) Write(p []byte) (int, error) { *c += counter(len(p)); return len(p), nil }

// A lead's turn that a dead server or a power cut broke off ended when the session was last seen alive, not when the
// desk made it again: the hours between are no work of the lead's.
func TestARestoredLeadsTurnEndedWhenItWasLastAlive(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		transcript, want time.Duration
		cleared          bool
	}{
		"by its transcript":                      {2 * time.Hour, 2 * time.Hour, false},
		"by the one it ran since a /clear":       {2 * time.Hour, 2 * time.Hour, true},
		"by its hook, later than its transcript": {5 * time.Hour, 3*time.Hour - time.Second, false},
	} {
		d := newTestDesk(t)
		lead := d.create(fleetapi.DeskCreate{Name: "lead-shop", Dir: "~/code", Command: "claude --model opus"})
		d.used(lead.Claude)
		d.list(0)
		now, running := time.Now(), lead.Claude
		if c.cleared {
			running = "99999999-2222-4333-8444-555555555555"
			d.used(running)
			eventually(t, "claude's session file", func() bool {
				files, _ := filepath.Glob(filepath.Join(d.ClaudeDir, "sessions", "*.json"))
				return len(files) == 1
			})
			f := d.statusFile(t, "lead-shop")
			f.f["sessionId"] = running
			f.write("busy", now, false)
			d.list(0)
		}
		f := d.turnsFile("lead-shop")
		if err := os.MkdirAll(filepath.Dir(f), 0o700); err != nil {
			t.Fatal(err)
		}
		began := now.Add(-3 * time.Hour)
		if err := os.WriteFile(f, fmt.Appendf(nil, "prompt %d\n", began.Unix()), 0o600); err != nil {
			t.Fatal(err)
		}
		last := now.Add(-c.transcript)
		if err := errors.Join(os.Chtimes(f, began, began), os.Chtimes(d.transcriptPath(running), last, last)); err != nil {
			t.Fatal(err)
		}
		d.tmux("kill-server")
		d.list(0)
		got, _, err := d.LeadTurns("lead-shop", 0)
		if err != nil || len(got) != 2 || got[1].Event != "stop" || got[1].At.Unix() != now.Add(-c.want).Unix() {
			t.Errorf("%s: %+v, %v; want a stop %s ago", name, got, err, c.want)
		}
	}
}
