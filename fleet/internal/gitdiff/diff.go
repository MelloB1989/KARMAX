package gitdiff

import (
	"bytes"
	"context"
	"strconv"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// DefaultMaxBytes caps a diff's text; past it the diff is Truncated.
const DefaultMaxBytes = 2 << 20

// WorkTreeRef is the Head of a diff of a worktree's uncommitted changes.
const WorkTreeRef = "worktree"

// Options shape a diff; the zero value is git's 3 lines of context, every
// path, and DefaultMaxBytes.
type Options struct {
	Context  int      // lines around each change; 0 is git's default of 3
	Paths    []string // limit the diff to these paths
	MaxBytes int      // cap on the diff's text; 0 is DefaultMaxBytes
}

// Diff is head's change against its merge-base with base.
func Diff(ctx context.Context, repoDir, base, head string, opts Options) (*fleetapi.Diff, error) {
	b, h, err := commitIDs(ctx, repoDir, base, head)
	if err != nil {
		return nil, err
	}
	mb, err := run(ctx, repoDir, nil, "merge-base", "--end-of-options", b, h)
	if err != nil {
		return nil, err
	}
	d, err := diffTrees(ctx, repoDir, nil, mb, h, opts)
	if err != nil {
		return nil, err
	}
	d.Base, d.Head, d.MergeBase = base, head, mb
	return d, nil
}

// WorkTree is the diff of dir's uncommitted changes against HEAD: staged,
// unstaged and untracked (but ignored) files. Neither the index nor the
// worktree is changed.
func WorkTree(ctx context.Context, dir string, opts Options) (*fleetapi.Diff, error) {
	tree, head, s, err := worktreeTree(ctx, dir)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	from := head
	if from == "" {
		if from, err = emptyTree(ctx, dir); err != nil {
			return nil, err
		}
	}
	d, err := diffTrees(ctx, dir, s.Env(), from, tree, opts)
	if err != nil {
		return nil, err
	}
	d.Base, d.Head, d.MergeBase = "HEAD", WorkTreeRef, head
	return d, nil
}

// diffTrees is the parsed diff between two tree-ish, cut at its cap on a
// file boundary; env is a scratch's, when one holds them.
func diffTrees(ctx context.Context, dir string, env []string, from, to string, opts Options) (*fleetapi.Diff, error) {
	args := []string{"diff", "--no-color", "--no-ext-diff", "--no-textconv", "--find-renames",
		"--src-prefix=a/", "--dst-prefix=b/"}
	if opts.Context > 0 {
		args = append(args, "-U"+strconv.Itoa(opts.Context))
	}
	args = append(args, "--end-of-options", from, to, "--")
	args = append(args, opts.Paths...)
	max := opts.MaxBytes
	if max <= 0 {
		max = DefaultMaxBytes
	}
	out, cut, err := runCapped(ctx, dir, env, max, args...)
	if err != nil {
		return nil, err
	}
	if cut {
		if i := bytes.LastIndex(out, []byte("\ndiff --git ")); i > 0 {
			out = out[:i+1]
		} else if i := bytes.LastIndexByte(out, '\n'); i >= 0 {
			out = out[:i+1]
		}
	}
	return &fleetapi.Diff{Files: Parse(string(out)), Truncated: cut}, nil
}

// worktreeTree writes dir's worktree as it is (untracked files too) as a
// tree, through a scratch copy of the index: the tree, HEAD ("" when
// unborn), and the scratch that holds the tree, for the caller to close.
func worktreeTree(ctx context.Context, dir string) (tree, head string, s *safegit.Scratch, err error) {
	head, _ = run(ctx, dir, nil, "rev-parse", "--verify", "-q", "HEAD^{commit}")
	if s, err = safegit.NewScratch(ctx, dir); err != nil {
		return "", "", nil, err
	}
	if _, err = run(ctx, dir, s.Env(), "add", "-A"); err == nil {
		tree, err = run(ctx, dir, s.Env(), "write-tree")
	}
	if err != nil {
		s.Close()
		return "", "", nil, err
	}
	return tree, head, s, nil
}

// commitIDs is the commit ids of base and head, each read only as a
// revision, never as an option.
func commitIDs(ctx context.Context, dir, base, head string) (string, string, error) {
	b, err := run(ctx, dir, nil, "rev-parse", "--verify", "--end-of-options", base+"^{commit}")
	if err != nil {
		return "", "", err
	}
	h, err := run(ctx, dir, nil, "rev-parse", "--verify", "--end-of-options", head+"^{commit}")
	return b, h, err
}

// emptyTree is the id of the empty tree in dir's object format.
func emptyTree(ctx context.Context, dir string) (string, error) {
	return run(ctx, dir, nil, "hash-object", "-t", "tree", "/dev/null")
}
