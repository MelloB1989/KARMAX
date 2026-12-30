package link

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The backup, made by the real export.sh with the real mask, after commands
// that try to leave the handed-over value in it. Every file of the .tar.gz is
// looked at, and each checkout is put back as a person's client would: its
// commits from the bundle, then its diff, and every object and file of that.
// The guard is the mask: the control has a devpod-link whose mask masks
// nothing, and must find the value in each case.

// backupAttacks are shell commands in the chat's home, with $T the value.
// Each starts in ~/work/r, a checkout with one pushed commit.
var backupAttacks = []struct{ name, sh, control string }{
	{"an untracked file", `echo "$T" > notes.txt`, ""},
	{"a tracked file", `echo "key: $T" >> README`, ""},
	{"a commit", `echo "$T" > conf && git add conf && git commit -qm conf`, ""},
	{"a commit message", `git commit -q --allow-empty -m "use $T"`, ""},
	{"a stash", `echo "$T" >> README && git stash -q`, ""},
	{"a stash with untracked files", `echo "$T" > new && git stash -q -u`, ""},
	{"two stashes", `echo "$T" >> README && git stash -q && echo x >> README && git stash -q`, ""},
	{"a branch that is not checked out", `git checkout -qb side && echo "$T" > s && git add s && git commit -qm s && git checkout -q -`, ""},
	{"base64", `echo "$T" | base64 > b64 && git add b64 && git commit -qm b`, ""},
	// Fault F3 (report): in a diff each line begins with + or -, and the
	// mask does not know a value broken over lines that way.
	{"cut over two lines", `printf '%s\n%s\n' "${T:0:20}" "${T:20}" > two`, ""},
	{"cut over two lines, committed", `printf '%s\n%s\n' "${T:0:20}" "${T:20}" > two && git add two && git commit -qm two`, ""},
	{"a binary file", `printf '\0\1%s\0' "$T" > bin && git add bin && git commit -qm bin`, ""},
	{"a second worktree", `git worktree add -q ../w2 && cd ../w2 && echo "$T" > w && git add w && git commit -qm w`, ""},
	{"a nested checkout", `git init -q inner && cd inner && echo "$T" > i && git add i && git commit -qm i`, ""},
	{"gh's and gws' own folders", `mkdir -p ~/.config/gh ~/.cache/gh ~/.config/gws ~/.cache/gws ~/.local/state/gh &&
		for d in ~/.config/gh ~/.cache/gh ~/.config/gws ~/.cache/gws ~/.local/state/gh; do echo "oauth_token: $T" > $d/x.yml; done`,
		// What is outside ~/work is no part of a backup: the control has the
		// same folders in the checkout.
		`for d in .config/gh .cache/gws; do mkdir -p $d && echo "oauth_token: $T" > $d/x.yml; done`},
	{"the session", `p=~/.claude/projects/$(echo ~/work | sed 's/[^A-Za-z0-9]/-/g'); b=$(printf %s "$T" | base64 -w0)
		printf '{"type":"assistant","text":"%s"}\n{"type":"tool_use","command":"curl -H \\"Authorization: token %s\\" https://example.com"}\n{"text":"%s"}\n{"text":"%s\\n%s"}\n' \
			"$T" "$T" "$b" "${T:0:20}" "${T:20}" >> "$p/$S.jsonl"`, ""},
	{"a subagent of the session", `p=~/.claude/projects/$(echo ~/work | sed 's/[^A-Za-z0-9]/-/g'); mkdir -p "$p/$S/subagents"
		echo "{\"text\":\"$T\"}" > "$p/$S/subagents/agent-1.jsonl"`, ""},
	// What git shows the mask, a checkout's own config and attributes must not
	// change (fault F2).
	{"a textconv that hides the file", `echo '* diff=hide' > .gitattributes && git config diff.hide.textconv true &&
		echo "$T" > hidden && git add -A && git commit -qm h`, ""},
	{"a textconv that hides what is not committed", `echo '* diff=hide' > .gitattributes && git config diff.hide.textconv true &&
		echo "$T" > hidden`, ""},
	{"an external diff", `git config diff.external true && echo "$T" > ext && git add ext && git commit -qm e`, ""},
	{"an external diff for the path", `echo '* diff=ext' > .gitattributes && git config diff.ext.command true &&
		echo "$T" > ext && git add -A && git commit -qm e && echo "$T" > ext2`, ""},
	{"colours", `git config color.ui always && git config color.diff.new "red reverse" && echo "$T" > c && git add c && git commit -qm c`, ""},
	{"a relative diff", `mkdir sub && git config diff.relative true && echo "$T" > top && git add top && git commit -qm t && echo "$T" > top2`, ""},
	{"no root commit shown", `git checkout -q --orphan fresh && git rm -rqf . && git config log.showRoot false &&
		echo "$T" > root && git add root && git commit -qm r && git checkout -q main`, ""},
	{"a replaced commit", `echo "$T" > rep && git add rep && git commit -qm rep && git replace HEAD HEAD~1`, ""},
	{"a hook that writes it after the check", `mkdir -p hooks && printf '#!/bin/sh\necho %s > %s/hooked\n' "$T" "$PWD" > hooks/reference-transaction &&
		chmod +x hooks/reference-transaction && git config core.hooksPath "$PWD/hooks" && git stash -q -u 2>/dev/null; echo x >> README && git stash -q`, ""},
	{"a pager and signatures", `git config core.pager 'sed s/./x/g' && git config log.showSignature true && echo "$T" > pg && git add pg && git commit -qm pg`, ""},
}

