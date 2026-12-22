package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// s starts a shell where the focused session is, at once, and types in it.
func TestSStartsAShellHereAtOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t, 120, 40)
	focused, _ := r.d.session(r.d.focused())
	r.press("s")
	if r.d.form != nil {
		t.Fatal("s opened the form")
	}
	want := `desk new name="" dir="` + focused.Cwd + `" command="shell" branch=""`
	if !slices.Contains(r.f.Calls, want) {
		t.Fatalf("calls %q, want %q", r.f.Calls, want)
	}
	s, ok := r.d.session(r.d.focused())
	if !ok || s.Command != fleetapi.RunShell || s.Name == focused.Name || r.d.mode != typeMode {
		t.Fatalf("focused %+v (mode %v), want the new shell, typing", s, r.d.mode)
	}
}

// ⌘S while typing starts the shell where the focused session is, after a step to another.
func TestSuperSWhileTypingFollowsTheFocus(t *testing.T) {
	t.Parallel()
	r := newRig(t, 120, 40)
	r.press("enter", "super+]")
	focused, _ := r.d.session(r.d.focused())
	if r.d.mode != typeMode || focused.Name == "" {
		t.Fatalf("not typing in a session: mode %v, %q", r.d.mode, focused.Name)
	}
	r.press("super+s")
	want := `desk new name="" dir="` + focused.Cwd + `" command="shell" branch=""`
	if !slices.Contains(r.f.Calls, want) {
		t.Fatalf("calls %q, want %q", r.f.Calls, want)
	}
}

// A filled-in directory is taken as is: tab, two arrows to Shell, ⏎.
func TestTheFormsShellIsTabAndTwoArrows(t *testing.T) {
	t.Parallel()
	r := newRig(t, 120, 40)
	focused, _ := r.d.session(r.d.focused())
	r.press("n")
	f := r.d.form
	if f == nil || f.dir.Value() != shortDir(focused.Cwd)+"/" {
		t.Fatalf("form %+v", f)
	}
	if len(f.sugg) == 0 {
		t.Fatal("no directories under the focused one were offered: the test proves nothing")
	}
	r.press("tab")
	if f.field != launchCmd || f.dir.Value() != shortDir(focused.Cwd)+"/" {
		t.Fatalf("tab: field %d, dir %q; want the command, the directory as it was", f.field, f.dir.Value())
	}
	r.press("right", "right")
	if f.chips[f.cmd].cmd != fleetapi.RunShell {
		t.Fatalf("two arrows chose %q", f.chips[f.cmd].label)
	}
	if v := r.view(); !strings.Contains(v, "◉ Shell") {
		t.Fatalf("Shell not lit:\n%s", v)
	}
	r.press("enter")
	want := `desk new name="" dir="` + shortDir(focused.Cwd) + `" command="shell" branch=""`
	if r.d.form != nil || !slices.Contains(r.f.Calls, want) {
		t.Fatalf("calls %q, want %q", r.f.Calls, want)
	}
}

// Tab still completes a directory once the operator types or chooses one.
func TestTabCompletesWhatIsTyped(t *testing.T) {
	t.Parallel()
	r := newRig(t, 120, 40)
	r.press("n")
	f := r.d.form
	r.press("c") // ~/code/api/c: cmd is offered
	if len(f.sugg) == 0 {
		t.Fatal("nothing offered for what was typed")
	}
	r.press("tab")
	if f.field != launchDir || !strings.HasSuffix(f.dir.Value(), "/") {
		t.Fatalf("tab after typing: field %d, dir %q; want it completed", f.field, f.dir.Value())
	}
}

// Any command is typed straight in on the chips, and offered again next time.
func TestAnyCommandIsTypedInAndOfferedAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t, 140, 40)
	r.d.state = filepath.Join(t.TempDir(), "desk-ui.json")
	r.press("n", "tab")
	r.press("h", "t", "o", "p")
	f := r.d.form
	if !f.isCustom() || f.field != launchCustom || f.custom.Value() != "htop" {
		t.Fatalf("typed on the command row: custom %v, field %d, %q", f.isCustom(), f.field, f.custom.Value())
	}
	r.press("enter")
	if r.d.form != nil || !slices.ContainsFunc(r.f.Calls, func(c string) bool { return strings.Contains(c, `command="htop"`) }) {
		t.Fatalf("calls %q", r.f.Calls)
	}
	r.press("ctrl+]", "n")
	f = r.d.form
	i := slices.IndexFunc(f.chips, func(c chip) bool { return c.cmd == "htop" })
	if i < 0 || i == len(f.chips)-1 {
		t.Fatalf("htop not offered: %+v", f.chips)
	}
	if v := r.view(); !strings.Contains(v, "htop") {
		t.Fatalf("htop not shown:\n%s", v)
	}
	b, _ := os.ReadFile(r.d.state)
	if !strings.Contains(string(b), `"cmds":["htop"]`) {
		t.Fatalf("not kept: %s", b)
	}
}

func TestChipsOfferRecentCommandsOnce(t *testing.T) {
	t.Parallel()
	cs := chipsFor([]string{"htop", "agy", "claude --model haiku", "shell", "lazygit", "k9s", "btop"})
	var cmds []string
	for _, c := range cs {
		cmds = append(cmds, c.cmd)
	}
	want := []string{"", "agy", "shell", "claude --model opus", "claude --model sonnet", "htop", "lazygit", "k9s", ""}
	if !slices.Equal(cmds, want) {
		t.Fatalf("chips %q, want %q", cmds, want)
	}
	if cs[len(cs)-1].label != "Custom…" {
		t.Fatalf("the last chip is %q", cs[len(cs)-1].label)
	}
}

// A program other than Claude Code shows as itself, not as a Claude turn.
func TestARunningProgramIsNotAClaudeTurn(t *testing.T) {
	t.Parallel()
	s := fleetapi.DeskSession{Running: true, Command: "claude", Run: "agy"}
	if g := statusGlyph(s, 0); g != "»" || runNote(s) != "agy" {
		t.Fatalf("agy: glyph %q, note %q", g, runNote(s))
	}
	s.Run = fleetapi.RunShell
	if g := statusGlyph(s, 0); g != "›" || runNote(s) != "shell" {
		t.Fatalf("shell: glyph %q, note %q", g, runNote(s))
	}
	s.Run, s.Status = "claude", fleetapi.StatusIdle
	if g := statusGlyph(s, 0); g != "○" || runNote(s) != "" {
		t.Fatalf("claude: glyph %q, note %q", g, runNote(s))
	}
	s = fleetapi.DeskSession{Running: true, Command: "claude"} // an older fleetd says no Run
	if g := statusGlyph(s, 0); g != "○" {
		t.Fatalf("an older fleetd's claude: %q", g)
	}
}
