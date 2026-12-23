package worktest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tree writes files into a new folder and returns it.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	writeTree(t, dir, files)
	return dir
}

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func scanKeys(t *testing.T, files map[string]string) string {
	t.Helper()
	found, err := Scan(tree(t, files))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range found {
		out = append(out, d.Kind+" "+d.Key)
	}
	return strings.Join(out, "\n")
}

func TestScan(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"recipe", map[string]string{
			"recipes/builtin/digest.yaml":       "name: digest\n",
			"recipes/testdata/sample.yaml":      "name: sample\n",
			"config/other.yaml":                 "name: other\n",
			"node_modules/recipes/ignored.yaml": "name: x\n",
		}, "recipe recipes/builtin/digest.yaml"},
		{"loop", map[string]string{
			"a/a.go": `package a
import "example.com/x/loopkit"
var _ = []loopkit.Loop{{Name: "in-a-list"}}
func f(n string) {
	loopkit.Register(loopkit.Loop{Name: "tick"})
	loopkit.Register(loopkit.Loop{Name: "to:" + n})
	_ = loopkit.Loop{}
}`,
			"a/a_test.go": `package a
var _ = loopkit.Loop{Name: "only-in-a-test"}`,
		}, "loop a: \"in-a-list\"\nloop a: \"tick\"\nloop a: \"to:\" + n"},
		{"nil means on", map[string]string{"c/c.go": `package c
type C struct {
	Read    *bool
	Negated *bool
	Early   *bool
	Doc     *bool // defaults to true
	Off     *bool
	Unused  *bool
	Plain   bool
}
func read(c C) bool    { return c.Read == nil || *c.Read }
func negated(c C) bool { if c.Negated != nil && !*c.Negated { return false }; return true }
func early(c C) bool   { if c.Early == nil { return true }; return *c.Early }
func off(c C) bool     { return c.Off != nil && *c.Off }
`}, "nil-on c.C.Doc\nnil-on c.C.Early\nnil-on c.C.Negated\nnil-on c.C.Read"},
		{"env switches", map[string]string{"e/e.go": `package e
import ("os"; "strings")
const name = "APP_CONST"
func a() bool { return os.Getenv("APP_NOT_ZERO") != "0" }
func b() bool { v := strings.ToLower(os.Getenv("APP_VAR")); return !(v == "off" || v == "false") }
func c() bool { return !strings.EqualFold(os.Getenv("APP_FOLD"), "off") }
func d() bool { return os.Getenv(name) != "off" }
func e() bool { return envBool("APP_TRUE", true) }
func f(n string) bool { return os.Getenv("APP_ANY_"+n) != "off" }
func g() bool { return os.Getenv("APP_ONE") == "1" }
func h() bool { switch os.Getenv("APP_BOTH") { case "on": return true; case "off": return false }; return x() }
func i() string { return os.Getenv("APP_PATH") }
func j() bool { return envBool("APP_FALSE", false) }
func k() bool { v := os.Getenv("APP_ONE_VAR"); return v == "1" }
`}, strings.Join([]string{
			"env APP_FALSE", "env APP_ONE", "env APP_ONE_VAR", "env APP_PATH",
			"env-check APP_BOTH",
			"env-on APP_ANY_*", "env-on APP_CONST", "env-on APP_FOLD", "env-on APP_NOT_ZERO", "env-on APP_TRUE", "env-on APP_VAR",
		}, "\n")},
		{"unparsed", map[string]string{"b/b.go": "package b\n<<<<<<< ours\n"}, "unread b/b.go"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := scanKeys(t, c.files); got != c.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, c.want)
			}
		})
	}
}

func TestScanMigrations(t *testing.T) {
	base := map[string]string{"s/m.go": "package s\nvar m = []string{`CREATE TABLE a (\n\tid TEXT\n)`, \"create it by hand\"}\n"}
	before, err := Scan(tree(t, base))
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 1 || !strings.HasPrefix(before[0].Key, "CREATE TABLE a (") {
		t.Fatalf("got %v", before)
	}
	// Moving or reindenting a statement is not new. A changed column is.
	after, err := Scan(tree(t, map[string]string{
		"s/moved.go": "package s\nvar m = []string{`CREATE TABLE a (\n\t\t\tid TEXT\n\t\t)`}\n",
		"s/new.go":   "package s\nvar n = []string{`CREATE TABLE a (\n\tid INTEGER\n)`}\n",
		"s/b.sql":    "ALTER TABLE a ADD COLUMN b TEXT;\n",
	}))
	if err != nil {
		t.Fatal(err)
	}
	added := Added(before, after)
	if len(added) != 2 {
		t.Fatalf("want the changed table and the .sql file, got %v", added)
	}
}
