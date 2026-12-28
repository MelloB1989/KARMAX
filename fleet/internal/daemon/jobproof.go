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
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// shippedFrom is what a job's code was: a commit of a repo under code, and whether the files shipped were that
// commit's, neither more nor fewer nor other, but for Held. What is not known is zero.
type shippedFrom struct {
	Repo, Commit string
	Clean        *bool
	Only         bool     // every file shipped is the commit's, though some may be missing
	Held         []string // the commit's files that compute.ship_deny keeps back by their own names
	// Why Clean is not known: "FILE: why" for one that could not be compared, or that the host did not get just the files sent.
	NotCompared string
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
	out, err := sameTree(ctx, stage, tree, deny)
	if err != nil {
		f.Log("job of %s: its files are not checked against %s: %v", agent, shortSHA(commit), err)
		return shippedFrom{Repo: repo, Commit: commit}
	}
	out.Repo, out.Commit = repo, commit
	return out
}

// sameTree reports whether dir holds exactly the files of tree (git ls-tree -r -z), but for the held, whose
// own names deny lists, and whether it holds only such. A file counts as the commit's when git would commit it as such.
func sameTree(ctx context.Context, dir, tree string, deny []string) (shippedFrom, error) {
	var held []string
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
			return shippedFrom{}, fmt.Errorf("git ls-tree said %q", clip(line, 100))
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
		return shippedFrom{}, err
	}
	defer root.Close()
	var attrs []string            // the .gitattributes files
	differ := map[string]string{} // the files whose bytes are not the commit's, and the ids there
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
		if mode != w.mode && !(mode == "100644" && w.mode == "100664") || id != w.id && mode == "120000" {
			return errOther
		}
		if id != w.id {
			differ[p] = w.id
		}
		if path.Base(p) == ".gitattributes" && mode != "120000" {
			attrs = append(attrs, p)
		}
		return nil
	})
	same, unknown := true, ""
	if err == nil && len(differ) > 0 {
		same, unknown, err = sameToGit(ctx, dir, attrs, differ)
	}
	if err != nil && !errors.Is(err, errOther) {
		return shippedFrom{}, err
	}
	only := err == nil && same && unknown == ""
	clean := only && len(want) == 0 && !less
	out := shippedFrom{Clean: &clean, Only: only, Held: held}
	if err == nil && same && unknown != "" && len(want) == 0 && !less {
		out.Clean, out.NotCompared = nil, unknown
	}
	return out, nil
}

// anyIdent is what git takes for an expanded $Id$, and gitIdent what it writes for one. Other text there would be the
// commit's to git, and yet not the commit's.
var (
	anyIdent = regexp.MustCompile(`\$Id:[^\n$]*\$`)
	gitIdent = regexp.MustCompile(`^\$Id: ([0-9a-f]{40}|[0-9a-f]{64}) \$$`)
)

