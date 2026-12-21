package gitdiff

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// SnapPrefix is where Snapshot's refs live: SnapPrefix<task>/<n>.
const SnapPrefix = "refs/fleet/snap/"

// snapTries bounds how many taken refs Snapshot steps over.
const snapTries = 100

// The author of the commits Snapshot makes.
const (
	snapName  = "fleet"
	snapEmail = "fleet@example.invalid"
)

// Snapshot records dir's worktree as it is, untracked files too, as a
// commit on HEAD stored at ref (SnapPrefix<task>/<n>), touching neither
// the index nor the worktree. The ref is only ever created: when it is
// taken, <n+1>, <n+2>… are tried. It returns the commit and the ref it
// wrote, both "" when there is nothing to record: the worktree is HEAD's,
// or the newest snapshot beside ref's.
func Snapshot(ctx context.Context, dir, ref string) (sha, at string, err error) {
	dirRef, n, err := snapRef(ctx, dir, ref)
	if err != nil {
		return "", "", err
	}
	tree, head, s, err := worktreeTree(ctx, dir)
	if err != nil {
		return "", "", err
	}
	defer s.Close()
	if head != "" {
		if ht, err := run(ctx, dir, nil, "rev-parse", "--verify", "--end-of-options", head+"^{tree}"); err == nil && ht == tree {
			return "", "", nil
		}
	}
	last, err := run(ctx, dir, nil, "for-each-ref", "--count=1", "--format=%(tree)",
		"--sort=-v:refname", "--sort=-committerdate", "--end-of-options", dirRef)
	if err != nil {
		return "", "", err
	}
	if last == tree {
		return "", "", nil
	}
	from := head
	if from == "" {
		if from, err = emptyTree(ctx, dir); err != nil {
			return "", "", err
		}
	}
	msg := "snapshot"
	if st, err := run(ctx, dir, s.Env(), "diff", "--shortstat", "--end-of-options", from, tree); err == nil && strings.TrimSpace(st) != "" {
		msg += ":" + strings.TrimRight(st, " ")
	}
	args := []string{"commit-tree", "--no-gpg-sign", tree, "-m", msg}
	if head != "" {
		args = append(args, "-p", head)
	}
	env := append(s.Env(), "GIT_AUTHOR_NAME="+snapName, "GIT_AUTHOR_EMAIL="+snapEmail,
		"GIT_COMMITTER_NAME="+snapName, "GIT_COMMITTER_EMAIL="+snapEmail)
	if sha, err = run(ctx, dir, env, args...); err != nil {
		return "", "", err
	}
	if err := s.Keep(ctx); err != nil {
		return "", "", err
	}
	for i := 0; ; i++ {
		at = dirRef + strconv.Itoa(n+i)
		// "" as the old value: create the ref, never move one.
		_, err := run(ctx, dir, nil, "update-ref", "-m", "fleet snapshot", "--end-of-options", at, sha, "")
		if err == nil {
			return sha, at, nil
		}
		if _, e := run(ctx, dir, nil, "rev-parse", "--verify", "-q", "--end-of-options", at); e != nil || i == snapTries {
			return "", "", err
		}
	}
}

// snapRef splits ref, which must be SnapPrefix<task>/<n>, into its
// directory (with its slash) and n.
func snapRef(ctx context.Context, dir, ref string) (string, int, error) {
	bad := fmt.Errorf("snapshot ref %q: want %s<task>/<n>", ref, SnapPrefix)
	i := strings.LastIndexByte(ref, '/')
	if !strings.HasPrefix(ref, SnapPrefix) || i < len(SnapPrefix) {
		return "", 0, bad
	}
	num := ref[i+1:]
	if num == "" || strings.Trim(num, "0123456789") != "" || len(num) > 9 {
		return "", 0, bad
	}
	if safegit.CheckRef(ref, false) != nil {
		return "", 0, bad
	}
	n, _ := strconv.Atoi(num)
	return ref[:i+1], n, nil
}

// Timeline is the merge-base of base and head, the commits from it to head,
// and the snapshot refs under snapPrefix (none when it is ""), oldest
// first.
func Timeline(ctx context.Context, repoDir, base, head, snapPrefix string) (*fleetapi.Timeline, error) {
	b, h, err := commitIDs(ctx, repoDir, base, head)
	if err != nil {
		return nil, err
	}
	mb, err := run(ctx, repoDir, nil, "merge-base", "--end-of-options", b, h)
	if err != nil {
		return nil, err
	}
	const f = "%H%x00%h%x00%ct%x00%s"
	out, err := run(ctx, repoDir, nil, "log", "-1", "--format="+f, "--end-of-options", mb)
	if err != nil {
		return nil, err
	}
	items := records(out, fleetapi.TimelineBase)
	if out, err = run(ctx, repoDir, nil, "log", "--reverse", "--format="+f, "--end-of-options", mb+".."+h); err != nil {
		return nil, err
	}
	items = append(items, records(out, fleetapi.TimelineCommit)...)
	if snapPrefix != "" {
		out, err := run(ctx, repoDir, nil, "for-each-ref", "--sort=committerdate",
			"--format=%(refname)%00%(objectname:short)%00%(committerdate:unix)%00%(subject)",
			"--end-of-options", strings.TrimSuffix(snapPrefix, "/")+"/")
		if err != nil {
			return nil, err
		}
		items = append(items, records(out, fleetapi.TimelineSnapshot)...)
	}
	slices.SortStableFunc(items[min(1, len(items)):], func(a, b fleetapi.TimelineItem) int { return a.At.Compare(b.At) })
	return &fleetapi.Timeline{Items: items}, nil
}

// records reads ref, short, unix time, subject lines, NUL-separated.
func records(out, kind string) []fleetapi.TimelineItem {
	var items []fleetapi.TimelineItem
	for l := range strings.SplitSeq(out, "\n") {
		p := strings.SplitN(l, "\x00", 4)
		if len(p) != 4 {
			continue
		}
		sec, _ := strconv.ParseInt(p[2], 10, 64)
		items = append(items, fleetapi.TimelineItem{Kind: kind, Ref: p[0], Short: p[1], Subject: p[3], At: time.Unix(sec, 0).UTC()})
	}
	return items
}
