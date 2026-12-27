package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Where no file can be laid down, the whole message goes the old way; where one can, only its owner reads it.
func TestReview4WithoutAFileTheWholeMessageGoes(t *testing.T) {
	t.Parallel()
	text := "From: Ada Example <ada@example.com> (operator, app)\n" + strings.Repeat("a long line\n", 3000)
	for name, set := range map[string]func(*Agent, string){
		"no room for a file": func(a *Agent, dir string) {
			a.RelayDir = dir
			if err := os.WriteFile(filepath.Join(dir, "messages"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		"another OS user": func(a *Agent, _ string) { a.User = "bob" },
		"a file":          func(a *Agent, dir string) { a.RelayDir = dir },
	} {
		r := &fakeRunner{names: []string{"karmax"}, answer: func([]string) (string, error) { return relaySaid("karmax", "@given", true), nil }}
		a, dir := newAgent(r), t.TempDir()
		set(a, dir)
		if err := a.Relay(context.Background(), "karmax", "ada@example.com", text); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		prompt, whole := r.stdins[len(r.stdins)-1], name != "a file"
		if strings.Contains(prompt, strings.TrimSpace(text)) != whole || !strings.Contains(prompt, "From: Ada Example") {
			t.Errorf("%s: the relay was given %.300q", name, prompt)
		}
		if whole {
			continue
		}
		files, _ := filepath.Glob(filepath.Join(dir, "messages", "*"))
		if len(files) != 1 {
			t.Fatalf("files: %q", files)
		}
		for path, want := range map[string]os.FileMode{files[0]: 0o600, filepath.Dir(files[0]): 0o700} {
			if st, err := os.Stat(path); err != nil || st.Mode().Perm() != want {
				t.Errorf("%s: %v, want %o", path, st.Mode(), want)
			}
		}
	}
}
