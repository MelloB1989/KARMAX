package daemon

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// shippedFrom is what a job's code was: a commit of a repo under code, and whether the files shipped were that
// commit's, neither more nor fewer nor other, but for Held. What is not known is zero.
type shippedFrom struct {
	Repo, Commit string
	Clean        *bool
	Only         bool     // every file shipped is the commit's, though some may be missing
	Held         []string // the commit's files that compute.ship_deny keeps back by their own names
}

// codeExts are the extensions of source code. A key or a settings file held back is no surprise to a job; code is, for a
// test, or what a test needs, may be in it.
var codeExts = strings.Fields(".go .py .pyi .ipynb .js .jsx .mjs .cjs .ts .tsx .mts .cts .vue .svelte .sh .bash .zsh .fish .ps1 .bat .cmd" +
	" .rb .rs .java .kt .kts .groovy .gradle .scala .clj .c .h .cc .cpp .cxx .hh .hpp .m .mm .cs .fs .vb .php .swift .dart .lua .pl .pm" +
	" .ex .exs .erl .hs .ml .r .jl .zig .nix .tf .sql .proto .graphql .feature")

// isCode reports whether a file is source code by its extension.
func isCode(name string) bool { return slices.Contains(codeExts, strings.ToLower(path.Ext(name))) }

var commitID = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// worktreeOf is the repo under code an agent's worktree belongs to, and the commit it is on, as git there says;
// "" when it is none.
func (f *Fleet) worktreeOf(ctx context.Context, agent, dir string) (repo, commit string) {
	if f.cfg.Code == "" {
		return "", ""
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var out bytes.Buffer
	res, err := f.box(agent).Rsh(ctx, headArgs(dir), nil, &out)
	if err != nil || res.Exit != 0 {
		return "", ""
	}
	git, commit, _ := strings.Cut(strings.TrimSpace(out.String()), "\n")
	name := path.Base(path.Dir(git))
	if git != path.Join(filepath.ToSlash(f.cfg.Code), name, ".git") || !commitID.MatchString(commit) {
		return "", ""
	}
	return name, commit
}

// shippedFrom checks the files in stage, about to be shipped, against the commit the worktree is on. The container only
// names the commit: fleetd reads its tree from the repo itself and hashes the files it ships, so a wrong name is not
// clean. repo is the repo of fleetd's own tree. deny is compute.ship_deny: a file the commit has under a denied
// name is held, and named; held code, or more held than a job's record can name, is not clean. Nor is a file missing
// for any other reason, as a hard link to a denied file, or a submodule, whose files never ship.
func (f *Fleet) shippedFrom(ctx context.Context, agent, dir, repo, stage string, deny []string) shippedFrom {
	at, commit := dir, ""
	if agent == fleetdAgent {
		out, err := f.git(ctx, dir, "rev-parse", "HEAD")
		if commit = strings.TrimSpace(out); err != nil || repo == "" || !commitID.MatchString(commit) {
			return shippedFrom{}
		}
	} else {
		if repo, commit = f.worktreeOf(ctx, agent, dir); repo == "" {
			return shippedFrom{}
		}
		at = f.repoDir(repo)
	}
	tree, err := f.git(ctx, at, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		f.Log("job of %s: the tree of %s in %s is not read: %v", agent, shortSHA(commit), repo, err)
		return shippedFrom{}
	}
	same, only, held, err := sameTree(ctx, stage, tree, deny)
	if err != nil {
		f.Log("job of %s: its files are not checked against %s: %v", agent, shortSHA(commit), err)
		return shippedFrom{Repo: repo, Commit: commit}
	}
	return shippedFrom{Repo: repo, Commit: commit, Clean: &same, Only: only, Held: held}
}

// sameTree reports whether dir holds exactly the files of tree (git ls-tree -r -z), but for the held, whose
// own names deny lists, and whether it holds only such.
func sameTree(ctx context.Context, dir, tree string, deny []string) (same, only bool, held []string, err error) {
	less := false // the job runs on less than the commit, and Held does not say so, or not enough
	type entry struct{ mode, id string }
	want := map[string]entry{}
	for line := range strings.SplitSeq(tree, "\x00") {
		if line == "" {
			continue
		}
		meta, name, ok := strings.Cut(line, "\t")
		m := strings.Fields(meta)
		if !ok || len(m) != 3 {
			return false, false, nil, fmt.Errorf("git ls-tree said %q", clip(line, 100))
		}
		if m[1] != "blob" { // a submodule
			less = true
		} else {
			less = less || sched.InDepDir(name) // never shipped
			if _, no := shipDenied(name, deny); no {
				held = append(held, name)
				less = less || isCode(name) || len(held) > ledger.MaxHeld
				continue
			}
			want[name] = entry{m[0], m[2]}
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false, false, nil, err
	}
	defer root.Close()
	errOther := errors.New("not the commit's")
	err = fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		w, ok := want[p]
		if !ok {
			return errOther
		}
		delete(want, p)
		mode, id, err := blobOf(root, p, len(w.id))
		if err != nil {
			return err
		}
		if mode != w.mode && !(mode == "100644" && w.mode == "100664") || id != w.id {
			return errOther
		}
		return nil
	})
	if errors.Is(err, errOther) {
		return false, false, held, nil
	}
	return err == nil && len(want) == 0 && !less, err == nil, held, err
}

// blobOf is a file's mode and id as git has them, unfiltered; idLen says which hash the repo uses.
func blobOf(root *os.Root, name string, idLen int) (mode, id string, err error) {
	var h hash.Hash = sha1.New()
	if idLen == 2*sha256.Size {
		h = sha256.New()
	}
	fi, err := root.Lstat(name)
	if err != nil {
		return "", "", err
	}
	if fi.Mode()&fs.ModeSymlink != 0 {
		link, err := root.Readlink(name)
		if err != nil {
			return "", "", err
		}
		fmt.Fprintf(h, "blob %d\x00%s", len(link), link)
		return "120000", hex.EncodeToString(h.Sum(nil)), nil
	}
	file, err := root.Open(name)
	if err != nil {
		return "", "", err
	}
	defer file.Close()
	fmt.Fprintf(h, "blob %d\x00", fi.Size())
	if _, err := io.Copy(h, file); err != nil {
		return "", "", err
	}
	mode = "100644"
	if fi.Mode()&0o100 != 0 {
		mode = "100755"
	}
	return mode, hex.EncodeToString(h.Sum(nil)), nil
}
