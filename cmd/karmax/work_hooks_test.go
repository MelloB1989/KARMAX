package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// settingsFiles are settings as people and programs write them.
var settingsFiles = map[string]string{
	"empty object":   `{}`,
	"spaced":         "{ }\n",
	"other keys":     "{\n  \"model\": \"opus\",\n  \"env\": {\"A\": \"1\"}\n}\n",
	"tabs":           "{\n\t\"model\": \"opus\"\n}",
	"four spaces":    "{\n    \"permissions\": {\n        \"allow\": [\"Bash(ls:*)\"]\n    }\n}\n",
	"one line":       `{"model":"opus","hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}`,
	"windows lines":  "{\r\n  \"model\": \"opus\"\r\n}\r\n",
	"no hooks yet":   "{\n  \"hooks\": {}\n}\n",
	"an empty event": "{\n  \"hooks\": {\n    \"Stop\": [],\n    \"PreToolUse\": [ ]\n  },\n  \"z\": 1\n}\n",
	"odd but legal":  "{\"a\":1.50e+3,   \"a\\u0062\" : \"\\u003c\\/\",\n\"hooks\" :{ \"SessionStart\":[\n{\"matcher\":\"startup\",\"hooks\":[{\"type\":\"command\",\"command\":\"echo \\\"}]\\\" # {\"}]}\n ] , \"X\":null } }",
	"everything": `{
  "hooks": {
    "SessionStart": [
      {
        "matcher": "startup|resume",
        "hooks": [
          { "type": "command", "command": "~/bin/greet work hook-ish", "timeout": 10 }
        ]
      }
    ],
    "PostToolUse": [
      {"matcher": "Edit|Write", "hooks": [{"type": "command", "command": "gofmt -w ."}]},
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "log"}]}
    ]
  },
  "enabledPlugins": { "x@y": true }
}
`,
}

func hooksRun(t *testing.T, args ...string) (string, error) {
	t.Helper()
	root := newRootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs(append([]string{"work", "hooks"}, args...))
	err := root.Execute()
	return out.String(), err
}

func mustHooks(t *testing.T, args ...string) string {
	t.Helper()
	out, err := hooksRun(t, args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

func settingsOf(t *testing.T, text string) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir()) // nothing here may reach real settings
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(text), 0o640); err != nil {
		t.Fatal(err)
	}
	return path
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// inOrder reports whether every line of was is in now, in the same order.
func inOrder(was, now string) bool {
	rest := now
	for _, c := range strings.Split(was, "\n") {
		i := strings.Index(rest, strings.TrimRight(c, " \r]},"))
		if i < 0 {
			return false
		}
		rest = rest[i:]
	}
	return true
}

