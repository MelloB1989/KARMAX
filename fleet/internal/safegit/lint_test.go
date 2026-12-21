package safegit

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// gitExec is git started some other way than through safegit.
var gitExec = regexp.MustCompile(`exec\.Command(Context)?\([^)]*"git"|\[\]string\{"git"`)

func TestNoGitOutsideSafegit(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		if filepath.Dir(p) == filepath.Join(root, "internal", "safegit") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for i, l := range strings.Split(string(b), "\n") {
			if gitExec.MatchString(l) {
				rel, _ := filepath.Rel(root, p)
				t.Errorf("%s:%d runs git without safegit: %s", rel, i+1, strings.TrimSpace(l))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
