package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSubjectsCommand(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KARMAX_DATA_DIR", dir)
	t.Setenv("KARMAX_DB_URL", filepath.Join(dir, "t.db"))
	oldCfg := cfgPath
	cfgPath = filepath.Join(dir, "karmax.yaml")
	t.Cleanup(func() { cfgPath = oldCfg })
	mustWriteConfig(t, cfgPath)
	run := func(args ...string) (string, error) {
		cmd := memorySubjectsCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	has := func(want string, args ...string) {
		t.Helper()
		if out, err := run(args...); err != nil || !strings.Contains(out, want) {
			t.Fatalf("%v: %v\n%s\nwant %q", args, err, out, want)
		}
	}
	lacks := func(not string, args ...string) {
		t.Helper()
		if out, err := run(args...); err != nil || strings.Contains(out, not) {
			t.Fatalf("%v: %v\n%s\nwant no %q", args, err, out, not)
		}
	}
	fails := func(want string, args ...string) {
		t.Helper()
		if out, err := run(args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%v: %v\n%s\nwant an error with %q", args, err, out, want)
		}
	}
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	for typ, name := range map[string]string{"project": "Kite", "topic": "The Kite"} {
		if err := s.CountUnresolvedSubject(typ, name, "facts/projects/kite.md", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()

	has("person:operator", "list")
	has("Kite", "unresolved")
	has("nothing was written", "add", "project", "contoso/kite")
	lacks("project:kite", "list")
	has("project:kite", "add", "project", "contoso/kite", "--apply")
	has("contoso/kite", "list", "project")
	fails("already", "add", "project", "contoso/kite", "--apply")
	has("nothing was written", "alias", "add", "project", "kite", "The Kite")
	has("The Kite", "unresolved")
	has("goes by", "alias", "add", "project", "contoso/kite", "The Kite", "--apply")
	has("The Kite", "list")
	lacks("Kite", "unresolved")
	has("nothing was written", "alias", "remove", "project", "the kite", "The Kite")
	has("The Kite", "list")
	has("no longer", "alias", "remove", "project", "the kite", "The Kite", "--apply")
	lacks("The Kite", "list")
	has("name neither", "add", "project", "northwind/kite", "--apply")
	fails("give an id", "alias", "add", "project", "KITE", "x")
	fails("karmax people", "add", "person", "Omar Haddad", "--apply")
	fails("no type", "add", "planet", "Mars")
}
