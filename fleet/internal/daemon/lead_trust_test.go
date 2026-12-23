package daemon

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// leads.env comes after all fleetd sets, and whatever fleetd sets is refused there.
func TestLeadsEnvFollowsFleetdsOwn(t *testing.T) {
	for _, c := range []struct {
		name string
		env  []string
	}{
		{"none", nil},
		{"models and a path", []string{"ANTHROPIC_DEFAULT_OPUS_MODEL=claude-opus-5-6", "PATH=/opt/node/bin:/usr/bin"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, _, d, _ := projectFleet(t, shopPlan)
			f.cfg.Leads.Env = c.env
			if _, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
				t.Fatal(err)
			}
			got := d.created[0].Env
			n := len(got) - len(c.env)
			if n <= 0 || !slices.Equal(got[n:], c.env) {
				t.Fatalf("lead env %q does not end with %q", got, c.env)
			}
			for _, kv := range got[:n] {
				k, _, _ := strings.Cut(kv, "=")
				if config.CheckLeadEnv(k+"=x") == nil {
					t.Errorf("leads.env may override fleetd's own %s", k)
				}
			}
		})
	}
}

func readJSON(t *testing.T, file string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var v map[string]any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%v in %s", err, b)
	}
	return v
}

// Starting a lead trusts exactly its own dir, by its real path, in the .claude.json of the user it runs as, before
// the session is made.
func TestStartLeadTrustsOnlyItsDir(t *testing.T) {
	for _, user := range []string{"", "fleetlead"} {
		t.Run("leads.user="+user, func(t *testing.T) {
			home, code := t.TempDir(), t.TempDir()
			code, err := filepath.EvalSymlinks(code)
			if err != nil {
				t.Fatal(err)
			}
			repo := filepath.Join(code, "real", "shop")
			if err := os.MkdirAll(repo, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(code, "real"), filepath.Join(code, "link")); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(home, ".claude.json")
			const before = `{"numStartups": 12345678901234567890, "tip": "<a> & b", "projects": {
				"/home/op/other": {"hasTrustDialogAccepted": false, "allowedTools": ["Bash"]},
				"REPO": {"allowedTools": ["Read"], "hasTrustDialogAccepted": false}}}`
			if err := os.WriteFile(file, []byte(strings.Replace(before, "REPO", repo, 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(file, 0o640); err != nil {
				t.Fatal(err)
			}
			want := readJSON(t, file)
			want["projects"].(map[string]any)[repo].(map[string]any)["hasTrustDialogAccepted"] = true

			f, _, _, _ := projectFleet(t, "")
			f.cfg.Code = filepath.Join(code, "link")
			f.cfg.Leads.User, f.cfg.Leads.TokenDir = user, t.TempDir()
			// A desk with no tmux: Create fails, so what is written was written before it.
			m := desk.New("fleet-test-none", t.TempDir())
			m.Tmux, m.ClaudeDir = "/nonexistent/tmux", filepath.Join(home, ".claude")
			if user != "" {
				m.ClaudeDir = filepath.Join(t.TempDir(), ".claude")
				m.Sudo = filepath.Join(t.TempDir(), "sudo")
				sh := "#!/bin/sh\n[ \"$1 $2 $3 $4 $5\" = \"-n -u fleetlead -H --\" ] || exit 9\nshift 5\nHOME='" + home + "' exec \"$@\"\n"
				testexec.WriteScript(t, m.Sudo, sh)
			}
			f.SetLeadDesk(m)
			if _, err := f.startLead(context.Background(), ledger.Project{ID: "shop", Repo: "shop"}); err == nil {
				t.Fatal("a desk without tmux started a lead")
			}
			if got := readJSON(t, file); !reflect.DeepEqual(got, want) {
				t.Errorf("got  %v\nwant %v", got, want)
			}
			if b, _ := os.ReadFile(file); !strings.Contains(string(b), "12345678901234567890") || !strings.Contains(string(b), "<a> & b") {
				t.Errorf("other values were rewritten: %s", b)
			}
			fi, err := os.Stat(file)
			if err != nil || fi.Mode().Perm() != 0o640 {
				t.Errorf("mode %v, %v; want 0640", fi.Mode(), err)
			}
			if user != "" {
				if _, err := os.Stat(m.ClaudeDir + ".json"); !os.IsNotExist(err) {
					t.Errorf("fleetd's own .claude.json was touched: %v", err)
				}
			}
			left, _ := filepath.Glob(filepath.Join(home, ".claude.json.*"))
			if len(left) != 0 {
				t.Errorf("left behind: %q", left)
			}
		})
	}
}

func TestTrustDirWritesOnlyWhenItMust(t *testing.T) {
	sh := []string{"/bin/sh", "-c"}
	for _, c := range []struct{ name, before, after, err string }{
		{"no file", "", `{"projects":{"/r":{"hasTrustDialogAccepted":true}}}`, ""},
		{"no projects", `{"a":1}`, `{"a":1,"projects":{"/r":{"hasTrustDialogAccepted":true}}}`, ""},
		{"null projects", `{"projects":null}`, `{"projects":{"/r":{"hasTrustDialogAccepted":true}}}`, ""},
		{"already trusted", `{"projects":{"/r":{"hasTrustDialogAccepted":true}}}`, "same", ""},
		{"not JSON", `{"a":`, "same", "not a JSON object"},
		{"odd projects", `{"projects":[]}`, "same", "projects is not an object"},
	} {
		t.Run(c.name, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), ".claude.json")
			if c.before != "" {
				if err := os.WriteFile(file, []byte(c.before), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := trustDir(context.Background(), sh, file, "/r")
			if (c.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.err)) {
				t.Fatalf("trustDir = %v, want %q", err, c.err)
			}
			b, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			if c.after == "same" {
				if string(b) != c.before {
					t.Fatalf("rewritten: %s", b)
				}
				return
			}
			var got, want any
			if json.Unmarshal(b, &got) != nil || json.Unmarshal([]byte(c.after), &want) != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("got %s, want %s", b, c.after)
			}
			if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
				t.Errorf("mode %v, want 0600", fi.Mode())
			}
		})
	}
}

// A file Claude Code changed after fleetd read it is not overwritten.
func TestTrustWriteRefusesAChangedFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.WriteFile(file, []byte(`{"new":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := trustRun(context.Background(), []string{"/bin/sh", "-c"}, strings.NewReader("{}"), trustWriteScript, file, "1 2")
	if err == nil || !strings.Contains(err.Error(), "exit status 75") {
		t.Fatalf("write over a changed file: %v", err)
	}
	if b, _ := os.ReadFile(file); string(b) != `{"new":1}` {
		t.Fatalf("overwritten: %s", b)
	}
}
