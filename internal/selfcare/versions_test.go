package selfcare

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/recipes"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// shelf is a recipes directory, and runs of what is in it.
type shelf struct {
	t     *testing.T
	st    *store.Store
	dir   string
	k     *Keeper
	clock *worktest.Clock
	runs  int
}

func newShelf(t *testing.T) *shelf {
	t.Helper()
	root := t.TempDir()
	s := &shelf{t: t, st: worktest.Store(t, filepath.Join(root, "k.db")), dir: filepath.Join(root, "recipes"), clock: worktest.NewClock()}
	// Runs are stamped by the store with the real time.
	s.clock.Add(time.Since(s.clock.Now()))
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s.k = NewKeeper(s.st, filepath.Join(root, "kept"), nil)
	return s
}

func recipe(prompt string) string {
	return "name: brief\non:\n  manual: true\nsteps:\n  - notify:\n      title: t\n      body: " + prompt + "\n"
}

func (s *shelf) write(body string) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, "brief.yaml"), []byte(body), 0o600); err != nil {
		s.t.Fatal(err)
	}
	s.apply()
}

func (s *shelf) apply() {
	s.t.Helper()
	if err := s.k.Recipes(recipes.LoadAll(s.dir)); err != nil {
		s.t.Fatal(err)
	}
}

func (s *shelf) read() string {
	s.t.Helper()
	b, err := os.ReadFile(filepath.Join(s.dir, "brief.yaml"))
	if err != nil {
		s.t.Fatal(err)
	}
	return string(b)
}

func (s *shelf) run(loop, status string) {
	s.t.Helper()
	s.runWith(loop, status, "why "+status)
}

func (s *shelf) runWith(loop, status, msg string) {
	s.t.Helper()
	s.runs++
	id := fmt.Sprint("run", s.runs)
	if err := s.st.StartLoopRun(store.LoopRun{ID: id, Loop: loop, StartedAt: time.Now()}); err != nil {
		s.t.Fatal(err)
	}
	if err := s.st.FinishLoopRun(id, loop, status, msg, 1, nil); err != nil {
		s.t.Fatal(err)
	}
}

func (s *shelf) trials() {
	s.t.Helper()
	if err := s.k.Trials(context.Background()); err != nil {
		s.t.Fatal(err)
	}
	s.apply() // the watcher sees what Trials wrote
}

func (s *shelf) want(body, why string) {
	s.t.Helper()
	if got := s.read(); got != body {
		s.t.Errorf("%s: the recipe is\n%s", why, got)
	}
}

func TestAFailureInTheFirstThreeRunsBringsBackTheLastVersion(t *testing.T) {
	for n, runs := range [][]string{{"failed"}, {"ok", "dead"}, {"ok", "ok", "failed"}} {
		s := newShelf(t)
		s.write(recipe("one"))
		s.write(recipe("two"))
		for _, r := range runs {
			s.trials()
			s.want(recipe("two"), "restored before a run failed")
			s.run("recipe:brief", r)
		}
		s.trials()
		s.want(recipe("one"), fmt.Sprint("runs ", n))
		// Put back is not changed: failing now restores nothing.
		s.run("recipe:brief", "failed")
		s.trials()
		s.want(recipe("one"), "after the restore")
		changes, err := loadRows[Change](s.st, "change")
		if err != nil || len(changes) != 2 || !changes[1].Restored || changes[0].Restored || changes[0].Files[0] != "recipe:brief" {
			t.Errorf("changes = %+v, %v", changes, err)
		}
	}
}

func TestAChangeThatRanThreeTimesStays(t *testing.T) {
	s := newShelf(t)
	s.write(recipe("one"))
	s.write(recipe("two"))
	for i := 0; i < 3; i++ {
		s.run("recipe:brief", "ok")
	}
	s.run("recipe:brief", "failed")
	s.trials()
	s.want(recipe("two"), "a fourth run failed")
	// And it is what a later change goes back to.
	s.write(recipe("three"))
	s.run("recipe:brief", "failed")
	s.trials()
	s.want(recipe("two"), "after a later change")
}

func TestRunsThatSayNothingAboutTheChangeDoNotCount(t *testing.T) {
	s := newShelf(t)
	s.write(recipe("one"))
	s.run("recipe:brief", "failed") // before the change
	s.write(recipe("two"))
	s.run("recipe:brief", "interrupted")
	s.run("recipe:brief", "waiting")
	s.run("recipe:other", "failed")
	s.trials()
	s.want(recipe("two"), "")
}

