package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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

	// --skill names, split at commas, each once.
	if got := skillNames([]string{"review,edit-video", " review "}); !slices.Equal(got, []string{"review", "edit-video"}) {
		t.Fatalf("skill names %q", got)
	}
}

func TestALeadKeepsAProjectsSkillsLibraryOnFleetdsMachine(t *testing.T) {
	dir := t.TempDir()
	yml := "home: /home/op\nstate_dir: " + dir + "/state\nhosts:\n  h1: {exec: [docker]}\n" +
		"orchestrator: {host: h1, native: true}\nagents:\n  agent-01: {host: h1, token_env: T1}\n"
	if err := os.WriteFile(dir+"/fleet.yaml", []byte(yml), 0o600); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "src", "go-service")
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("---\nname: go-service\ndescription: Write a Go service\n---\nv1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := &serve{out: map[string]string{"/v1/whoami": `{"scope":"full"}`}}
	ctlEnv(t, s)
	t.Setenv("FLEET_CONFIG", dir+"/fleet.yaml")
	lib := filepath.Join(dir, "state", "skills", "shop")

	if _, err := ctlRun("skills", "lib", "shop", "add", src); err != nil {
		t.Fatal(err)
	}
	if out, err := ctlRun("skills", "lib", "shop", "ls"); err != nil || !strings.Contains(out, "go-service") || !strings.Contains(out, "Write a Go service") {
		t.Fatalf("ls: %q, %v", out, err)
	}

	// Added again, it replaces the copy whole.
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("---\nname: go-service\ndescription: Write a Go service\n---\nv2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ctlRun("skills", "lib", "shop", "add", src); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(lib, "go-service", "SKILL.md")); !strings.Contains(string(b), "v2") {
		t.Errorf("after the second add: %q", b)
	}
	if ents, _ := os.ReadDir(lib); len(ents) != 1 {
		t.Errorf("library holds %d entries, want 1", len(ents))
	}

	if _, err := ctlRun("skills", "lib", "shop", "add", filepath.Join(dir, "src")); err == nil {
		t.Error("added a directory that is not a skill")
	}
	if _, err := ctlRun("skills", "lib", "shop", "rm", "../shop"); err == nil {
		t.Error("rm took a path for a name")
	}
	if _, err := ctlRun("skills", "lib", "../x", "ls"); err == nil {
		t.Error("a path was taken for a project")
	}
	if _, err := ctlRun("skills", "lib", "shop", "rm", "go-service"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(lib, "go-service")); err == nil {
		t.Error("rm left the skill there")
	}

	// Only the full scope keeps a library.
	s.out["/v1/whoami"] = `{"scope":"relay"}`
	if _, err := ctlRun("skills", "lib", "shop", "add", src); err == nil || !strings.Contains(err.Error(), "full scope") {
		t.Errorf("relay scope: %v", err)
	}
}
