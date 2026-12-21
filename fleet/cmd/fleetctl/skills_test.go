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

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/server"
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

// libFleetd is a real fleetd (daemon behind the API) with projects shop, led
// by lead-shop, and web, led by lead-web; fleetctl is pointed at it.
func libFleetd(t *testing.T) (lib string) {
	t.Helper()
	cfg, err := config.Parse([]byte("home: /home/op\nhosts: {h1: {exec: [docker]}}\norchestrator: {host: h1, token_env: O}\nagents:\n  agent-01: {host: h1, token_env: T1}\n"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.StateDir = t.TempDir()
	cfg.Projects.SkillsDir = filepath.Join(cfg.StateDir, "skills")
	db, err := ledger.Open(filepath.Join(cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, p := range []ledger.Project{{ID: "shop", Lead: "lead-shop"}, {ID: "web", Lead: "lead-web"}} {
		p.Repo, p.PlanPath, p.Base = "shop", "plan.yaml", "main"
		if err := db.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}
	f, err := daemon.New(cfg, db, func(string) daemon.Box { return nil }, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(server.Handler(f, server.Tokens{Full: "tok", Relay: "relay"}, nil))
	t.Cleanup(srv.Close)
	ctlEnv(t, &serve{})
	t.Setenv("FLEETD_URL", srv.URL)
	t.Setenv("FLEET_AGENT_KEY", "")
	t.Setenv("FLEET_SANDBOX_KEY", "")
	return filepath.Join(cfg.Projects.SkillsDir, "shop")
}

// writeLibSkill makes a skill at dir/name whose body is body.
func writeLibSkill(t *testing.T, dir, name, body string) string {
	t.Helper()
	src := filepath.Join(dir, name)
	if err := os.MkdirAll(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "SKILL.md"), []byte("---\nname: "+name+"\ndescription: Write a Go service\n---\n"+body+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return src
}

func TestALeadKeepsAProjectsSkillsLibraryThroughFleetd(t *testing.T) {
	lib := libFleetd(t)
	dir := t.TempDir()
	src := writeLibSkill(t, dir, "go-service", "v1")
	if _, err := ctlRun("skills", "lib", "shop", "add", src); err != nil {
		t.Fatal(err)
	}
	if out, err := ctlRun("skills", "lib", "shop", "ls"); err != nil || !strings.Contains(out, "go-service") || !strings.Contains(out, "Write a Go service") {
		t.Fatalf("ls: %q, %v", out, err)
	}

	// Added again, it replaces the copy whole; a skill named old as well.
	writeLibSkill(t, dir, "go-service", "v2")
	old := writeLibSkill(t, dir, "old", "the old one")
	for _, p := range []string{src, old} {
		if _, err := ctlRun("skills", "lib", "shop", "add", p); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(lib, "go-service", "SKILL.md")); !strings.Contains(string(b), "v2") {
		t.Errorf("after the second add: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(lib, "old", "SKILL.md")); !strings.Contains(string(b), "the old one") {
		t.Errorf("old: %q", b)
	}
	if ents, _ := os.ReadDir(lib); len(ents) != 2 {
		t.Errorf("library holds %d entries, want 2", len(ents))
	}

	for _, args := range [][]string{
		{"skills", "lib", "shop", "add", dir},                                       // not a skill
		{"skills", "lib", "shop", "add", writeLibSkill(t, dir, "worktrunk", "x")},   // the image's
		{"skills", "lib", "shop", "add", writeLibSkill(t, dir, "fleet-agent", "x")}, // the image's
		{"skills", "lib", "shop", "rm", "../shop"},
		{"skills", "lib", "../x", "ls"},
		{"skills", "lib", "nope", "ls"}, // no such project
	} {
		if _, err := ctlRun(args...); err == nil {
			t.Errorf("%q was taken", args)
		}
	}
	if _, err := os.Stat(filepath.Join(lib, "worktrunk")); err == nil {
		t.Error("an image skill's name went into the library")
	}

	// Its lead may; another project's lead may not, and learns nothing of it.
	t.Setenv("FLEET_SESSION", "lead-shop")
	if out, err := ctlRun("skills", "lib", "shop", "ls"); err != nil || !strings.Contains(out, "go-service") {
		t.Errorf("its lead: %q, %v", out, err)
	}
	t.Setenv("FLEET_SESSION", "lead-web")
	if out, err := ctlRun("skills", "lib", "shop", "ls"); err == nil || strings.Contains(out+err.Error(), "go-service") {
		t.Errorf("web's lead: %q, %v", out, err)
	}
	if _, err := ctlRun("skills", "lib", "shop", "rm", "go-service"); err == nil {
		t.Error("web's lead removed shop's skill")
	}
	t.Setenv("FLEET_SESSION", "")

	// Only the full scope reaches a library.
	t.Setenv("FLEET_TOKEN", "relay")
	if _, err := ctlRun("skills", "lib", "shop", "ls"); err == nil {
		t.Error("relay scope listed it")
	}
	t.Setenv("FLEET_TOKEN", "tok")

	if _, err := ctlRun("skills", "lib", "shop", "rm", "go-service"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(lib, "go-service")); err == nil {
		t.Error("rm left the skill there")
	}
}
