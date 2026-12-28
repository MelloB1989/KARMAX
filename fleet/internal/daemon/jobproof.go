package daemon

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"crypto/rand"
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
	"strconv"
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
	out, err := sameTree(ctx, stage, tree, deny, blobsIn(at))
	if err != nil {
		f.Log("job of %s: its files are not checked against %s: %v", agent, shortSHA(commit), err)
		return shippedFrom{Repo: repo, Commit: commit}
	}
	out.Repo, out.Commit = repo, commit
	return out
}

// sameTree reports whether dir holds exactly the files of tree (git ls-tree -r -z), but for the held, whose
// own names deny lists, and whether it holds only such. A file is the commit's when it has its bytes, or those git writes
// for them on a checkout; blobs reads the commit's.
func sameTree(ctx context.Context, dir, tree string, deny []string, blobs blobsOf) (shippedFrom, error) {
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
		same, unknown, err = asCheckedOut(ctx, dir, attrs, differ, blobs)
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

// maxCompared is the size past which a blob is not compared: git converts it in memory.
const maxCompared = 64 << 20

// blobsOf gives each blob of ids, read raw from a repo, to each.
type blobsOf func(ctx context.Context, ids []string, each func(id string, size int64, r io.Reader) error) error

// blobsIn reads from the repo at dir.
func blobsIn(dir string) blobsOf {
	return func(ctx context.Context, ids []string, each func(string, int64, io.Reader) error) error {
		return catFile(ctx, dir, nil, ids, []string{"cat-file", "--batch"}, func(r *bufio.Reader) error {
			for _, id := range ids {
				line, err := r.ReadString('\n')
				if err != nil {
					return err
				}
				m := strings.Fields(line)
				if len(m) != 3 || m[0] != id || m[1] != "blob" {
					return fmt.Errorf("git cat-file said %q", clip(strings.TrimSpace(line), 100))
				}
				size, err := strconv.ParseInt(m[2], 10, 64)
				if err != nil {
					return err
				}
				body := io.LimitReader(r, size)
				if err := each(id, size, body); err != nil {
					return err
				}
				if _, err := io.Copy(io.Discard, body); err != nil {
					return err
				}
				if b, err := r.ReadByte(); err != nil || b != '\n' {
					return errors.New("git cat-file: a blob is not as long as it said")
				}
			}
			return nil
		})
	}
}

// catFile runs git with the lines on its stdin and read on its stdout, and stops it when read is done early.
func catFile(ctx context.Context, dir string, env, lines, args []string, read func(*bufio.Reader) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd, err := safegit.Command(ctx, dir, env, args...)
	if err != nil {
		return err
	}
	var errs bytes.Buffer
	cmd.Stdin, cmd.Stderr = strings.NewReader(strings.Join(lines, "\n")+"\n"), &errs
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if err := read(bufio.NewReader(out)); err != nil {
		cancel()
		_ = cmd.Wait()
		if s := strings.TrimSpace(errs.String()); s != "" && !errors.Is(err, errNotWritten) {
			return fmt.Errorf("%w: %s", err, clip(s, 300))
		}
		return err
	}
	return cmd.Wait()
}

var errNotWritten = errors.New("not what git writes")

// asCheckedOut reports whether the files of dir in differ are, byte for byte, what git writes on a checkout of the ids
// there, by the attributes text, eol, ident and working-tree-encoding. That git would store them as those ids is not
// enough: a script with other line ends does something else. git runs in a repo of fleetd's own made for it, with the
// blobs and with links to attrs, dir's .gitattributes: no config of the worktree's repo counts, and no filter program
// is known. A file with a filter attribute is not compared: unknown names the first and says why.
func asCheckedOut(ctx context.Context, dir string, attrs []string, differ map[string]string, blobs blobsOf) (same bool, unknown string, err error) {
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
	for _, n := range attrs {
		to := filepath.Join(tmp, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(to), 0o700); err != nil {
			return false, "", err
		}
		if err := os.Link(filepath.Join(dir, filepath.FromSlash(n)), to); err != nil {
			return false, "", err
		}
	}
	env, noAttrs := []string{"GIT_ATTR_NOSYSTEM=1"}, []string{"-c", "core.attributesFile=/dev/null"}
	cmd, err := safegit.Command(ctx, tmp, env, append(noAttrs, "check-attr", "-z", "--stdin", "filter", "ident", "working-tree-encoding", "text", "crlf", "eol")...)
	if err != nil {
		return false, "", err
	}
	cmd.Stdin = strings.NewReader(strings.Join(names, "\x00") + "\x00")
	said, err := cmd.Output()
	if err != nil {
		return false, "", fmt.Errorf("git check-attr: %w", err)
	}
	attr := map[string]map[string]string{}
	for f := range slices.Chunk(strings.Split(strings.TrimSuffix(string(said), "\x00"), "\x00"), 3) {
		if len(f) != 3 {
			return false, "", errors.New("git check-attr said less than was asked")
		}
		if attr[f[0]] == nil {
			attr[f[0]] = map[string]string{}
		}
		if f[2] != "unspecified" && f[2] != "unset" {
			attr[f[0]][f[1]] = f[2]
		}
	}
	var ask, not []string
	for _, n := range names {
		a, why := attr[n], ""
		switch enc := a["working-tree-encoding"]; {
		case len(a) == 0: // git writes it as it is
			return false, "", nil
		case a["filter"] != "":
			why = "git's filter " + a["filter"] + " writes it (.gitattributes), and fleetd runs no filter"
		case enc != "" && !strings.HasPrefix(strings.ToUpper(enc), "UTF-"): // the C library's converters for these are not for untrusted files
			why = "its working-tree-encoding is " + enc + " (.gitattributes), and fleetd reads only UTF ones"
		case strings.HasPrefix(n, " ") || strings.ContainsFunc(n, unicode.IsControl):
			why = "git changes it on checkout, and its name cannot be given to git"
		}
		if why != "" {
			not = append(not, clip(n, 200)+": "+clip(why, 200))
			continue
		}
		ask = append(ask, n)
	}
	if len(ask) > 0 {
		ids := make([]string, 0, len(ask))
		for _, n := range ask {
			ids = append(ids, differ[n])
		}
		slices.Sort(ids)
		big := map[string]bool{}
		if err := blobs(ctx, slices.Compact(ids), func(id string, size int64, r io.Reader) error {
			if big[id] = size > maxCompared; big[id] {
				return nil
			}
			return putBlob(filepath.Join(tmp, ".git", "objects"), id, size, r)
		}); err != nil {
			return false, "", err
		}
		ask = slices.DeleteFunc(ask, func(n string) bool {
			if big[differ[n]] {
				not = append(not, clip(n, 200)+": git changes it on checkout, and it is too large to compare")
			}
			return big[differ[n]]
		})
	}
	if len(ask) > 0 {
		if same, err := written(ctx, tmp, dir, env, noAttrs, ask, differ); !same || err != nil {
			return false, "", err
		}
	}
	if len(not) > 1 {
		not[0] += fmt.Sprintf(" (and %d more such files)", len(not)-1)
	}
	return true, strings.Join(not[:min(len(not), 1)], ""), nil
}

// putBlob writes a loose object, and fails when it is not the one id names.
func putBlob(objects, id string, size int64, r io.Reader) error {
	var h hash.Hash = sha1.New()
	if len(id) == 2*sha256.Size {
		h = sha256.New()
	}
	if err := os.MkdirAll(filepath.Join(objects, id[:2]), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(objects, id[:2], id[2:]), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	z := zlib.NewWriter(f)
	w := io.MultiWriter(z, h)
	fmt.Fprintf(w, "blob %d\x00", size)
	if _, err := io.Copy(w, r); err != nil {
		return err
	}
	if err := z.Close(); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != id {
		return fmt.Errorf("blob %s is not what its name says", shortSHA(id))
	}
	return f.Close()
}

// written reports whether git, in repo, writes each of names from its id as it is in dir. git's answer gives the size
// before the conversion, so it is read by the length of the file; what divides two files is a text no blob can know.
func written(ctx context.Context, repo, dir string, env, conf, names []string, ids map[string]string) (bool, error) {
	mark := rand.Text()
	lines := make([]string, 0, len(names))
	for _, n := range names {
		lines = append(lines, ids[n]+" "+n)
	}
	err := catFile(ctx, repo, env, lines, slices.Concat(conf, []string{"cat-file", "--filters", "--batch=" + mark}), func(r *bufio.Reader) error {
		for _, n := range names {
			line, err := r.ReadString('\n')
			if err != nil {
				return err
			}
			if line != mark+"\n" {
				return errNotWritten // the file before it goes on
			}
			f, err := os.Open(filepath.Join(dir, filepath.FromSlash(n)))
			if err != nil {
				return err
			}
			same, err := startsWith(r, f)
			f.Close()
			if err != nil {
				return err
			}
			if b, err := r.ReadByte(); !same || err != nil || b != '\n' {
				return errNotWritten
			}
		}
		if _, err := r.ReadByte(); err != io.EOF {
			return errNotWritten
		}
		return nil
	})
	if errors.Is(err, errNotWritten) {
		return false, nil
	}
	return err == nil, err
}

// startsWith reads as much of r as f holds, and reports whether it is the same.
func startsWith(r, f io.Reader) (bool, error) {
	a, b := make([]byte, 32<<10), make([]byte, 32<<10)
	for {
		n, err := io.ReadFull(f, a)
		if n > 0 {
			if _, rerr := io.ReadFull(r, b[:n]); rerr != nil || !bytes.Equal(a[:n], b[:n]) {
				return false, nil
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return true, nil
		}
		if err != nil {
			return false, err
		}
	}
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
