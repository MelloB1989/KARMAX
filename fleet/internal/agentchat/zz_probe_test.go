package agentchat

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A repo with a folder named .fleet-commit must still be laid out.
func TestProbeAFolderNamedLikeTheCommitFile(t *testing.T) {
	r := newRepos(t)
	r.Archive = func(_ context.Context, _ string, w io.Writer) (Commit, error) {
		for _, n := range []string{commitFile + "/config", "main.go"} {
			if err := oneFile(w, n, "x"); err != nil {
				return Commit{}, err
			}
		}
		return Commit{SHA: testSHA}, nil
	}
	var b bytes.Buffer
	if _, err := r.checkout(t.Context(), "web", nil, &b); err != nil {
		t.Fatal(err)
	}
	d := t.TempDir()
	c := exec.Command("tar", "-xi", "--no-same-owner", "--no-same-permissions", "-C", d) // as layScript and host.go do
	c.Stdin = &b
	out, err := c.CombinedOutput()
	got, _ := os.ReadFile(filepath.Join(d, "cwd/web", commitFile))
	if err != nil || !strings.Contains(string(got), "0123456789ab") {
		t.Errorf("unpacking: %v: %s; the commit file: %q", err, out, got)
	}
}
