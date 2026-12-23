package daemon

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/filexfer"
	"github.com/MelloB1989/karmax/fleet/internal/skills"
)

// A project's skills library, kept by fleetd in projects.skills_dir: its
// lead's and the operator's to change (mayUseLibrary); the server lets only
// the full scope here.

// LibSkills lists a project's library.
func (f *Fleet) LibSkills(project, from string) ([]skills.Skill, error) {
	if err := f.mayUseLibrary(project, from); err != nil {
		return nil, err
	}
	list := (&skills.Registry{Dirs: []string{f.libDir(project)}, Except: f.reservedSkills()}).List()
	if list == nil {
		list = []skills.Skill{}
	}
	return list, nil
}

// AddLibSkill puts the skill in tgz (a gzipped tar of one directory, named as
// the skill, as skills.Registry.Pack writes) in a project's library,
// replacing one of its name whole: the old one is put back should the swap
// fail. A fleet or image skill's name is refused.
func (f *Fleet) AddLibSkill(project, from string, tgz io.Reader) (skills.Skill, error) {
	if err := f.ProjectWritable(project); err != nil {
		return skills.Skill{}, err
	}
	if err := f.mayUseLibrary(project, from); err != nil {
		return skills.Skill{}, err
	}
	dir := f.libDir(project)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return skills.Skill{}, err
	}
	tmp, err := os.MkdirTemp(dir, ".add-")
	if err != nil {
		return skills.Skill{}, err
	}
	defer os.RemoveAll(tmp)
	gz, err := gzip.NewReader(filexfer.Limit(tgz, skills.DefaultMaxBytes))
	if err != nil {
		return skills.Skill{}, fmt.Errorf("%w: want a skill as a gzipped tar: %v", ErrBadInput, err)
	}
	stage := filepath.Join(tmp, "new")
	if err := filexfer.Extract(stage, filexfer.Limit(gz, skills.DefaultMaxBytes)); err != nil {
		return skills.Skill{}, fmt.Errorf("%w: %v", ErrBadInput, err)
	}
	ents, err := os.ReadDir(stage)
	if err != nil {
		return skills.Skill{}, err
	}
	if err := filepath.WalkDir(stage, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("%w: %s is a symlink: a skill holds none", ErrBadInput, strings.TrimPrefix(p, stage+"/"))
		}
		return err
	}); err != nil {
		return skills.Skill{}, err
	}
	if len(ents) != 1 || !ents[0].IsDir() {
		return skills.Skill{}, fmt.Errorf("%w: want one skill's directory in the archive", ErrBadInput)
	}
	name := ents[0].Name()
	if !skills.Name.MatchString(name) {
		return skills.Skill{}, fmt.Errorf("%w: %q is not a skill's name", ErrBadInput, name)
	}
	if slices.Contains(f.reservedSkills(), name) {
		return skills.Skill{}, fmt.Errorf("%w: %s is one of the fleet's own skills: a library does not hold it", ErrBadInput, name)
	}
	if _, err := (&skills.Registry{Dirs: []string{stage}}).Get(name); err != nil {
		return skills.Skill{}, fmt.Errorf("%w: %s is not a skill: want a SKILL.md with front matter", ErrBadInput, name)
	}
	dst, aside := filepath.Join(dir, name), filepath.Join(tmp, "old")
	had := true
	if err := os.Rename(dst, aside); errors.Is(err, os.ErrNotExist) {
		had = false
	} else if err != nil {
		return skills.Skill{}, err
	}
	if err := os.Rename(filepath.Join(stage, name), dst); err != nil {
		if had {
			if rerr := os.Rename(aside, dst); rerr != nil {
				f.Log("skills: putting %s's %s back: %v (it is in %s)", project, name, rerr, aside)
			}
		}
		return skills.Skill{}, err
	}
	return (&skills.Registry{Dirs: []string{dir}}).Get(name)
}

// RemoveLibSkill takes a skill out of a project's library.
func (f *Fleet) RemoveLibSkill(project, from, name string) error {
	if err := f.ProjectWritable(project); err != nil {
		return err
	}
	if err := f.mayUseLibrary(project, from); err != nil {
		return err
	}
	if !skills.Name.MatchString(name) {
		return fmt.Errorf("%w: %q is not a skill's name", ErrBadInput, name)
	}
	p := filepath.Join(f.libDir(project), name)
	if _, err := os.Lstat(p); err != nil {
		return fmt.Errorf("%w: no skill %s in project %s's library", ErrBadInput, name, project)
	}
	return os.RemoveAll(p)
}
