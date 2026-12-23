package commstest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// notChannels are the packages under the channel and source trees that are
// not a channel or a source, with why.
var notChannels = map[string]string{
	"internal/comms/commstest":    "this suite",
	"internal/sources/googleacct": "the Google API client the gmail, gchat and gcal sources read through",
}

// Every chat adapter and every source runs the conformance suite, so a new
// one cannot be added without either passing it or declaring its gaps.
func TestEveryChannelAndSourceRunsTheSuite(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	for _, tree := range []string{"internal/comms", "internal/sources"} {
		entries, err := os.ReadDir(filepath.Join(root, tree))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range entries {
			if !e.IsDir() {
				continue
			}
			pkg := tree + "/" + e.Name()
			if _, ok := notChannels[pkg]; ok {
				continue
			}
			n++
			if !runsSuite(t, filepath.Join(root, pkg)) {
				t.Errorf("%s does not run commstest.Run in a test", pkg)
			}
		}
		if n == 0 {
			t.Errorf("%s: no channels found", tree)
		}
	}
}

func runsSuite(t *testing.T, dir string) bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "commstest.Run(") {
			return true
		}
	}
	return false
}
