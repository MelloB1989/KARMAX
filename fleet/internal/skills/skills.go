// Package skills is the operator's Claude Code skills, published by fleetd so
// that any session of theirs — on another machine, in an agent's container —
// installs them with fleetctl instead of being handed files.
//
// A skill is a directory holding a SKILL.md that opens with front matter; its
// name is the directory's. The registry reads the directories fleet.yaml
// names on fleetd's own machine each time it is asked, so a skill written or
// edited there is published as it is, with no step in between.
package skills

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Skill is one published skill.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Files       int    `json:"files"`
	Bytes       int64  `json:"bytes"`
	// Sum changes whenever any file in the skill does: what an installed
	// copy is compared with.
	Sum string `json:"sum"`

	dir string
}

// ErrNoSkill is a name the registry does not publish.
var ErrNoSkill = errors.New("no such skill")

// ErrTooLarge is a skill over the registry's size cap.
var ErrTooLarge = errors.New("skill too large")

// DefaultMaxBytes caps one skill: instructions, scripts and a few assets, not
// a dataset.
const DefaultMaxBytes = 64 << 20

// Registry publishes the skills under Dirs, first directory wins a name.
type Registry struct {
	Dirs []string
	// Except are names never published (a skill fleetctl writes itself, a
	// folder of someone else's).
	Except []string
	// MaxBytes caps one skill; 0 is DefaultMaxBytes.
	MaxBytes int64
}

// Name is a skill's name: what a directory under ~/.claude/skills may be
// called and still be typed on a command line without quoting.
var Name = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

func (r *Registry) max() int64 {
	if r.MaxBytes > 0 {
		return r.MaxBytes
	}
	return DefaultMaxBytes
}

// List is every published skill, by name. A directory that cannot be read
// publishes nothing; a folder that is not a skill is not listed.
func (r *Registry) List() []Skill {
	except := map[string]bool{}
	for _, e := range r.Except {
		except[e] = true
	}
	seen := map[string]bool{}
	var out []Skill
	for _, dir := range r.Dirs {
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			name := e.Name()
			if seen[name] || except[name] || !Name.MatchString(name) {
				continue
			}
			s, ok := r.read(filepath.Join(dir, name), name)
			if !ok {
				continue
			}
			seen[name] = true
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Get is one published skill.
func (r *Registry) Get(name string) (Skill, error) {
	for _, s := range r.List() {
		if s.Name == name {
			return s, nil
		}
	}
	return Skill{}, fmt.Errorf("%w: %s", ErrNoSkill, name)
}

// read is the skill at dir, when it is one: a real directory (a link is
// followed once, to a directory that exists) with a SKILL.md that opens with
// front matter.
func (r *Registry) read(dir, name string) (Skill, bool) {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return Skill{}, false
	}
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
		return Skill{}, false
	}
	desc, ok := describe(filepath.Join(real, "SKILL.md"))
	if !ok {
		return Skill{}, false
	}
	s := Skill{Name: name, Description: desc, dir: real}
	h := sha256.New()
	err = walk(real, func(rel, file string, fi fs.FileInfo) error {
		s.Files++
		s.Bytes += fi.Size()
		if s.Bytes > r.max() {
			return ErrTooLarge
		}
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		fmt.Fprintf(h, "%s\x00%v\x00%d\x00", rel, fi.Mode()&0o111 != 0, fi.Size())
		_, err = io.Copy(h, f)
		return err
	})
	if err != nil {
		return Skill{}, false
	}
	s.Sum = hex.EncodeToString(h.Sum(nil))[:16]
	return s, true
}

// describe reads a SKILL.md's front matter for its description; false when
// the file is not a skill's.
func describe(file string) (string, bool) {
	f, err := os.Open(file)
	if err != nil {
		return "", false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	if !sc.Scan() || strings.TrimSpace(sc.Text()) != "---" {
		return "", false
	}
	desc := ""
	for n := 0; sc.Scan() && n < 200; n++ {
		line := sc.Text()
		if strings.TrimSpace(line) == "---" {
			return desc, true
		}
		if v, ok := strings.CutPrefix(line, "description:"); ok {
			desc = strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return "", false // front matter that never closes
}

// walk visits a skill's regular files in a fixed order. Links, version
// control and editors' leftovers are not part of a skill.
func walk(root string, fn func(rel, file string, fi fs.FileInfo) error) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && (d.Name() == ".git" || d.Name() == "node_modules" || d.Name() == "__pycache__") {
				return filepath.SkipDir
			}
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() || d.Name() == ".DS_Store" || d.Name() == Marker {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		return fn(filepath.ToSlash(rel), p, fi)
	})
}

// Marker is the file fleetctl leaves in a skill it installed: the sum it
// installed, so a later sync knows the copy is its own to replace.
const Marker = ".fleet-skill"

// Pack writes a skill as a gzipped tar of its files, each under the skill's
// name.
func (r *Registry) Pack(name string, w io.Writer) error {
	s, err := r.Get(name)
	if err != nil {
		return err
	}
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	err = walk(s.dir, func(rel, file string, fi fs.FileInfo) error {
		mode := int64(0o644)
		if fi.Mode()&0o111 != 0 {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name + "/" + rel, Mode: mode, Size: fi.Size(), ModTime: fi.ModTime()}); err != nil {
			return err
		}
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		defer f.Close()
		// Exactly the size the header promised: a file growing underneath
		// must not run into the next entry.
		if _, err := io.CopyN(tw, f, fi.Size()); err != nil {
			return fmt.Errorf("%s changed while it was read: %w", rel, err)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}
