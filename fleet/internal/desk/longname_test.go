package desk

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// tmux itself takes the longest name whole: it is made, found, attached to and ended by exactly that name, beside
// one that differs in its last letter only.
func TestTheLongestNameInTmux(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	long := fleetapi.LeadPrefix + strings.Repeat("p", fleetapi.MaxSessionName-len(fleetapi.LeadPrefix)-1)
	a, b := long+"a", long+"b"
	for _, n := range []string{a, b} {
		if s := d.create(fleetapi.DeskCreate{Name: n, Dir: "~/code", Command: "shell"}); s.Name != n {
			t.Fatalf("made %q of %q", s.Name, n)
		}
	}
	for _, n := range []string{a, b} {
		if got := d.tmux("display-message", "-p", "-t", "="+n+":", "#{session_name}"); got != n {
			t.Errorf("tmux finds %q as %q", n, got)
		}
	}
	for _, n := range []string{a, b} { // -C: a client that needs no terminal
		c := exec.Command("tmux", "-L", d.Socket, "-C", "attach-session", "-t", "="+n)
		c.Env = append(os.Environ(), "TMUX_TMPDIR="+d.tmp)
		c.Stdin = strings.NewReader("display-message -p 'on #{client_session}'\n")
		// tmux says itself where the client went; #{client_session} may still be empty when the command is read.
		if out, err := c.CombinedOutput(); err != nil || !strings.Contains(string(out), " "+n+"\n") {
			t.Errorf("attached to %q: %v\n%s", n, err, out)
		}
	}
	d.tmux("rename-session", "-t", "="+b, long+"c")
	if got := d.tmux("list-sessions", "-F", "#{session_name}"); !strings.Contains(got, long+"c") || strings.Contains(got, b) {
		t.Errorf("after the rename: %s", got)
	}
	if err := d.End(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	if got := d.tmux("list-sessions", "-F", "#{session_name}"); strings.Contains(got, a) || !strings.Contains(got, long+"c") {
		t.Errorf("after the end of one: %s", got)
	}
}

func TestANameTooLongIsRefusedNotCut(t *testing.T) {
	t.Parallel()
	d := newTestDesk(t)
	most := strings.Repeat("a", fleetapi.MaxSessionName)
	for _, exact := range []bool{true, false} {
		_, err := d.Create(context.Background(), fleetapi.DeskCreate{Name: most + "b", Dir: "~/code", Command: "shell", Exact: exact})
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "has 65 characters: at most 64 are allowed") {
			t.Errorf("exact %v: %v", exact, err)
		}
	}
	d.create(fleetapi.DeskCreate{Name: most, Dir: "~/code", Command: "shell"})
	if s, err := d.Create(context.Background(), fleetapi.DeskCreate{Name: most, Dir: "~/code", Command: "shell"}); !errors.Is(err, ErrTaken) {
		t.Errorf("a taken one of the longest: %q %v", s.Name, err)
	}
	// Named by fleetd after its folder: shortened, and each its own.
	dir := filepath.Join(d.home, "code", strings.Repeat("f", 90))
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for range 3 {
		s := d.create(fleetapi.DeskCreate{Dir: dir, Command: "shell"})
		if len(s.Name) > fleetapi.MaxSessionName || seen[s.Name] {
			t.Errorf("made %q", s.Name)
		}
		seen[s.Name] = true
		d.tmux("has-session", "-t", "="+s.Name)
	}
}
