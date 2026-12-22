package mirror

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// In production a mirror_dir under a sticky, world-writable dir such as /tmp
// is refused: only tests let it through.
func TestStickyParentRefused(t *testing.T) {
	// Not parallel: fixture sets env with t.Setenv.
	st, err := os.Stat(os.TempDir())
	if err != nil || st.Mode()&os.ModeSticky == 0 || st.Mode().Perm()&0o002 == 0 || st.Sys().(*syscall.Stat_t).Uid != 0 {
		t.Skip("the temp dir is not a root-owned sticky world-writable dir")
	}
	s, _, _ := fixture(t)
	s.TestStickyParents = false
	if _, err := s.Out(context.Background(), "proj"); err == nil || !strings.Contains(err.Error(), "mirror refused") {
		t.Fatalf("mirror under %s: %v", os.TempDir(), err)
	}
}

// upload-pack in the checkout reads neither a global config nor the
// system's, where uploadpack.packObjectsHook would run.
func TestCheckoutPackIgnoresGlobalConfig(t *testing.T) {
	// Not parallel: fixture sets env with t.Setenv.
	s, canon, hostCode := fixture(t)
	if _, err := s.Out(context.Background(), "proj"); err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(hostCode, "proj")
	commit(t, work, "x")
	marker := filepath.Join(t.TempDir(), "marker")
	global := filepath.Join(t.TempDir(), "gitconfig")
	cfg := "[uploadpack]\n\tpackObjectsHook = \"echo ran >> " + marker + "; exec\"\n"
	if err := os.WriteFile(global, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	fetch := func(uploadPack string) {
		t.Helper()
		cmd := exec.Command("git", "-C", canon, "-c", "protocol.file.allow=always", "fetch", "-q", "--upload-pack="+uploadPack, work, "+HEAD:refs/fleettest/x")
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+global)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("fetch: %v: %s", err, out)
		}
	}
	fetch("git-upload-pack")
	if _, err := os.Stat(marker); err != nil {
		t.Skip("this git does not run packObjectsHook from global config")
	}
	_ = os.Remove(marker)
	gitIn(t, canon, "update-ref", "-d", "refs/fleettest/x")
	fetch(s.checkoutPack(context.Background(), "fleet-sync-test", boxSpec{image: s.Box.Image}))
	if b, err := os.ReadFile(marker); err == nil {
		t.Fatalf("global config ran in checkoutPack: %s", b)
	}
}
