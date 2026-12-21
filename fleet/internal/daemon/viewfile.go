package daemon

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// ViewFile reads a view's file: path inside the project's repo, or under its
// artifacts (artifacts_dir/<project>) with fleetapi.ArtifactsPrefix. An
// os.Root keeps .. and symlinks inside; only a regular file, at most
// fleetapi.MaxViewFile, is read.
func (f *Fleet) ViewFile(project, path string) (*fleetapi.ViewFile, error) {
	p, err := f.db.Project(project)
	if err != nil {
		return nil, notFoundProject(err)
	}
	dir, rel := filepath.Join(f.cfg.Code, p.Repo), path
	if r, ok := strings.CutPrefix(path, fleetapi.ArtifactsPrefix); ok {
		dir, rel = filepath.Join(f.cfg.Compute.ArtifactsDir, p.ID), r
	}
	if !fs.ValidPath(rel) || rel == "." || strings.Contains(rel, `\`) {
		return nil, fmt.Errorf("%w: %q is not a path inside the project", ErrBadInput, path)
	}
	b, err := readInRoot(dir, rel, fleetapi.MaxViewFile)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &fleetapi.ViewFile{Path: path, Data: b}, nil
}

// readInRoot reads rel inside dir, never leaving it, refusing more than max bytes. Its errors never name dir.
func readInRoot(dir, rel string, max int64) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("%w: no such file", ErrNoTask)
	}
	defer root.Close()
	fh, err := root.Open(rel)
	if err != nil {
		return nil, rootErr(err)
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return nil, rootErr(err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: not a regular file", ErrBadInput)
	}
	if st.Size() > max {
		return nil, fmt.Errorf("%w: larger than %d KiB", ErrTooBig, max>>10)
	}
	b, err := io.ReadAll(io.LimitReader(fh, max+1))
	if err != nil {
		return nil, rootErr(err)
	}
	if int64(len(b)) > max {
		return nil, fmt.Errorf("%w: larger than %d KiB", ErrTooBig, max>>10)
	}
	return b, nil
}

// ErrTooBig is a file over its cap.
var ErrTooBig = errors.New("too large")

// rootErr is err without the path, which names fleetd's dirs: not found, or
// refused for leaving the root.
func rootErr(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: no such file", ErrNoTask)
	}
	if strings.Contains(err.Error(), "escapes") {
		return fmt.Errorf("%w: the path leaves the project", ErrForbidden)
	}
	return err
}
