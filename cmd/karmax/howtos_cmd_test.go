package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// The dry run looks at a live database: a newer binary must not change it.
func TestTheHowtosDryRunLeavesTheDatabaseAsItIs(t *testing.T) {
	for name, old := range map[string]bool{"today's": false, "an older one": true} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			for _, k := range []string{"GITLOOM_API_KEY", "KARMAX_DATA_DIR", "KARMAX_DATABASE_URL", "DATABASE_URL"} {
				t.Setenv(k, "")
			}
			path := filepath.Join(home, "db", "karmax.db")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			db, err := store.New(path, zap.NewNop())
			if err != nil {
				t.Fatal(err)
			}
			if old {
				if _, err := db.DB().Exec(`DROP TABLE memory_history`); err != nil {
					t.Fatal(err)
				}
			}
			db.Close()
			_ = os.Chmod(path, 0o400)
			sum := func() string { b, _ := os.ReadFile(path); return fmt.Sprintf("%d %x", len(b), sha256.Sum256(b)) }
			was := sum()
			write := func(name, text string) string {
				p := filepath.Join(home, name)
				if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
				return p
			}
			before := cfgPath
			t.Cleanup(func() { cfgPath = before })
			cfgPath = write("karmax.yaml", "karmax:\n  data_dir: "+home+"\nagents:\n  - id: nexus\n    name: Test\n")
			cmd, out := memoryHowtosCmd(), &bytes.Buffer{}
			cmd.SetOut(out)
			cmd.SetErr(out)
			cmd.SetArgs([]string{"--dry-run", "--recorded", write("rec.json", "{}")})
			err = cmd.Execute()
			if old && (err == nil || !strings.Contains(err.Error(), "from an older KARMAX")) {
				t.Errorf("said %v", err)
			}
			if !old && (err != nil || !strings.Contains(out.String(), "nothing was written")) {
				t.Errorf("%v: %s", err, out)
			}
			if sum() != was {
				t.Error("the database changed")
			}
		})
	}
}

func TestTheOperatorAnswersForHowtosFromTheCommandLine(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, k := range []string{"GITLOOM_API_KEY", "KARMAX_DATA_DIR", "KARMAX_DATABASE_URL", "DATABASE_URL"} {
		t.Setenv(k, "")
	}
	before := cfgPath
	t.Cleanup(func() { cfgPath = before })
	cfgPath = filepath.Join(home, "karmax.yaml")
	if err := os.WriteFile(cfgPath, []byte("karmax:\n  data_dir: "+home+"\nagents:\n  - id: nexus\n    name: Test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "db"), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.New(filepath.Join(home, "db", "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if err := db.KVSet("howtos-held:nexus", "abc12345", `{"id":"abc12345","why":"it would leave out: \"Ask\"","howto":{"name":"Deploy Kestrel","when":"always","steps":["Run make"],"examples":["a b"]}}`, 0); err != nil {
		t.Fatal(err)
	}
	db.Close()
	run := func(args ...string) (string, error) {
		cmd, out := memoryHowtosCmd(), &bytes.Buffer{}
		cmd.SetOut(out)
		cmd.SetErr(out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	for _, step := range []struct {
		args []string
		want string
	}{
		{[]string{"waiting"}, "abc12345"}, {[]string{"waiting"}, "somebody else"}, {[]string{"waiting"}, "a b"},
		{[]string{"no", "abc12345"}, ""}, {[]string{"waiting"}, "0 waiting"},
		{[]string{"versions", "skills/howto/x.md"}, "0 earlier versions"}, {[]string{"--help"}, "While that is off nothing is"},
	} {
		if out, err := run(step.args...); err != nil || !strings.Contains(out, step.want) {
			t.Errorf("%v: %v, no %q in:\n%s", step.args, err, step.want, out)
		}
	}
	if out, _ := run("--help"); strings.Contains(out, "\n  yes") {
		t.Error("a command says yes")
	}
	if out, _ := run("yes", "abc12345"); strings.Contains(out, "within a minute") {
		t.Error("yes was taken")
	}
	if _, err := run("restore", "skills/howto/x.md", "v1"); err == nil {
		t.Error("a version that is not there was promised")
	}
}