func TestHooksInstallAndRemove(t *testing.T) {
	for name, text := range settingsFiles {
		t.Run(name, func(t *testing.T) {
			path := settingsOf(t, text)
			if out := mustHooks(t, "show", "--settings", path); !strings.Contains(out, "+") || !strings.Contains(out, "work hook SessionStart") {
				t.Errorf("show: %s", out)
			}
			if readFile(t, path) != text {
				t.Fatal("show changed the file")
			}
			if list, _ := os.ReadDir(filepath.Dir(path)); len(list) != 1 {
				t.Fatal("show left a file")
			}

			mustHooks(t, "install", "--yes", "--settings", path)
			got := readFile(t, path)
			var was, now map[string]any
			if err := json.Unmarshal([]byte(got), &now); err != nil {
				t.Fatalf("%v\n%s", err, got)
			}
			_ = json.Unmarshal([]byte(text), &was)
			hooks := now["hooks"].(map[string]any)
			before, _ := was["hooks"].(map[string]any)
			for event, limit := range hookLimits {
				list := hooks[event].([]any)
				old, _ := before[event].([]any)
				if len(list) != len(old)+1 || len(old) > 0 && !reflect.DeepEqual(list[:len(old)], old) {
					t.Fatalf("%s: %v", event, list)
				}
				entry := list[len(old)].(map[string]any)
				h := entry["hooks"].([]any)[0].(map[string]any)
				if h["timeout"] != limit.Seconds()+1 || h["type"] != "command" || !strings.Contains(h["command"].(string), "work hook "+event) {
					t.Errorf("%s: %v", event, entry)
				}
				if m := entry["matcher"]; event == "PostToolUse" && m != "Bash" || event != "PostToolUse" && m != nil {
					t.Errorf("%s matches %v", event, m)
				}
				if len(old) == 0 {
					delete(hooks, event)
				} else {
					hooks[event] = old
				}
			}
			for event, v := range before {
				if _, ok := hooks[event]; !ok {
					hooks[event] = v
				}
			}
			if len(hooks) == 0 && before == nil {
				delete(now, "hooks")
			}
			if !reflect.DeepEqual(was, now) {
				t.Errorf("something else changed:\n%s", got)
			}
			if !inOrder(text, got) {
				t.Errorf("lines moved:\n%s", got)
			}
			if strings.Contains(text, "\n") && !strings.Contains(text, "a\\u0062") && text != "{ }\n" && strings.Count(got, "\n") < 10 {
				t.Errorf("not laid out as the rest:\n%s", got)
			}

			// Twice is once, with one backup.
			if out := mustHooks(t, "install", "--yes", "--settings", path); readFile(t, path) != got || !strings.Contains(out, "already") {
				t.Errorf("the second install changed it: %s", out)
			}
			backups, _ := filepath.Glob(path + ".karmax-*")
			if len(backups) != 1 || readFile(t, backups[0]) != text {
				t.Errorf("backups %v", backups)
			}
			if st, _ := os.Stat(path); st.Mode().Perm() != 0o640 {
				t.Errorf("mode %v", st.Mode())
			}
			if out := mustHooks(t, "show", "--settings", path); !strings.Contains(out, "already") {
				t.Errorf("show when installed: %s", out)
			}

			mustHooks(t, "remove", "--settings", path)
			if back := readFile(t, path); back != text {
				t.Errorf("remove left\n%q\nwant\n%q", back, text)
			}
			if out := mustHooks(t, "remove", "--settings", path); readFile(t, path) != text || !strings.Contains(out, "not installed") {
				t.Errorf("the second remove: %s", out)
			}
		})
	}
}

// Edited after the install: what was added stays, and only our hooks go.
func TestHooksRemoveAfterAnEdit(t *testing.T) {
	for name, text := range settingsFiles {
		if name == "spaced" || name == "an empty event" {
			continue // an empty list that held only ours is not told from ours
		}
		t.Run(name, func(t *testing.T) {
			path := settingsOf(t, text)
			mustHooks(t, "install", "--yes", "--settings", path)
			edit := func(s string) string { return strings.Replace(s, "{", `{"added":[1, 2],`, 1) }
			if err := os.WriteFile(path, []byte(edit(readFile(t, path))), 0o600); err != nil {
				t.Fatal(err)
			}
			mustHooks(t, "remove", "--settings", path)
			got := readFile(t, path)
			var a, b any
			if err := json.Unmarshal([]byte(got), &a); err != nil {
				t.Fatalf("%v\n%s", err, got)
			}
			want := text
			if name == "empty object" {
				want = `{"added":[1,2]}`
			} else {
				want = edit(want)
			}
			if name == "no hooks yet" {
				return // valid, and what is left of "hooks" is as empty as it was
			}
			if err := json.Unmarshal([]byte(want), &b); err != nil || !reflect.DeepEqual(a, b) {
				t.Errorf("left\n%s\nwant\n%s", got, want)
			}
			if name != "empty object" && got != want {
				t.Errorf("left\n%q\nwant\n%q", got, want)
			}
		})
	}
}

// Our hook inside an entry somebody made by hand: only the hook goes.
func TestHooksRemoveFromASharedEntry(t *testing.T) {
	path := settingsOf(t, `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"},{"type":"command","command":"karmax work hook Stop"}]}]}}`)
	mustHooks(t, "remove", "--settings", path)
	if got := readFile(t, path); got != `{"hooks":{"Stop":[{"hooks":[{"type":"command","command":"say done"}]}]}}` {
		t.Error(got)
	}
}

