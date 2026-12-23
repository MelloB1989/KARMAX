package worktest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const recordedList = "testdata/defaults.txt"

// forkMarker is a file only a fork has: the upstream paths it leaves out.
const forkMarker = "tools/upstream/dropped-paths"

// guarded are the kinds that change what an install does without being asked.
var guarded = map[string]bool{"recipe": true, "loop": true, "nil-on": true, "env-on": true, "env-check": true}

func parseRecorded(text string) []Default {
	var out []Default
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		kind, key, _ := strings.Cut(line, " ")
		out = append(out, Default{Kind: kind, Key: key})
	}
	return out
}

// unrecorded is what the tree at root turns on that the list does not name.
func unrecorded(root, list string) ([]Default, error) {
	found, err := Scan(root)
	if err != nil {
		return nil, err
	}
	var on []Default
	for _, d := range found {
		if guarded[d.Kind] {
			on = append(on, d)
		}
	}
	return Added(parseRecorded(list), on), nil
}

// TestNothingNewIsOnByDefault fails when a recipe, a loop, or a setting that is
// on when left unset appears and is not in the recorded list. A fork merges and
// deploys by itself, so each of these would start running there unasked.
func TestNothingNewIsOnByDefault(t *testing.T) {
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, forkMarker)); err == nil {
		t.Skip("this is a fork: it has defaults of its own, and forktrial.sh lists what a merge adds")
	}
	list, err := os.ReadFile(recordedList)
	if err != nil {
		t.Fatal(err)
	}
	added, err := unrecorded(root, string(list))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range added {
		t.Errorf("%s: new, and on by default or possibly so. Make it off when unset; if it is, or must be on, add this line to internal/worktest/%s:\n%s %s",
			d.Where, recordedList, d.Kind, d.Key)
	}
}

func TestGuardCatchesEachKind(t *testing.T) {
	root := tree(t, map[string]string{
		"recipes/builtin/old.yaml": "name: old\n",
		"recipes/builtin/new.yaml": "name: new\n",
		"a/a.go": `package a
import ("os"; "example.com/x/loopkit")
type C struct { On *bool }
func on(c C) bool { return c.On == nil || *c.On }
func env() bool { return os.Getenv("APP_X") != "off" }
func quiet() bool { return os.Getenv("APP_Y") == "1" }
var _ = loopkit.Loop{Name: "tick"}
`})
	added, err := unrecorded(root, "# a comment\n\nrecipe recipes/builtin/old.yaml\n")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range added {
		got = append(got, d.Kind+" "+d.Key)
	}
	want := "env-on APP_X\nloop a: \"tick\"\nnil-on a.C.On\nrecipe recipes/builtin/new.yaml"
	if strings.Join(got, "\n") != want {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), want)
	}
}
