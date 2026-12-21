package views

import (
	"path/filepath"
	"testing"
)

// The sample project's views load: a fleet board and a shell command's table.
func TestSampleProjectViewsLoad(t *testing.T) {
	specs, errs := Load(filepath.Join("..", "..", "..", "examples", "sample-project", "views"))
	for _, e := range errs {
		t.Errorf("%s: %v", e.Path, e.Err)
	}
	if len(specs) != 2 {
		t.Fatalf("specs: %d, want 2", len(specs))
	}
	if b := specs[0]; b.Name != "board" || b.Source.Fleet != "tasks" || b.Layout != "board" {
		t.Errorf("board: %+v", b)
	}
	if c := specs[1]; c.Name != "commits" || len(c.Source.Command) != 3 || c.Source.Command[0] != "sh" || c.Source.Format != "table" {
		t.Errorf("commits: %+v", c)
	}
}
