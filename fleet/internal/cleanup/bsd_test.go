package cleanup

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// bsdTools puts first on PATH a touch, date and rm that take only what
// macOS's take: no touch -d @N, date -r N not -d, rm -x not GNU's long options.
func bsdTools(t *testing.T) {
	t.Helper()
	real := map[string]string{}
	for _, c := range []string{"touch", "date", "rm"} {
		p, err := exec.LookPath(c)
		if err != nil {
			t.Skip("no " + c)
		}
		real[c] = p
	}
	bin := t.TempDir()
	scripts := map[string]string{
		"touch": `for a; do case $a in -d|--*) echo "touch: illegal option $a" >&2; exit 64 ;; esac; done
exec ` + real["touch"] + ` "$@"`,
		"date": `case "$1 $2" in "-u -r") exec ` + real["date"] + ` -u -d "@$3" "$4" ;; esac
for a; do case $a in -d|--*) echo "date: illegal option $a" >&2; exit 64 ;; esac; done
exec ` + real["date"] + ` "$@"`,
		"rm": `for a; do case $a in --) break ;; --*) echo "rm: illegal option $a" >&2; exit 64 ;; esac; done
n=$#
for a; do
	case $a in -[a-z]*) a=$(printf %s "$a" | tr -d x) ;; esac
	set -- "$@" "$a"
done
shift $n
exec ` + real["rm"] + ` "$@"`,
	}
	for name, body := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestOnAMacFleetdsMachineStaleItemsAreStillDeleted(t *testing.T) {
	// Not parallel: bsdTools puts its tar on PATH with t.Setenv.
	tr := newTree(t)
	bsdTools(t)
	dir := tr.code + "/.worktrees/agent-05"
	tr.file(dir+"/jdk/bin/java", "a toolchain an agent unpacked")
	tr.file(dir+"/fresh/notes", "read since the cutoff")
	tr.read(dir + "/fresh/notes")

	items, err := Parse(tr.local(Dirs(tr.cut, false, dir)))
	if err != nil {
		t.Fatal(err)
	}
	if it, ok := find(items, dir+"/jdk"); !ok || it.Action != "deleted" || exists(dir+"/jdk") {
		t.Errorf("jdk: %+v, want deleted", it)
	}
	if !exists(dir + "/fresh/notes") {
		t.Error("an item in use was deleted")
	}
}