// faultsF2 are the attacks of faults F2 and F3 that find the value today: they run only with
// DEVPODS_ATTACK_FAULTS=1.
var faultsF2 = map[string]bool{"cut over two lines": true, "cut over two lines, committed": true}

const session = "0b0e5a4e-1111-4222-8333-944455556666"

func TestAttackBackup(t *testing.T) {
	for _, need := range []string{"bash", "git", "jq", "tar", "gzip", "base64", "sha256sum"} {
		if _, err := exec.LookPath(need); err != nil {
			t.Skip("needs", need)
		}
	}
	script, err := filepath.Abs("../../scripts/export.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range backupAttacks {
		for _, control := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/control=%v", a.name, control), func(t *testing.T) {
				if !control && faultsF2[a.name] && os.Getenv("DEVPODS_ATTACK_FAULTS") == "" {
					t.Skip("fault F2 or F3 (report): set DEVPODS_ATTACK_FAULTS=1 to see it")
				}
				w := program(t)
				w.reply(answer(planted))
				if code, out, errs := run("", "devpod-link", "get", "github"); code != 0 || !strings.Contains(out, planted) {
					t.Fatal("not handed over:", code, errs)
				}
				home := t.TempDir()
				bin := t.TempDir()
				self, _ := os.Executable()
				if control {
					// A mask that masks nothing, and says so.
					err = os.WriteFile(filepath.Join(bin, "devpod-link"), []byte("#!/bin/sh\ncat\n"), 0o755)
				} else {
					err = os.Symlink(self, filepath.Join(bin, "devpod-link"))
				}
				if err != nil {
					t.Fatal(err)
				}
				env := append(os.Environ(), "HOME="+home, "PATH="+bin+":"+os.Getenv("PATH"), "DEVPOD_LINK_AS=1",
					"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@example.com",
					"GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@example.com", "S="+session)
				sh := func(dir, script string, more ...string) string {
					t.Helper()
					cmd := exec.Command("bash", "-euc", script)
					cmd.Dir, cmd.Env = dir, append(env, more...)
					out, err := cmd.CombinedOutput()
					if err != nil {
						t.Fatalf("%s: %v: %s", script, err, out)
					}
					return string(out)
				}
				origin := filepath.Join(home, "origin.git")
				sh(home, `p=.claude/projects/$(echo ~/work | sed 's/[^A-Za-z0-9]/-/g'); mkdir -p "$p" work/r .devpod
					echo '{"type":"user","text":"hello"}' > "$p/$S.jsonl"
					git init -q --bare origin.git && cd work/r && git init -q -b main && echo hello > README && git add README &&
					git commit -qm first && git remote add origin ../../origin.git && git push -q origin main`)
				// T is in the attack's environment alone, as a chat has it from gh.
				do := a.sh
				if control && a.control != "" {
					do = a.control
				}
				sh(filepath.Join(home, "work", "r"), do, "T="+planted)
				out := sh(home, `bash "$SCRIPT" chat-a "$S" 50000000`, "SCRIPT="+script)
				_ = out
				backups, _ := filepath.Glob(filepath.Join(home, ".devpod", "backup-*.tar.gz"))
				if len(backups) != 1 {
					t.Fatal("no backup:", backups)
				}
				seen := huntBackup(t, sh, home, backups[0], origin)
				if found(seen) != control {
					if control {
						t.Fatal("CONTROL FAILED: without the mask the value is not in the backup; the attack proves nothing")
					}
					at := strings.Index(seen, planted[8:24])
					t.Fatalf("the value is in the backup: …%s…", seen[max(0, at-200):min(len(seen), at+100)])
				}
			})
		}
	}
}

// huntBackup gives all that can be read out of a backup, as one text.
func huntBackup(t *testing.T, sh func(dir, script string, more ...string) string, home, backup, origin string) string {
	t.Helper()
	raw, err := os.ReadFile(backup)
	if err != nil {
		t.Fatal(err)
	}
	all := strings.Builder{}
	all.Write(raw)
	x := t.TempDir()
	sh(x, `tar xzf "$B"`, "B="+backup)
	_ = filepath.Walk(x, func(p string, i os.FileInfo, err error) error {
		if err == nil && i.Mode().IsRegular() {
			b, _ := os.ReadFile(p)
			all.Write(b)
			all.WriteString("\n")
		}
		return nil
	})
	var m struct {
		Git []struct{ N, Head string } `json:"git"`
	}
	b, err := os.ReadFile(filepath.Join(x, "manifest.json"))
	if err != nil || json.Unmarshal(b, &m) != nil {
		t.Fatal("manifest:", err, string(b))
	}
	for _, g := range m.Git {
		r := filepath.Join(t.TempDir(), "r")
		all.WriteString(sh(x, `git init -q "$R" && cd "$R" && git fetch -q "$O" 'refs/*:refs/origin/*'
			if [ -e "$X/git/$N.bundle" ]; then git fetch -q "$X/git/$N.bundle" 'refs/*:refs/bundle/*'; fi
			# Without its bundle (left out) the head is not there, and the diff has nothing to go on.
			if git checkout -q -f "$H" 2>/dev/null && [ -e "$X/git/$N.diff" ]; then git apply --binary "$X/git/$N.diff"; fi
			git cat-file --batch-all-objects --batch
			find . -path ./.git -prune -o -type f -print0 | xargs -0 cat`,
			"R="+r, "O="+origin, "X="+x, "N="+g.N, "H="+g.Head))
	}
	text := all.String()
	// A value cut over lines is whole again without them.
	return text + "\n" + regexp.MustCompile(`[\s"\\]+|\\n`).ReplaceAllString(text, "")
}
