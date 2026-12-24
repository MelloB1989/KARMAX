package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
)

func TestPeopleCommands(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KARMAX_DATA_DIR", dir)
	t.Setenv("KARMAX_DB_URL", filepath.Join(dir, "t.db"))
	oldCfg := cfgPath
	cfgPath = filepath.Join(dir, "karmax.yaml")
	t.Cleanup(func() { cfgPath = oldCfg })
	mustWriteConfig(t, cfgPath)

	run := func(args ...string) (string, error) {
		cmd := peopleCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	ok := func(want string, args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil || !strings.Contains(out, want) {
			t.Fatalf("%v: %v\n%s\nwant %q", args, err, out, want)
		}
		return out
	}
	fails := func(want string, args ...string) {
		t.Helper()
		if out, err := run(args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%v: %v\n%s\nwant an error with %q", args, err, out, want)
		}
	}
	id := regexp.MustCompile(`p-[0-9a-f]{12}`)

	ok("set-operator", "list")
	op := id.FindString(ok("operator", "set-operator", "slack", "U0RAM", "--name", "Ram"))
	if got := id.FindString(ok("operator", "set-operator", "whatsapp", "+15550001111")); got != op {
		t.Errorf("a second handle made a second operator: %s and %s", op, got)
	}
	ok("proves nothing", "set-operator", "email", "ram@example.com")
	fails("conversation", "set-operator", "whatsapp", "120363000000000001@g.us")

	asha := id.FindString(ok("Asha", "link", "slack", "U0ASHA", "--name", "Asha", "--role", "colleague", "--company", "acme"))
	fails("somebody else", "set-operator", "slack", "U0ASHA")
	fails("somebody else", "link", "slack", "U0RAM", "--person", asha)
	fails("--person", "link", "slack", "U0NEW")
	fails("role", "link", "slack", "U0NEW", "--name", "X", "--role", "boss")
	ok("acme", "show", asha)
	fails("no such person", "show", "p-000000000000")
	if out := ok("Asha", "list"); !strings.Contains(out, "Ram") {
		t.Errorf("list: %s", out)
	}

	ok("no longer", "unlink", "slack", "U0ASHA")
	fails("nobody", "unlink", "slack", "U0ASHA")
	ok("until", "show", asha)

	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"15550002222", "15550003333"} {
		if err := s.ProposeHandle(store.PersonProposal{Channel: "whatsapp", ID: h, PersonID: asha, Name: "Asha", Reason: "the same name"}); err != nil {
			t.Fatal(err)
		}
	}
	open, err := s.ListPeopleProposals()
	s.Close()
	if err != nil || len(open) != 2 {
		t.Fatalf("%+v %v", open, err)
	}
	ok("the same name", "proposals")
	fails("only by you", "confirm", open[0].Key)
	if out := ok("Asha", "show", asha); strings.Contains(out, "15550002222") {
		t.Errorf("the command line confirmed a handle: %s", out)
	}
	ok("left on 2026-12-01", "left", asha, "--on", "2026-12-01")
	ok("left: 2026-12-01", "show", asha)
	ok("is here", "left", asha, "--back")
	fails("such as", "left", asha, "--on", "soon")
	ok("not", "confirm", open[0].Key, "--reject")
	ok("not", "confirm", open[1].Key, "--reject")
	fails("no such open proposal", "confirm", open[0].Key, "--reject")
	if out := ok("Asha", "show", asha); strings.Contains(out, "15550002222") || strings.Contains(out, "15550003333") {
		t.Errorf("a refused handle was linked: %s", out)
	}
}

func mustWriteConfig(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("karmax:\n  data_dir: "+filepath.Dir(path)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestALearnedAliasIsListedAndForgotten(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KARMAX_DATA_DIR", dir)
	t.Setenv("KARMAX_DB_URL", filepath.Join(dir, "t.db"))
	oldCfg := cfgPath
	cfgPath = filepath.Join(dir, "karmax.yaml")
	t.Cleanup(func() { cfgPath = oldCfg })
	mustWriteConfig(t, cfgPath)

	run := func(args ...string) (string, error) {
		var out strings.Builder
		cmd := peopleCmd()
		cmd.SetArgs(args)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		err := cmd.Execute()
		return out.String(), err
	}
	if out, err := run("aliases"); err != nil || !strings.Contains(out, "None learned") {
		t.Fatalf("aliases: %q %v", out, err)
	}
	if _, err := run("forget-alias", "1000@lid"); err == nil {
		t.Error("an id never learned was forgotten")
	}
}

// Any shell on the account can run these, so each change is told in the app.
func TestEveryChangeOfWhoTheOperatorIsIsReported(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KARMAX_DATA_DIR", dir)
	t.Setenv("KARMAX_DB_URL", filepath.Join(dir, "t.db"))
	oldCfg := cfgPath
	cfgPath = filepath.Join(dir, "karmax.yaml")
	t.Cleanup(func() { cfgPath = oldCfg })
	mustWriteConfig(t, cfgPath)

	run := func(args ...string) (string, error) {
		var out strings.Builder
		cmd := peopleCmd()
		cmd.SetArgs(args)
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		err := cmd.Execute()
		return out.String(), err
	}
	told := func() []store.StoredNotification {
		s, err := openStore()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		n, err := s.ListNotifications(20)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i, c := range []struct {
		args []string
		want int
	}{
		{[]string{"set-operator", "slack", "U0123456789", "--name", "Ram"}, 1},
		{[]string{"list"}, 1},
		{[]string{"link", "slack", "U0ASHA0001", "--name", "Asha", "--role", "colleague"}, 1},
		{[]string{"set-operator", "whatsapp", "15550001111"}, 2},
		{[]string{"link", "github", "mallory", "--name", "M", "--role", "operator"}, 3},
		{[]string{"unlink", "github", "mallory"}, 4},
	} {
		if out, err := run(c.args...); err != nil {
			t.Fatalf("%v: %s %v", c.args, out, err)
		}
		if got := told(); len(got) != c.want {
			t.Fatalf("step %d %v: told %d, want %d", i, c.args, len(got), c.want)
		}
	}
	all := ""
	for _, n := range told() {
		all += n.Body + "\n"
	}
	for _, want := range []string{"now taken as you: slack U0123456789", "no longer taken as you: github mallory"} {
		if !strings.Contains(all, want) {
			t.Errorf("not said: %q in\n%s", want, all)
		}
	}
}
