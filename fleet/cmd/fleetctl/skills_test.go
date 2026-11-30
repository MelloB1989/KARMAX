package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/skills"
)

// skillsFleetd serves a registry the way fleetd does.
func skillsFleetd(t *testing.T, reg *skills.Registry) *client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, `{"error":"no"}`, 401)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, fleetapi.PathSkills)
		if name == "" {
			json.NewEncoder(w).Encode(fleetapi.SkillList{Skills: reg.List()})
			return
		}
		s, err := reg.Get(strings.TrimPrefix(name, "/"))
		if err != nil {
			http.Error(w, `{"error":"no such skill"}`, 404)
			return
		}
		w.Header().Set(fleetapi.HeaderSkillSum, s.Sum)
		_ = reg.Pack(s.Name, w)
	}))
	t.Cleanup(srv.Close)
	return &client{base: srv.URL, token: "tok"}
}

func put(t *testing.T, path, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func TestSkillsInstallUpdateAndLeaveOthersAlone(t *testing.T) {
	src, dst := t.TempDir(), filepath.Join(t.TempDir(), "skills")
	put(t, filepath.Join(src, "edit-video", "SKILL.md"), "---\ndescription: Cut a video to the beat\n---\nv1\n", 0o644)
	put(t, filepath.Join(src, "edit-video", "scripts", "cut.sh"), "#!/bin/sh\n", 0o755)
	put(t, filepath.Join(src, "review", "SKILL.md"), "---\ndescription: Review a branch\n---\n", 0o644)
	reg := &skills.Registry{Dirs: []string{src}}
	c := skillsFleetd(t, reg)

	var out bytes.Buffer
	if err := installSkills(c, reg.List(), []string{"edit-video"}, dst, false, &out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "edit-video", "SKILL.md")); !strings.HasSuffix(string(b), "v1\n") {
		t.Fatalf("installed SKILL.md: %q", b)
	}
	if fi, err := os.Stat(filepath.Join(dst, "edit-video", "scripts", "cut.sh")); err != nil || fi.Mode()&0o111 == 0 {
		t.Fatalf("the script did not arrive executable: %v", err)
	}
	first, _ := reg.Get("edit-video")
	if sum, ours := installedSum(dst, "edit-video"); !ours || sum != first.Sum {
		t.Fatalf("marker %q %v, want %s", sum, ours, first.Sum)
	}

	// Nothing changed: nothing fetched. The skill edited on fleetd's machine
	// (a file gone, one changed): the copy here becomes exactly that.
	out.Reset()
	if err := installSkills(c, reg.List(), []string{"edit-video"}, dst, false, &out); err != nil || !strings.Contains(out.String(), "up to date") {
		t.Fatalf("a second install: %v %q", err, out.String())
	}
	put(t, filepath.Join(src, "edit-video", "SKILL.md"), "---\ndescription: Cut a video to the beat\n---\nv2\n", 0o644)
	os.RemoveAll(filepath.Join(src, "edit-video", "scripts"))
	var list bytes.Buffer
	printSkills(&list, reg.List(), dst)
	if !strings.Contains(list.String(), "outdated") || !strings.Contains(list.String(), "Review a branch") {
		t.Fatalf("list:\n%s", list.String())
	}
	if err := installSkills(c, reg.List(), []string{"edit-video"}, dst, false, &out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "edit-video", "SKILL.md")); !strings.HasSuffix(string(b), "v2\n") {
		t.Fatalf("updated SKILL.md: %q", b)
	}
	if _, err := os.Stat(filepath.Join(dst, "edit-video", "scripts")); err == nil {
		t.Fatal("a file the skill no longer has was left behind")
	}
	if m, _ := filepath.Glob(filepath.Join(dst, ".fleet-skill-*")); len(m) != 0 {
		t.Fatalf("download leftovers: %v", m)
	}

	// Install replaces whatever copy is there. One written here by hand is
	// not lost: it is kept aside, and rm still never takes it.
	put(t, filepath.Join(dst, "review", "SKILL.md"), "---\ndescription: mine, in progress\n---\n", 0o644)
	if err := removeSkill(dst, "review"); err == nil {
		t.Fatal("removed a skill fleetctl did not install")
	}
	out.Reset()
	if err := installSkills(c, reg.List(), []string{"review"}, dst, false, &out); err != nil {
		t.Fatalf("install over a hand-made copy: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "review", "SKILL.md")); strings.Contains(string(b), "in progress") {
		t.Fatal("the hand-made copy was not replaced")
	}
	kept, _ := filepath.Glob(filepath.Join(dst, ".replaced", "review-*", "SKILL.md"))
	if len(kept) != 1 || !strings.Contains(out.String(), ".replaced") {
		t.Fatalf("the hand-made copy was not kept aside: %v %q", kept, out.String())
	}
	if b, _ := os.ReadFile(kept[0]); !strings.Contains(string(b), "in progress") {
		t.Fatal("what was kept aside is not the hand-made copy")
	}

	// A copy fleetctl installed and someone edited since is replaced too,
	// and the edit kept aside; one installed and untouched is just replaced.
	put(t, filepath.Join(dst, "edit-video", "SKILL.md"), "---\ndescription: Cut a video to the beat\n---\nv2, with my note\n", 0o644)
	out.Reset()
	if err := installSkills(c, reg.List(), []string{"edit-video"}, dst, false, &out); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "edit-video", "SKILL.md")); strings.Contains(string(b), "my note") || !strings.Contains(out.String(), ".replaced") {
		t.Fatalf("an edited install was not replaced and kept: %q / %q", b, out.String())
	}
	put(t, filepath.Join(src, "edit-video", "SKILL.md"), "---\ndescription: Cut a video to the beat\n---\nv3\n", 0o644)
	out.Reset()
	if err := installSkills(c, reg.List(), []string{"edit-video"}, dst, false, &out); err != nil || strings.Contains(out.String(), ".replaced") {
		t.Fatalf("an untouched install was kept aside: %v %q", err, out.String())
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "edit-video", "SKILL.md")); !strings.HasSuffix(string(b), "v3\n") {
		t.Fatalf("not updated: %q", b)
	}
	if err := removeSkill(dst, "review"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "review")); err == nil {
		t.Fatal("rm left the skill there")
	}
	if err := installSkills(c, reg.List(), []string{"nobody"}, dst, false, &out); err == nil {
		t.Fatal("installed a skill fleetd does not publish")
	}
	if err := removeSkill(dst, "../edit-video"); err == nil {
		t.Fatal("rm took a path for a name")
	}

	// A task run with skills opens by saying which, and how to get them.
	line, err := skillsLine([]string{"review,edit-video", "review"}, reg.List())
	if err != nil || !strings.Contains(line, "Skills for this task: review, edit-video.") || !strings.Contains(line, "`fleetctl skills install review edit-video`") {
		t.Fatalf("skills line %q, %v", line, err)
	}
	if _, err := skillsLine([]string{"nobody"}, reg.List()); err == nil {
		t.Fatal("a task was given a skill fleetd does not publish")
	}
}
