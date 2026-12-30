package link

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Work that could not be put back goes into the next backup also when the
// checkout that it builds on is not there, which is the usual reason that it
// was not put back. The mask reads the bundle by itself: it has no deltas, even
// of a large pushed file that changed little. One with a value stays out.
func TestBackupHasWhatWasKeptWithoutItsCheckout(t *testing.T) {
	for _, need := range []string{"bash", "git", "jq", "tar", "gzip", "sha256sum"} {
		if _, err := exec.LookPath(need); err != nil {
			t.Skip("needs", need)
		}
	}
	script, err := filepath.Abs("../../scripts/export.sh")
	if err != nil {
		t.Fatal(err)
	}
	w := program(t)
	w.reply(answer(planted))
	if code, out, errs := run("", "devpod-link", "get", "github"); code != 0 || !strings.Contains(out, planted) {
		t.Fatal("not handed over:", code, errs)
	}
	home, bin := t.TempDir(), t.TempDir()
	self, _ := os.Executable()
	if err := os.Symlink(self, filepath.Join(bin, "devpod-link")); err != nil {
		t.Fatal(err)
	}
	sh := func(do string) string {
		t.Helper()
		cmd := exec.Command("bash", "-euc", do)
		cmd.Dir = home
		cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+bin+":"+os.Getenv("PATH"), "DEVPOD_LINK_AS=1", "T="+planted, "S="+session, "SCRIPT="+script,
			"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com",
			"GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v: %s", do, err, out)
		}
		return string(out)
	}
	export := `bash "$SCRIPT" chat-a "$S" 50000000 > /dev/null; rm -rf x; mkdir x; tar xzf .devpod/backup-*.tar.gz -C x; `
	sh(`p=.claude/projects/$(echo ~/work | sed 's/[^A-Za-z0-9]/-/g'); mkdir -p "$p" work/r .devpod/kept
		echo '{"type":"user","text":"hello"}' > "$p/$S.jsonl"
		git init -q --bare -b main origin.git; cd work/r; git init -q -b main; seq 100000 > large; git add large; git commit -qm first
		git remote add origin ../../origin.git; git push -q origin main; git gc -q
		echo more >> large; git commit -qam second; git gc -q`)
	// As import.sh leaves it when the clone fails: the bundle, its entry, and no checkout.
	keep := `mkdir -p work/restore; cp x/git/1.bundle .devpod/kept/; cp x/git/1.bundle work/restore/; jq -c '.git[0]' x/manifest.json > .devpod/kept/1.entry; rm -rf work/r; `
	got := sh(export + keep + export + `ls x/git; jq -c .left_out x/manifest.json; git clone -q origin.git back; cd back; git fetch -q ../x/git/1.bundle HEAD; git show FETCH_HEAD:large | tail -n 1`)
	if got != "1.bundle\n[]\nmore\n" {
		t.Errorf("without its checkout: %q", got)
	}
	got = sh(`rm -rf work/restore .devpod/kept/*; git clone -q origin.git work/r; cd work/r; git config pack.window 0; echo "$T" > f; git add f; git commit -qm f
		git bundle create -q ~/x/git/1.bundle HEAD --not --remotes; cd; ` + keep + export + `ls x/git; jq -r '.left_out[].why' x/manifest.json`)
	if want := "its bundle from the last backup has a value in it that was handed over\n"; got != want {
		t.Errorf("with a value: %q", got)
	}
}
