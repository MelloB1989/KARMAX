package safegit

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// How far nestedRepos walks a work tree: past either, the repo is refused.
const (
	maxNestedDepth   = 32
	maxNestedEntries = 200000
)

// touchesWorkTree is whether git args reads the work tree, where git may
// start itself in a nested repo (a populated gitlink) on that repo's config.
func touchesWorkTree(args []string) bool {
	i := 0
	for i+1 < len(args) && args[i] == "-c" {
		i += 2
	}
	if i >= len(args) {
		return false
	}
	switch args[i] {
	case "status", "diff", "add", "commit", "stash", "checkout", "switch", "restore", "reset", "merge",
		"rebase", "cherry-pick", "revert", "pull", "rm", "mv", "clean", "grep", "ls-files", "describe",
		"submodule", "read-tree", "update-index", "diff-files", "diff-index", "worktree", "am", "apply":
		return true
	}
	return false
}

// nestedRepos gates every repo nested in r's work tree: a .git dir or file
// at any depth, the gate refusing r when one fails, or when the tree is too
// big to walk.
func nestedRepos(r repo) error {
	if r.root == "" {
		return nil
	}
	n := 0
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		ents, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, fs.ErrPermission) || errors.Is(err, fs.ErrNotExist) {
				return nil // git cannot read it either
			}
			return err
		}
		for _, e := range ents {
			if n++; n > maxNestedEntries {
				return unsafeRepo(r.common, "the work tree has over %d entries to look through for nested repos", maxNestedEntries)
			}
			p := filepath.Join(dir, e.Name())
			if e.Name() == ".git" {
				if dir != r.root {
					if _, st := inspectRepo(dir); st.Err != nil {
						return unsafeRepo(r.common, "nested repo %s: %v", dir, st.Err)
					}
				}
				continue
			}
			if !e.IsDir() {
				continue
			}
			if depth+1 > maxNestedDepth {
				return unsafeRepo(r.common, "the work tree nests over %d dirs deep to look through for nested repos", maxNestedDepth)
			}
			if err := walk(p, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(r.root, 0)
}