// Installed by a karmax that has since moved: the path is brought up to date,
// and remove still gives the first file.
func TestHooksInstallUpdatesTheBinary(t *testing.T) {
	text := settingsFiles["everything"]
	path := settingsOf(t, text)
	mustHooks(t, "install", "--yes", "--settings", path, "--binary", "/old/kar max's")
	if got := readFile(t, path); !strings.Contains(got, `'/old/kar max'\\''s' work hook Stop`) {
		t.Errorf("%s", got)
	}
	mustHooks(t, "install", "--yes", "--settings", path, "--binary", "/new/karmax")
	got := readFile(t, path)
	if strings.Contains(got, "/old/") || strings.Count(got, "/new/karmax") != len(hookLimits) {
		t.Errorf("%s", got)
	}
	mustHooks(t, "remove", "--settings", path)
	if back := readFile(t, path); back != text {
		t.Errorf("%s", back)
	}
}

func TestHooksWithoutAFile(t *testing.T) {
	path := settingsOf(t, "")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	mustHooks(t, "install", "--yes", "--settings", path)
	if !json.Valid([]byte(readFile(t, path))) {
		t.Error("not JSON")
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", st.Mode())
	}
	mustHooks(t, "remove", "--settings", path)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("there was no file, and now there is: %v", err)
	}
}

// A karmax that is gone, or one from before these hooks, is silent too.
func TestTheInstalledCommandNeverFails(t *testing.T) {
	old := filepath.Join(t.TempDir(), "karmax")
	if err := os.WriteFile(old, []byte("#!/bin/sh\necho unknown command >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, bin := range []string{"/nonexistent/kar'max", old} {
		out, err := exec.Command("sh", "-c", ourHook("Stop", bin).Hooks[0].Command).CombinedOutput()
		if err != nil || len(out) != 0 {
			t.Errorf("%s: %v %q", bin, err, out)
		}
	}
}

func TestHooksThroughALink(t *testing.T) {
	real := settingsOf(t, settingsFiles["other keys"])
	link := filepath.Join(t.TempDir(), "settings.json")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	mustHooks(t, "install", "--yes", "--settings", link)
	if st, err := os.Lstat(link); err != nil || st.Mode()&os.ModeSymlink == 0 {
		t.Error("the link became a file")
	}
	if !strings.Contains(readFile(t, real), "work hook Stop") {
		t.Error("the file behind the link is unchanged")
	}
	mustHooks(t, "remove", "--settings", link)
	if readFile(t, real) != settingsFiles["other keys"] {
		t.Error("not restored")
	}
}

func TestHooksRefuseWhatTheyCannotRead(t *testing.T) {
	for name, text := range map[string]string{
		"comments":     "{\n // mine\n \"a\": 1\n}",
		"cut off":      `{"hooks": {`,
		"a list":       `[]`,
		"empty":        "",
		"hooks a list": `{"hooks": []}`,
		"event text":   `{"hooks": {"Stop": "x"}}`,
	} {
		path := settingsOf(t, text)
		for _, verb := range []string{"install", "show"} {
			if out, err := hooksRun(t, verb, "--settings", path); err == nil {
				t.Errorf("%s: %s went through: %s", name, verb, out)
			}
		}
		if readFile(t, path) != text {
			t.Errorf("%s: changed", name)
		}
		if b, _ := filepath.Glob(path + ".karmax-*"); len(b) != 0 {
			t.Errorf("%s: %v", name, b)
		}
	}
	for _, verb := range []string{"install", "remove", "show"} {
		if _, err := hooksRun(t, verb); err == nil || !strings.Contains(err.Error(), "settings") {
			t.Errorf("%s without a file: %v", verb, err)
		}
	}
}

// install shows what it would change and waits for a yes.
func TestHooksInstallAsks(t *testing.T) {
	text := settingsFiles["everything"]
	for said, want := range map[string]bool{"": false, "\n": false, "no\n": false, "y\n": false, "yes\n": true, " YES": true} {
		path := settingsOf(t, text)
		root := newRootCmd()
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetIn(strings.NewReader(said))
		root.SetArgs([]string{"work", "hooks", "install", "--settings", path})
		if err := root.Execute(); err != nil {
			t.Fatal(err)
		}
		if got := readFile(t, path) != text; got != want {
			t.Errorf("%q: changed %v", said, got)
		}
		if !strings.Contains(out.String(), "+") || !strings.Contains(out.String(), "work hook SessionStart") {
			t.Errorf("%q: it does not show the change: %s", said, out.String())
		}
		if list, _ := os.ReadDir(filepath.Dir(path)); !want && len(list) != 1 {
			t.Errorf("%q: it left a file", said)
		}
	}
}
