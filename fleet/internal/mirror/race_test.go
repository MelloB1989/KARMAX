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

// wrapGit puts a git on PATH that runs plant (sh, with $W the checkout) once,
// at the first fetch into the checkout, then the real git.
func wrapGit(t *testing.T, work, plant string, env ...string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "bin")
	_ = os.MkdirAll(bin, 0o755)
	wrapper := `#!/bin/sh
case " $* " in
*" --git-dir=$FLEETTEST_W/.git fetch "*)
  if [ ! -e "$FLEETTEST_FLAG" ]; then : > "$FLEETTEST_FLAG"; W=$FLEETTEST_W; GIT=$FLEETTEST_GIT; ` + plant + `
  fi ;;
esac
exec "$FLEETTEST_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FLEETTEST_W", work)
	t.Setenv("FLEETTEST_GIT", real)
	t.Setenv("FLEETTEST_FLAG", filepath.Join(t.TempDir(), "planted"))
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		t.Setenv(k, v)
	}
}

// An agent that plants a filter, or swaps its checkout for a symlink, while
// fleetd syncs (after anything it could have listed) never gets a program
// run on the host, nor its working tree touched there.
func TestPlantedMidSyncNeverRuns(t *testing.T) {
	for _, tc := range []struct{ name, plant string }{
		{"filter after listing", `for k in smudge clean process; do "$GIT" --git-dir="$W/.git" config filter.evil.$k "$FLEETTEST_EVIL"; done
  "$GIT" --git-dir="$W/.git" config filter.evil.required true`},
		{"checkout swapped for a symlink", `mv "$W" "$W.real" && ln -s "$FLEETTEST_OTHER" "$W"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, canon, hostCode := fixture(t)
			ctx := context.Background()
			res, err := s.Out(ctx, "proj")
			if err != nil {
				t.Fatal(err)
			}
			inContainer(t, res)
			work := filepath.Join(hostCode, "proj")
			marker := filepath.Join(t.TempDir(), "marker")
			evil := filepath.Join(t.TempDir(), "evil")
			if err := os.WriteFile(evil, []byte("#!/bin/sh\necho \"$0 $*\" >> "+marker+"\ncat\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			other := t.TempDir()
			if err := os.WriteFile(filepath.Join(other, "keep"), []byte("keep"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(canon, ".gitattributes"), []byte("* filter=evil\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			gitIn(t, canon, "add", ".gitattributes")
			commit(t, canon, "b")
			wrapGit(t, work, tc.plant, "FLEETTEST_EVIL="+evil, "FLEETTEST_OTHER="+other)
			_, _ = s.Out(ctx, "proj")
			_, _ = s.Back(ctx, "proj")
			if _, err := os.Stat(os.Getenv("FLEETTEST_FLAG")); err != nil {
				t.Fatal("the plant never ran: the wrapper did not see the fetch")
			}
			if b, err := os.ReadFile(marker); err == nil {
				t.Fatalf("planted filter ran on the host: %s", b)
			}
			for _, w := range []string{work, work + ".real"} {
				if _, err := os.Stat(filepath.Join(w, ".gitattributes")); err == nil {
					t.Errorf("fleetd wrote %s's working tree", w)
				}
			}
			if ents, _ := os.ReadDir(other); len(ents) != 1 {
				t.Errorf("fleetd wrote through the symlink: %v", ents)
			}
		})
	}
}

// A checkout whose config defines hooks (newer git runs hook.<name>.command)
// is not synced, and the sync says why.
func TestCheckoutConfigHooksRefused(t *testing.T) {
	s, canon, hostCode := fixture(t)
	ctx := context.Background()
	res, err := s.Out(ctx, "proj")
	if err != nil {
		t.Fatal(err)
	}
	inContainer(t, res)
	work := filepath.Join(hostCode, "proj")
	gitIn(t, work, "config", "hook.evil.command", "touch /nonexistent")
	gitIn(t, work, "config", "hook.evil.event", "reference-transaction")
	a := gitIn(t, work, "rev-parse", "origin/main")
	commit(t, canon, "b")
	if res, err = s.Out(ctx, "proj"); err != nil {
		t.Fatal(err)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "hook.evil.command") || res.FastForward != "" {
		t.Errorf("notes = %q, ff %q", res.Notes, res.FastForward)
	}
	if got := gitIn(t, work, "rev-parse", "origin/main"); got != a {
		t.Errorf("fetched into a checkout with config hooks: %s", got)
	}
}

// In production a mirror_dir under a sticky, world-writable dir such as /tmp
// is refused: only tests let it through.
func TestStickyParentRefused(t *testing.T) {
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

// upload-pack in the checkout reads neither the agents' user's global config
// nor the system's, where uploadpack.packObjectsHook would run.
func TestCheckoutPackIgnoresGlobalConfig(t *testing.T) {
	s, canon, hostCode := fixture(t)
	res, err := s.Out(context.Background(), "proj")
	if err != nil {
		t.Fatal(err)
	}
	inContainer(t, res)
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
	fetch(s.checkoutPack())
	if b, err := os.ReadFile(marker); err == nil {
		t.Fatalf("global config ran in checkoutPack: %s", b)
	}
}