// A change on top of one that is still on trial goes back to what was proven.
func TestTheVersionBroughtBackIsOneThatWorked(t *testing.T) {
	s := newShelf(t)
	s.write(recipe("one"))
	s.write(recipe("two"))
	s.write(recipe("three"))
	s.run("recipe:brief", "failed")
	s.trials()
	s.want(recipe("one"), "")
}

// Somebody wrote the file again before the check came round.
func TestANewerEditIsNotOverwritten(t *testing.T) {
	s := newShelf(t)
	s.write(recipe("one"))
	s.write(recipe("two"))
	s.run("recipe:brief", "failed")
	if err := os.WriteFile(filepath.Join(s.dir, "brief.yaml"), []byte(recipe("three")), 0o600); err != nil {
		t.Fatal(err)
	}
	s.trials()
	s.want(recipe("three"), "")
}

func TestANewRecipeAndABrokenOneAreLeftAlone(t *testing.T) {
	s := newShelf(t)
	s.write(recipe("one"))
	s.run("recipe:brief", "failed")
	s.trials()
	s.want(recipe("one"), "there is nothing to go back to")
	s.write("name: [")
	s.trials()
	s.want("name: [", "an edit that does not parse yet is somebody's half-done work")
	s.write(recipe("two"))
	s.run("recipe:brief", "failed")
	s.trials()
	s.want(recipe("one"), "")
}

// When everything fails with the same error the change is not to blame.
func TestAnOutageDoesNotUndoAChange(t *testing.T) {
	s := newShelf(t)
	s.write(recipe("one"))
	s.write(recipe("two"))
	s.run("other", "failed")
	s.run("recipe:brief", "failed") // both "why failed"
	s.trials()
	s.want(recipe("two"), "")
	s.run("recipe:brief", "dead") // "why dead" is its own
	s.trials()
	s.want(recipe("one"), "")
}

func TestTheKeptVersionsSurviveARestartAndAreNotRecipes(t *testing.T) {
	s := newShelf(t)
	s.write(recipe("one"))
	// Changed while the daemon was down.
	if err := os.WriteFile(filepath.Join(s.dir, "brief.yaml"), []byte(recipe("two")), 0o600); err != nil {
		t.Fatal(err)
	}
	s.k = NewKeeper(s.st, s.k.dir, nil)
	s.apply()
	s.run("recipe:brief", "failed")
	s.trials()
	s.want(recipe("one"), "")
	files, err := os.ReadDir(s.k.dir)
	if err != nil || len(files) != 2 {
		t.Fatalf("kept %v, %v", files, err)
	}
	for _, f := range files {
		if strings.HasSuffix(f.Name(), ".yaml") || strings.HasSuffix(f.Name(), ".yml") {
			t.Errorf("%s would be loaded as a recipe", f.Name())
		}
		if info, _ := f.Info(); info.Mode().Perm() != 0o600 {
			t.Errorf("%s is readable by others: %v", f.Name(), info.Mode())
		}
	}
	if info, err := os.Stat(filepath.Join(s.dir, "brief.yaml")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the restored file has mode %v, %v", info.Mode(), err)
	}
	if left, _ := os.ReadDir(s.dir); len(left) != 1 {
		t.Errorf("left in the recipes directory: %v", left)
	}
}

func TestAConfigKeepsItsLastVersion(t *testing.T) {
	s := newShelf(t)
	path := filepath.Join(s.dir, "karmax.conf")
	put := func(body string) {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.k.File(path); err != nil {
			t.Fatal(err)
		}
	}
	put("a: 1")
	if err := s.k.Restore(path); err == nil {
		t.Error("restored a version that never was")
	}
	put("a: 2")
	put("a: 2")
	if err := s.k.Restore(path); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(path); string(b) != "a: 1" {
		t.Errorf("the config is %q", b)
	}
	if err := s.k.File(filepath.Join(s.dir, "not there")); err == nil {
		t.Error("a config that cannot be read was taken as unchanged")
	}
}

func TestOldVersionsAreThrownAway(t *testing.T) {
	s := newShelf(t)
	for i := 0; i < 10; i++ {
		s.write(recipe(fmt.Sprint("version ", i)))
		for j := 0; j < 3; j++ {
			s.run("recipe:brief", "ok")
		}
		s.trials()
	}
	files, err := os.ReadDir(s.k.dir)
	if err != nil || len(files) != 2 {
		t.Errorf("%d versions kept, %v; the one in use and the one before it are enough", len(files), err)
	}
	s.run("recipe:brief", "failed")
	if err := s.k.Restore(filepath.Join(s.dir, "brief.yaml")); err != nil {
		t.Fatal(err)
	}
	s.want(recipe("version 8"), "the last one before it")
}
