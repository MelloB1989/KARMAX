package desk

import (
	"bytes"
	"context"
	"errors"
	"os"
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

// An end through the desk is on record until a session by the name is made again; a session lost is not.
func TestTheDeskKnowsWhatWasEndedByHand(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	ctx := context.Background()
	for _, n := range []string{"lead-a", "lead-b", "lead-c"} {
		d.create(fleetapi.DeskCreate{Name: n, Dir: "~", Command: "shell"})
	}
	ws, err := d.CreateWorkspace(ctx, fleetapi.DeskWorkspaceCreate{Name: "w"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Update(ctx, "lead-b", fleetapi.DeskUpdate{Workspace: &ws.ID}); err != nil {
		t.Fatal(err)
	}
	if err := d.End(ctx, "lead-a"); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteWorkspace(ctx, ws.ID, true); err != nil {
		t.Fatal(err)
	}
	d.tmux("kill-session", "-t", "=lead-c")
	d.list(0)
	d.restart()
	if !d.EndedByHand("lead-a") || !d.EndedByHand("lead-b") || d.EndedByHand("lead-c") {
		t.Fatalf("ended by hand: %v", d.st.Ended)
	}
	d.create(fleetapi.DeskCreate{Name: "lead-a", Dir: "~", Command: "shell"})
	if d.EndedByHand("lead-a") {
		t.Fatal("still on record after it was made again")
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
