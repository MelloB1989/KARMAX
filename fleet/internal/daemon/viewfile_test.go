package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A view's file is read inside the project's repo or its artifacts only:
// .., absolute paths, symlinks out, dirs and big files are refused.
func TestViewFileStaysInsideTheProject(t *testing.T) {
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
		v, err := f.ViewFile(c.project, c.path)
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
