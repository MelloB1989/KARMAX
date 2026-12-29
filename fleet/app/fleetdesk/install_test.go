//go:build unix

package fleetdesk

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const installer = "../../../packaging/fleetdesk/install.sh"

// The installer against a folder of made-up release files: what is not as
// checksums.txt says is never installed, and what was there stays.
func TestTheInstaller(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skip("no build for " + runtime.GOARCH)
	}
	t.Parallel()
	file := "fleetdesk_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	const program = "#!/bin/sh\necho new\n"
	var pack bytes.Buffer
	z := gzip.NewWriter(&pack)
	w := tar.NewWriter(z)
	if err := w.WriteHeader(&tar.Header{Name: "fleetdesk", Mode: 0o755, Size: int64(len(program)), Typeflag: tar.TypeReg}); err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(program))
	w.Close()
	z.Close()
	sum := fmt.Sprintf("%x", sha256.Sum256(pack.Bytes()))
	for name, k := range map[string]struct {
		sums string
		says string // "" when it installs
	}{
		"as the release has it": {sum + "  ./" + file + "\n", ""},
		"a plain name":          {strings.Repeat("0", 64) + "  other.tar.gz\n" + sum + "  " + file + "\n", ""},
		"another sum":           {strings.Repeat("0", 64) + "  ./" + file + "\n", "is not what checksums.txt says"},
		"no sum for it":         {sum + "  ./" + file + ".old\n", "does not name"},
		"no checksums.txt":      {"", "could not be fetched"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tmp := t.TempDir()
			from, to := filepath.Join(tmp, "release"), filepath.Join(tmp, "a dir")
			for _, d := range []string{from, to} {
				if err := os.Mkdir(d, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			files := map[string][]byte{filepath.Join(from, file): pack.Bytes(), filepath.Join(to, "fleetdesk"): []byte("old")}
			if k.sums != "" {
				files[filepath.Join(from, "checksums.txt")] = []byte(k.sums)
			}
			for p, b := range files {
				if err := os.WriteFile(p, b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			c := exec.Command("sh", installer)
			c.Env = append(os.Environ(), "HOME="+tmp, "FLEETDESK_BASE=file://"+from, "FLEETDESK_DIR="+to)
			out, err := c.CombinedOutput()
			b, _ := os.ReadFile(filepath.Join(to, "fleetdesk"))
			if k.says == "" {
				fi, serr := os.Stat(filepath.Join(to, "fleetdesk"))
				if err != nil || string(b) != program || serr != nil || fi.Mode().Perm() != 0o755 {
					t.Errorf("%v, installed %q\n%s", err, b, out)
				}
			} else if err == nil || string(b) != "old" || !strings.Contains(string(out), k.says) {
				t.Errorf("%v, there is %q\n%s", err, b, out)
			}
			if left, _ := os.ReadDir(to); len(left) != 1 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}
