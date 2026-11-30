package skills

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func write(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

const front = "---\nname: edit-video\ndescription: \"Cut a video to the beat\"\n---\n\n# How\n"

func registry(t *testing.T) (*Registry, string, string) {
	t.Helper()
	a, b := t.TempDir(), t.TempDir()
	write(t, filepath.Join(a, "edit-video", "SKILL.md"), front, 0o644)
	write(t, filepath.Join(a, "edit-video", "scripts", "cut.sh"), "#!/bin/sh\necho cut\n", 0o755)
	write(t, filepath.Join(a, "edit-video", ".git", "config"), "[core]\n", 0o644)
	write(t, filepath.Join(a, "edit-video", Marker), "stale\n", 0o644)
	write(t, filepath.Join(a, "notes", "README.md"), "not a skill\n", 0o644)                       // no SKILL.md
	write(t, filepath.Join(a, "half", "SKILL.md"), "# no front matter\n", 0o644)                   // not a skill's
	write(t, filepath.Join(a, "fleet", "SKILL.md"), front, 0o644)                                  // excepted
	write(t, filepath.Join(a, "Bad Name", "SKILL.md"), front, 0o644)                               // not a name
	write(t, filepath.Join(b, "edit-video", "SKILL.md"), "---\ndescription: second\n---\n", 0o644) // the first directory has the name
	write(t, filepath.Join(b, "review", "SKILL.md"), "---\ndescription: Review a branch\n---\n", 0o644)
	if err := os.Symlink(filepath.Join(a, "gone"), filepath.Join(a, "dangling")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(b, "review"), filepath.Join(a, "linked")); err != nil {
		t.Fatal(err)
	}
	return &Registry{Dirs: []string{a, filepath.Join(a, "missing"), b}, Except: []string{"fleet"}}, a, b
}

func TestOnlySkillsArePublished(t *testing.T) {
	r, a, _ := registry(t)
	var names []string
	for _, s := range r.List() {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "edit-video,linked,review" {
		t.Fatalf("published %v", names)
	}
	s, err := r.Get("edit-video")
	if err != nil {
		t.Fatal(err)
	}
	if s.Description != "Cut a video to the beat" || s.Files != 2 || len(s.Sum) != 16 {
		t.Fatalf("skill %+v: the first directory's, with its two files (no .git, no marker)", s)
	}
	if _, err := r.Get("fleet"); !errors.Is(err, ErrNoSkill) {
		t.Errorf("an excepted name was published: %v", err)
	}

	// Any change to any file is a new sum; a mode change too.
	before := s.Sum
	write(t, filepath.Join(a, "edit-video", "scripts", "cut.sh"), "#!/bin/sh\necho cut2\n", 0o755)
	if s2, _ := r.Get("edit-video"); s2.Sum == before {
		t.Error("an edited file left the sum as it was")
	}
	s3, _ := r.Get("edit-video")
	os.Chmod(filepath.Join(a, "edit-video", "scripts", "cut.sh"), 0o644)
	if s4, _ := r.Get("edit-video"); s4.Sum == s3.Sum {
		t.Error("a script that stopped being executable left the sum as it was")
	}
}

func TestASkillIsPackedUnderItsName(t *testing.T) {
	r, a, _ := registry(t)
	if err := os.Symlink("/etc/passwd", filepath.Join(a, "edit-video", "secrets")); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := r.Pack("edit-video", &buf); err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	got := map[string]int64{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg {
			t.Errorf("%s is not a regular file in the archive", h.Name)
		}
		got[h.Name] = h.Mode
	}
	var names []string
	for n := range got {
		names = append(names, n)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "edit-video/SKILL.md,edit-video/scripts/cut.sh" {
		t.Fatalf("packed %v: links, version control and the install marker stay behind", names)
	}
	if got["edit-video/scripts/cut.sh"] != 0o755 || got["edit-video/SKILL.md"] != 0o644 {
		t.Errorf("modes %v", got)
	}
	if err := r.Pack("nobody", io.Discard); !errors.Is(err, ErrNoSkill) {
		t.Errorf("packing a skill that is not there: %v", err)
	}
}

func TestASkillOverTheCapIsNotPublished(t *testing.T) {
	r, a, _ := registry(t)
	r.MaxBytes = 64
	write(t, filepath.Join(a, "edit-video", "big.bin"), strings.Repeat("x", 200), 0o644)
	// The copy over the cap is not published; the next directory's is.
	if s, err := r.Get("edit-video"); err != nil || s.Description != "second" {
		t.Fatalf("a skill over the cap: %+v, %v", s, err)
	}
	r.Dirs = r.Dirs[:1]
	if _, err := r.Get("edit-video"); !errors.Is(err, ErrNoSkill) {
		t.Fatalf("a skill over the cap, with no other copy: %v", err)
	}
}
