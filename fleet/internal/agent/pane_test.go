package agent

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/target"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// fakePane runs what the agent would run in its container for real, against a tmux that shows screen and keeps the keys.
type fakePane struct {
	t     *testing.T
	dir   string
	trips int
	after func(*fakePane) // what happens in the pane once a command returned
}

func newPane(t *testing.T, screen string) (*fakePane, *Agent) {
	t.Helper()
	p := &fakePane{t: t, dir: t.TempDir()}
	testexec.WriteScript(t, filepath.Join(p.dir, "tmux"), `#!/bin/sh
d='`+p.dir+`'
for last; do :; done
case "$1" in
capture-pane) cat "$d/screen" ;;
show-options) cat "$d/option" 2>/dev/null; exit 0 ;;
set-option) printf '%s\n' "$last" >"$d/option" ;;
send-keys)
	shift 5 # send-keys -c nobody -t target
	{ printf '%s\037' "$@"; printf '\036'; } >>"$d/keys"
	if [ "$1" = -l ]; then
		# what is typed lands in the input box, or on whatever is up
		awk -v text="$last" 'BEGIN { nbsp = "" } /^❯/ && !done { print $0 text; done = 1; next } { print }' "$d/screen" >"$d/new" && mv "$d/new" "$d/screen"
	fi ;;
esac
`)
	p.show(screen)
	return p, &Agent{Name: "agent-03", C: target.Container{Exec: []string{"docker"}, Name: "agent-03", Runner: p}}
}

func (p *fakePane) show(screen string) {
	p.t.Helper()
	if err := os.WriteFile(filepath.Join(p.dir, "screen"), []byte(screen), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *fakePane) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	i := slices.Index(argv, "agent-03") // docker exec agent-03 <command>
	cmd := exec.CommandContext(ctx, "env", append([]string{"PATH=" + p.dir + ":" + os.Getenv("PATH")}, argv[i+1:]...)...)
	cmd.Stdin = stdin
	out, err := cmd.Output()
	p.trips++
	if p.after != nil {
		p.after(p)
	}
	return out, err
}

// keys is each send-keys, after its target.
func (p *fakePane) keys() (out [][]string) {
	b, _ := os.ReadFile(filepath.Join(p.dir, "keys"))
	for _, k := range strings.Split(string(b), "\x1e") {
		if k != "" {
			out = append(out, strings.Split(strings.TrimSuffix(k, "\x1f"), "\x1f"))
		}
	}
	return out
}

func boxed(s string) string {
	return "● ok\n──────────\n❯ " + s + "\n──────────\n  ⏵⏵ bypass permissions on\n"
}

func quick(t *testing.T) {
	d := promptSettle
	t.Cleanup(func() { promptSettle = d })
	promptSettle = time.Millisecond
}

// The dialog comes up right after the agent's look at the screen: the look that counts is the one beside the key.
func TestNoKeyFollowsAnOlderLook(t *testing.T) {
	quick(t)
	ctx := context.Background()
	for name, press := range map[string]func(*Agent) error{
		"prompt":    func(a *Agent) error { return a.Prompt(ctx, "continue") },
		"interrupt": func(a *Agent) error { return a.Interrupt(ctx) },
		"keys":      func(a *Agent) error { return a.Keys(ctx, "1") },
	} {
		p, a := newPane(t, boxed(""))
		seen := 0
		p.after = func(p *fakePane) {
			if n := len(p.keys()); n > seen {
				seen = n
				return
			}
			p.show(shot(t, "removal_prompt"))
		}
		press(a)
		// interrupt and keys may press once, in the very command that looked; nothing may come after the dialog
		if k := p.keys(); len(k) > 0 && p.trips > 1 {
			t.Errorf("%s: pressed %q after the dialog was up", name, k)
		}
	}
}

// Only the text fleetd itself left in the box, whole, is sent without typing it again.
func TestLeftoverTextIsSentOnlyWhenItIsOurs(t *testing.T) {
	quick(t)
	ctx := context.Background()
	const text = "Your session was restarted while you worked on T1. Check where things stand."
	leave := func(t *testing.T) (*fakePane, *Agent) { // the text is typed, and a dialog keeps its Enter out
		p, a := newPane(t, boxed(""))
		p.after = func(p *fakePane) {
			if len(p.keys()) == 1 {
				p.show(shot(t, "removal_prompt"))
			}
		}
		if err := a.Prompt(ctx, text); err == nil || len(p.keys()) != 1 {
			t.Fatalf("err %v, keys %q", err, p.keys())
		}
		p.after = nil
		return p, a
	}
	for _, c := range []struct {
		name, box, send string
		typed           bool
	}{
		{"ours", text, text, false},
		{"ours, wrapped", "Your session was restarted while you worked\n  on T1. Check where things stand.", text, false},
		{"ours, as a paste", "[Pasted text #1 +11 lines]", text, false},
		{"a person changed its end", "Your session was restarted while you worked on T1. Delete everything.", text, true},
		{"another prompt with the same start", text, "Your session was restarted while you worked on T2.", true},
		{"empty", "", text, true},
	} {
		p, a := leave(t)
		p.show(boxed(c.box))
		if err := a.Prompt(ctx, c.send); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if k := p.keys()[1]; (k[0] == "-l") != c.typed {
			t.Errorf("%s: first key %q, want typed %v", c.name, k, c.typed)
		}
	}
	p, a := newPane(t, boxed(text)) // a person's own words, that happen to be the same
	if err := a.Prompt(ctx, text); err != nil || p.keys()[0][0] != "-l" {
		t.Errorf("err %v, keys %q: text we did not leave was sent as ours", err, p.keys())
	}
}