// sameToGit reports whether git, on adding the files of dir in differ, would get the ids there: it undoes what the
// attributes eol, text, ident and working-tree-encoding did on checkout. git runs in a repo of fleetd's own made for it,
// with links to the files and to attrs, dir's .gitattributes: no config of the worktree's repo counts, and no filter
// program is known. A file with a filter attribute is not compared: unknown names the first and says why.
func sameToGit(ctx context.Context, dir string, attrs []string, differ map[string]string) (same bool, unknown string, err error) {
	tmp := dir + ".compare"
	if err := os.RemoveAll(tmp); err != nil {
		return false, "", err
	}
	defer os.RemoveAll(tmp)
	for _, d := range []string{"objects", "refs"} {
		if err := os.MkdirAll(filepath.Join(tmp, ".git", d), 0o700); err != nil {
			return false, "", err
		}
	}
	names := slices.Sorted(maps.Keys(differ))
	conf := "[core]\n\trepositoryformatversion = 0\n\tbare = false\n"
	if len(differ[names[0]]) == 2*sha256.Size {
		conf = "[core]\n\trepositoryformatversion = 1\n\tbare = false\n[extensions]\n\tobjectformat = sha256\n"
	}
	for name, text := range map[string]string{"HEAD": "ref: refs/heads/main\n", "config": conf} {
		if err := os.WriteFile(filepath.Join(tmp, ".git", name), []byte(text), 0o600); err != nil {
			return false, "", err
		}
	}
	for _, n := range slices.Concat(names, attrs) {
		to := filepath.Join(tmp, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return false, "", err
		}
		if err := os.Link(filepath.Join(dir, filepath.FromSlash(n)), to); err != nil && !errors.Is(err, fs.ErrExist) {
			return false, "", err
		}
	}
	run := func(in []string, end string, args ...string) (string, error) {
		cmd, err := safegit.Command(ctx, tmp, []string{"GIT_ATTR_NOSYSTEM=1"}, append([]string{"-c", "core.attributesFile=/dev/null"}, args...)...)
		if err != nil {
			return "", err
		}
		var out, errs bytes.Buffer
		cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(strings.Join(in, end)+end), &out, &errs
		if err := cmd.Run(); err != nil {
			return "", fmt.Errorf("git %s: %w: %s", args[0], err, clip(strings.TrimSpace(errs.String()), 300))
		}
		return out.String(), nil
	}
	said, err := run(names, "\x00", "check-attr", "-z", "--stdin", "filter", "ident", "working-tree-encoding")
	if err != nil {
		return false, "", err
	}
	attr := map[[2]string]string{}
	for f := range slices.Chunk(strings.Split(strings.TrimSuffix(said, "\x00"), "\x00"), 3) {
		if len(f) != 3 {
			return false, "", errors.New("git check-attr said less than was asked")
		}
		if f[2] != "unspecified" && f[2] != "unset" {
			attr[[2]string{f[0], f[1]}] = f[2]
		}
	}
	var ask, not []string
	for _, n := range names {
		why := ""
		filter, ident, enc := attr[[2]string{n, "filter"}], attr[[2]string{n, "ident"}] != "", attr[[2]string{n, "working-tree-encoding"}]
		switch {
		case filter != "":
			why = "git's filter " + filter + " writes it (.gitattributes), and fleetd runs no filter"
		case enc != "" && !strings.HasPrefix(strings.ToUpper(enc), "UTF-"): // the C library's converters for these are not for untrusted files
			why = "its working-tree-encoding is " + enc + " (.gitattributes), and fleetd reads only UTF ones"
		case ident && enc != "":
			why = "it has both ident and working-tree-encoding (.gitattributes)"
		case strings.HasPrefix(n, `"`) || strings.ContainsFunc(n, unicode.IsControl):
			why = "git changes it on checkout, and its name cannot be given to git"
		case ident:
			b, err := os.ReadFile(filepath.Join(tmp, filepath.FromSlash(n)))
			if err != nil {
				return false, "", err
			}
			for _, id := range anyIdent.FindAll(b, -1) {
				if !gitIdent.Match(id) {
					return false, "", nil
				}
			}
		}
		if why != "" {
			not = append(not, clip(n, 200)+": "+clip(why, 200))
			continue
		}
		ask = append(ask, n)
	}
	if len(ask) > 0 {
		said, err := run(ask, "\n", "hash-object", "--stdin-paths")
		if err != nil {
			return false, "", err
		}
		ids := strings.Fields(said)
		if len(ids) != len(ask) {
			return false, "", errors.New("git hash-object said less than was asked")
		}
		for i, n := range ask {
			if ids[i] != differ[n] {
				return false, "", nil
			}
		}
	}
	if len(not) > 1 {
		not[0] += fmt.Sprintf(" (and %d more such files)", len(not)-1)
	}
	return true, strings.Join(not[:min(len(not), 1)], ""), nil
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
