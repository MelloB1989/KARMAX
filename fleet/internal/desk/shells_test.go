package desk

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/claudehooks"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// Claude Code takes a hook's exit 2 for "block this prompt", and that is what
// a shell ends with on a script it cannot parse.
func TestEveryHooksScriptRunsInEveryShell(t *testing.T) {
	t.Parallel()
	scripts := map[string]struct {
		text string
		args []string
	}{
		"note, prompt":       {hookScript, []string{"prompt"}},
		"note, tool":         {hookScript, []string{"tool"}},
		"note, stop":         {hookScript, []string{"stop"}},
		"note, notification": {hookScript, []string{"notification"}},
		"who":                {whoScript, nil},
		"continue":           {string(claudehooks.Continue), nil},
		"memory":             {memoryHook, nil},
		"deny":               {claudehooks.DenyCommand, nil},
	}
	testexec.Shells(t, func(t *testing.T, sh []string) {
		for name, s := range scripts {
			home := t.TempDir()
			testexec.WriteScript(t, filepath.Join(home, "bin", "tmux"), "#!/bin/sh\necho \"$(date +%s) 1\"\n")
			testexec.WriteScript(t, filepath.Join(home, "bin", "ps"), "#!/bin/sh\necho tmux attach\n")
			file := filepath.Join(home, "hook.sh")
			testexec.WriteScript(t, file, s.text)
			run := func(args ...string) (string, error) {
				c := exec.Command(sh[0], append(append([]string{}, sh[1:]...), args...)...)
				c.Env = []string{"PATH=" + filepath.Join(home, "bin") + ":" + os.Getenv("PATH"), "HOME=" + home, "TMUX=x,1,0",
					"FLEET_DESK_SESSION=app", "FLEET_DESK_NOTES=" + filepath.Join(home, "notes"), "FLEET_DESK_WHO=" + filepath.Join(home, "who")}
				c.Stdin = strings.NewReader(`{"session_id":"x","agent_id":"","prompt":"From: Ada\nhello"}`)
				b, err := c.CombinedOutput()
				return string(b), err
			}
			if out, err := run("-n", file); err != nil {
				t.Errorf("%s does not parse: %v %s", name, err, out)
			}
			if out, err := run(append([]string{file}, s.args...)...); err != nil {
				t.Errorf("%s: %v %s", name, err, out)
			}
		}
	})
}

// Whatever becomes of a script of ours, no hook of a prompt, a tool or a turn's end fails.
func TestABrokenHookBlocksNoPrompt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	broken, exits, gone := filepath.Join(dir, "it's broken"), filepath.Join(dir, "exits"), filepath.Join(dir, "gone")
	testexec.WriteScript(t, broken, "#!/bin/sh\necho x\ncase x in\n")
	testexec.WriteScript(t, exits, "#!/bin/sh\nexit 2\n")
	for _, script := range []string{broken, exits, gone} {
		for _, settings := range [][]byte{hookSettings(script, script, "", true), hookSettings("", script, script, true)} {
			var f struct {
				Hooks map[string][]claudehooks.Entry
			}
			if err := json.Unmarshal(settings, &f); err != nil {
				t.Fatal(err)
			}
			if len(f.Hooks["UserPromptSubmit"]) != 2 {
				t.Fatalf("a prompt's hooks: %+v", f.Hooks["UserPromptSubmit"])
			}
			for ev, es := range f.Hooks {
				for _, e := range es {
					for _, h := range e.Hooks {
						if h.AsyncRewake { // its exit 2 is what wakes the session, and it blocks nothing
							continue
						}
						c := exec.Command("/bin/sh", "-c", h.Command)
						c.Env, c.Stdin = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir}, strings.NewReader("{}")
						if out, err := c.CombinedOutput(); err != nil {
							t.Errorf("%s with %s: %v %s", ev, filepath.Base(script), err, out)
						}
					}
				}
			}
		}
	}
}

// Where no bash 3.2 is, this still finds what it does not parse: a pattern without its opening bracket inside $( ).
func TestNoCaseWithoutBracketsInASubstitution(t *testing.T) {
	t.Parallel()
	in := regexp.MustCompile(`(?s)\$\([^()]*\bwhile\b.*?\bdone\)`)
	bare := regexp.MustCompile(`\bcase [^\n]*? in +[^( \n]`)
	for name, s := range map[string]string{"note": hookScript, "who": whoScript} {
		found := in.FindAllString(s, -1)
		if len(found) == 0 {
			t.Errorf("%s: the loop is not found: this looks at nothing", name)
		}
		for _, x := range found {
			if m := bare.FindString(x); m != "" {
				t.Errorf("%s: bash 3.2 does not parse %q", name, m)
			}
		}
	}
}
