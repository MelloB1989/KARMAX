package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A view's file is read inside the project's repo or its artifacts only:
// .., absolute paths, symlinks out, dirs and big files are refused.
func TestViewFileStaysInsideTheProject(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.cfg.Code, f.cfg.Compute.ArtifactsDir = t.TempDir(), t.TempDir()
	repo, arts, outside := filepath.Join(f.cfg.Code, "shop"), filepath.Join(f.cfg.Compute.ArtifactsDir, "shop"), t.TempDir()
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(repo, "status/board.json"), `[{"a":1}]`)
	write(filepath.Join(arts, "T1/report.md"), "# report")
	write(filepath.Join(outside, "secret.txt"), "nope")
	write(filepath.Join(repo, "big.json"), strings.Repeat("x", fleetapi.MaxViewFile+1))
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(repo, "out.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("status/board.json", filepath.Join(repo, "in.json")); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := f.db.PutProject(ledger.Project{ID: "shop", Repo: "shop", PlanPath: "plan.yaml", Base: "main", Created: now, Updated: now}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		project, path, want string
		err                 error
	}{
		{"shop", "status/board.json", `[{"a":1}]`, nil},
		{"shop", "in.json", `[{"a":1}]`, nil},
		{"shop", "@artifacts/T1/report.md", "# report", nil},
		{"shop", "../shop/status/board.json", "", ErrBadInput},
		{"shop", "@artifacts/../shop/status/board.json", "", ErrBadInput},
		{"shop", "/etc/passwd", "", ErrBadInput},
		{"shop", "out.txt", "", ErrForbidden},
		{"shop", "status", "", ErrBadInput},
		{"shop", "big.json", "", ErrTooBig},
		{"shop", "none.json", "", ErrNoTask},
		{"nope", "status/board.json", "", ErrNoTask},
	} {
		v, err := f.ViewFile(c.project, c.path, false)
		if c.err != nil {
			if !errors.Is(err, c.err) {
				t.Errorf("%s %s: %v, want %v", c.project, c.path, err, c.err)
			}
			if err != nil && (strings.Contains(err.Error(), f.cfg.Code) || strings.Contains(err.Error(), outside)) {
				t.Errorf("%s: the error names fleetd's dirs: %v", c.path, err)
			}
			continue
		}
		if err != nil || string(v.Data) != c.want {
			t.Errorf("%s %s: %v %q", c.project, c.path, err, v)
		}
	}
}

// Nobody reads .git/ or a snapshots.deny match; a guest reads artifacts and
// the files a view of the project declares only.
func TestViewFileGuestsAndDenied(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.cfg.Code, f.cfg.Compute.ArtifactsDir, f.cfg.Views.Dir = t.TempDir(), t.TempDir(), t.TempDir()
	write := func(p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	repo := filepath.Join(f.cfg.Code, "shop")
	for _, p := range []string{".env", ".env.local", "app/.env", ".git/config", "keys/server.pem", "status/board.json", "reports/m1.json", "src/main.go", "notes.md"} {
		write(filepath.Join(repo, p), "x")
	}
	write(filepath.Join(f.cfg.Compute.ArtifactsDir, "shop/T1/report.md"), "x")
	write(filepath.Join(f.cfg.Compute.ArtifactsDir, "shop/T1/.env"), "x")
	write(filepath.Join(f.cfg.Views.Dir, "shop/board.yaml"), "source: {file: status/board.json}\n")
	write(filepath.Join(f.cfg.Views.Dir, "shop/reports.json"), `{"source": {"file": "reports/{{vars.m}}.json"}, "vars": {"m": "m1"}}`)
	write(filepath.Join(f.cfg.Views.Dir, "shop/env.yaml"), "source: {file: .env}\n")
	write(filepath.Join(f.cfg.Views.Dir, "other/src.yaml"), "source: {file: src/main.go}\n")
	now := time.Now()
	if err := f.db.PutProject(ledger.Project{ID: "shop", Repo: "shop", PlanPath: "plan.yaml", Base: "main", Created: now, Updated: now}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path        string
		guest, isOK bool
	}{
		{"src/main.go", false, true},
		{"status/board.json", true, true},
		{"reports/m1.json", true, true},
		{"@artifacts/T1/report.md", true, true},
		{"src/main.go", true, false},
		{"notes.md", true, false},
		{".env", false, false},
		{".env", true, false},
		{".env.local", false, false},
		{"app/.env", false, false},
		{".git/config", false, false},
		{"keys/server.pem", false, false},
		{"@artifacts/T1/.env", true, false},
	} {
		_, err := f.ViewFile("shop", c.path, c.guest)
		if c.isOK && err != nil {
			t.Errorf("%s guest=%v: %v", c.path, c.guest, err)
		}
		if !c.isOK && !errors.Is(err, ErrForbidden) {
			t.Errorf("%s guest=%v: %v, want forbidden", c.path, c.guest, err)
		}
	}
}

func TestDenied(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		path string
		want bool
	}{
		{".env", true}, {"a/b/.env.prod", true}, {".git", true}, {".git/HEAD", true}, {"sub/.git/config", true},
		{".secrets/x", true}, {"a/.aws/credentials", true}, {"id_rsa", true}, {"x/credentials-prod.json", true},
		{"env.go", false}, {"src/main.go", false}, {"docs/key.md", false}, {"my.gitignore", false},
	} {
		if got := denied(c.path, append([]string{".git/", "/top.txt"}, config.SnapshotDeny...)); got != c.want {
			t.Errorf("denied(%q) = %v", c.path, got)
		}
	}
	if !denied("top.txt", []string{"/top.txt"}) || denied("a/top.txt", []string{"/top.txt"}) {
		t.Error("an anchored pattern matches at the top only")
	}
}
