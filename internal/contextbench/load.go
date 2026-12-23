package contextbench

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// SetFile is the file a bench folder holds its set in.
const SetFile = "set.json"

//go:embed testdata/fakeorg/set.json
var fakeOrgFS embed.FS

// FakeOrg is the made-up organisation the CI bench runs on.
func FakeOrg() (*Set, error) {
	return LoadFS(fakeOrgFS, "testdata/fakeorg/"+SetFile)
}

// LoadFS reads a set from a file system, without the privacy check: for the
// made-up organisation built into the binary.
func LoadFS(fsys fs.FS, name string) (*Set, error) {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, err
	}
	return parseSet(b)
}

// LoadDir reads the set in a private folder. It refuses a folder, or a file
// in it, that anyone but its owner can read: private cases hold real
// conversations.
func LoadDir(dir string) (*Set, error) {
	if err := checkPrivate(dir); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(dir, SetFile))
	if err != nil {
		return nil, err
	}
	return parseSet(b)
}

// checkPrivate fails when dir or anything directly in it is open to group or
// others.
func checkPrivate(dir string) error {
	st, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !st.IsDir() {
		return fmt.Errorf("%s is not a folder", dir)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("refusing %s: others can read it (mode %o; want 700)", dir, st.Mode().Perm())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		info, err := os.Lstat(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("refusing %s: %s is a symlink", dir, e.Name())
		}
		if info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("refusing %s: others can read %s (mode %o; want 600)", dir, e.Name(), info.Mode().Perm())
		}
	}
	return nil
}

func parseSet(b []byte) (*Set, error) {
	var s Set
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, fmt.Errorf("parse set: %w", err)
	}
	if err := s.Validate(); err != nil {
		return nil, err
	}
	return &s, nil
}
