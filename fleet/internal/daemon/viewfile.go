package daemon

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// ViewFile reads a view's file: path inside the project's repo, or under its
// artifacts (artifacts_dir/<project>) with fleetapi.ArtifactsPrefix. An
// os.Root keeps .. and symlinks inside; only a regular file, at most
// fleetapi.MaxViewFile, is read. Nobody reads .git/ or a snapshots.deny
// match; a guest reads artifacts and the files a project's view declares only.
func (f *Fleet) ViewFile(project, path string, guest bool) (*fleetapi.ViewFile, error) {
	p, err := f.db.Project(project)
	if err != nil {
		return nil, notFoundProject(err)
	}
	dir, rel := filepath.Join(f.cfg.Code, p.Repo), path
	arts := false
	if r, ok := strings.CutPrefix(path, fleetapi.ArtifactsPrefix); ok {
		dir, rel, arts = filepath.Join(f.cfg.Compute.ArtifactsDir, p.ID), r, true
	}
	if !fs.ValidPath(rel) || rel == "." || strings.Contains(rel, `\`) {
		return nil, fmt.Errorf("%w: %q is not a path inside the project", ErrBadInput, path)
	}
	deny := f.cfg.Snapshots.Deny
	if deny == nil {
		deny = config.SnapshotDeny
	}
	if denied(rel, append([]string{".git/"}, deny...)) {
		return nil, fmt.Errorf("%w: %q is never shown", ErrForbidden, path)
	}
	if guest && !arts && !viewDeclares(filepath.Join(f.cfg.Views.Dir, p.ID), rel) {
		return nil, fmt.Errorf("%w: no view of this project reads %q", ErrForbidden, path)
	}
	b, err := readInRoot(dir, rel, fleetapi.MaxViewFile)
	if err != nil {
		return nil, err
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

// denied reports whether rel matches a gitignore-style pattern the way
// denySpecs puts it to git: anywhere unless it starts with "/", and
// everything under a match.
func denied(rel string, patterns []string) bool {
	parts := strings.Split(rel, "/")
	for _, p := range patterns {
		p = strings.TrimSuffix(strings.TrimSpace(p), "/")
		if p == "" || strings.HasPrefix(p, ":") {
			continue
		}
		anchored := strings.HasPrefix(p, "/")
		pat := strings.Split(strings.TrimPrefix(p, "/"), "/")
		for i := range parts {
			if anchored && i > 0 {
				break
			}
			if matchParts(pat, parts[i:]) {
				return true
			}
		}
	}
	return false
}

// matchParts reports whether pat matches a prefix of parts, a "**" spanning any number of them.
func matchParts(pat, parts []string) bool {
	if len(pat) == 0 {
		return true
	}
	if pat[0] == "**" {
		for i := 0; i <= len(parts); i++ {
			if matchParts(pat[1:], parts[i:]) {
				return true
			}
		}
		return false
	}
	if len(parts) == 0 {
		return false
	}
	ok, err := path.Match(pat[0], parts[0])
	return err == nil && ok && matchParts(pat[1:], parts[1:])
}

// viewDeclares reports whether a view spec in dir has rel as its file:
// source; a {{template}} in the declared path stands for one path segment.
func viewDeclares(dir, rel string) bool {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if e.IsDir() || ext != ".yaml" && ext != ".yml" && ext != ".json" {
			continue
		}
		b, err := readInRoot(dir, e.Name(), 1<<20)
		if err != nil {
			continue
		}
		var spec struct {
			Source struct {
				File string `yaml:"file"`
			} `yaml:"source"`
		}
		if yaml.Unmarshal(b, &spec) != nil || spec.Source.File == "" {
			continue
		}
		if ok, err := path.Match(templateGlob(spec.Source.File), rel); err == nil && ok {
			return true
		}
	}
	return false
}

// templateGlob is a view's file path as a path.Match pattern: glob
// characters taken literally, each {{...}} a "*".
func templateGlob(p string) string {
	var b strings.Builder
	for {
		i := strings.Index(p, "{{")
		j := strings.Index(p[max(i, 0):], "}}")
		if i < 0 || j < 0 {
			b.WriteString(globQuote(p))
			return b.String()
		}
		b.WriteString(globQuote(p[:i]) + "*")
		p = p[i+j+2:]
	}
}

func globQuote(s string) string {
	return strings.NewReplacer(`*`, `\*`, `?`, `\?`, `[`, `\[`, `\`, `\\`).Replace(s)
}
