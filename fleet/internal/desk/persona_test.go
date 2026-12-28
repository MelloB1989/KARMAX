package desk

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

func TestADeskSessionIsGivenThePersona(t *testing.T) {
	t.Parallel()
	state, home := t.TempDir(), t.TempDir()
	sudo := filepath.Join(t.TempDir(), "sudo")
	testexec.WriteScript(t, sudo, "#!/bin/sh\nshift 5\nHOME="+shq(home)+" exec \"$@\"\n")
	text, bad := "Speak as Robin.", error(nil)
	m := &Manager{Shell: "/bin/sh", Claude: "claude", Sudo: sudo, State: filepath.Join(state, "desk.json"),
		HookScript: filepath.Join(state, "desk-hook.sh"), HookSettings: filepath.Join(state, hookSettingsFile)}
	line := func(cmd, user string) string {
		if user != "" {
			m.keepHooks(user, m.userHooks(user))
		}
		argv := m.paneArgv(record{Name: "x", Dir: "/code", Command: cmd, User: user}, false)
		return argv[len(argv)-1]
	}
	const flag = "--append-system-prompt-file"
	if got := line("claude", ""); strings.Contains(got, flag) {
		t.Errorf("without a persona: %s", got)
	}
	m.Persona = func() (string, error) { return text, bad }
	own, theirs := filepath.Join(state, personaName), filepath.Join(home, ".claude", "fleet", personaName)
	for _, x := range []struct{ user, file string }{{"", own}, {"fleetlead", theirs}} {
		for _, text = range []string{"Speak as Robin.", "Speak as Wren."} { // a changed text is the next start's
			got := line("claude --model opus", x.user)
			if b, err := os.ReadFile(x.file); string(b) != text || err != nil || !strings.Contains(got, personaName) || !strings.Contains(got, "--settings") {
				t.Errorf("%q: %s; the file %q %v", x.user, got, b, err)
			}
		}
		if got := line("shell", x.user); strings.Contains(got, flag) {
			t.Errorf("a shell: %s", got)
		}
		if got := line("claude --append-system-prompt mine", x.user); strings.Contains(got, flag) {
			t.Errorf("a command with its own: %s", got)
		}
	}
	bad, text = errors.New("gone"), ""
	for _, user := range []string{"", "fleetlead"} {
		if got := line("claude", user); strings.Contains(got, flag) || !strings.Contains(got, "claude") {
			t.Errorf("%q, a persona that cannot be read: %s", user, got)
		}
	}
}

// The persona needs no memory, and how to search memory needs no persona.
func TestAPersonaAndMemoryNeedNotEachOther(t *testing.T) {
	t.Parallel()
	for _, x := range []struct {
		name                 string
		persona, memory, may bool
		want                 string
	}{
		{"neither", false, false, false, ""},
		{"a persona alone", true, false, true, "Speak as Robin."},
		{"memory alone", false, true, true, memoryRule},
		{"both", true, true, true, "Speak as Robin.\n" + memoryRule},
		{"nobody has a right to memory", true, true, false, "Speak as Robin."},
	} {
		state := t.TempDir()
		m := &Manager{State: filepath.Join(state, "desk.json"), HookSettings: filepath.Join(state, hookSettingsFile), MayRecall: func() bool { return x.may }}
		if x.persona {
			m.Persona = func() (string, error) { return "Speak as Robin.", nil }
		}
		if x.memory {
			m.MemoryURL, m.MemorySecret = "http://192.0.2.1:7878", []byte("test")
		}
		got := ""
		if file := m.ownPersona(); file != "" {
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			got = string(b)
		}
		if got != x.want {
			t.Errorf("%s: %q, want %q", x.name, got, x.want)
		}
	}
}
