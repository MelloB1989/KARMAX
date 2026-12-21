package gitdiff

import (
	"context"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The author of the commits Snapshot makes.
const (
	snapName  = "fleet"
	snapEmail = "fleet@example.invalid"
)

// Snapshot records dir's worktree as it is, untracked files too, as a
// commit on HEAD stored at ref (refs/fleet/snap/<task>/<n>), touching
// neither the index nor the worktree. It is "" when there is nothing to
// record: the worktree is HEAD's, or the newest snapshot beside ref's.
func Snapshot(ctx context.Context, dir, ref string) (string, error) {
	tree, head, err := worktreeTree(ctx, dir)
	if err != nil {
		return "", err
	}
	if head != "" {
		if ht, err := run(ctx, dir, nil, "rev-parse", head+"^{tree}"); err == nil && ht == tree {
			return "", nil
		}
	}
	last, err := run(ctx, dir, nil, "for-each-ref", "--count=1", "--format=%(tree)",
		"--sort=-v:refname", "--sort=-committerdate", strings.TrimSuffix(path.Dir(ref), "/")+"/")
	if err != nil {
		return "", err
	}
	if last == tree {
		return "", nil
	}
	from := head
	if from == "" {
		if from, err = emptyTree(ctx, dir); err != nil {
			return "", err
		}
	}
	msg := "snapshot"
	if st, err := run(ctx, dir, nil, "diff", "--shortstat", from, tree); err == nil && strings.TrimSpace(st) != "" {
		msg += ":" + strings.TrimRight(st, " ")
	}
	args := []string{"commit-tree", "--no-gpg-sign", tree, "-m", msg}
	if head != "" {
		args = append(args, "-p", head)
	}
	env := []string{"GIT_AUTHOR_NAME=" + snapName, "GIT_AUTHOR_EMAIL=" + snapEmail,
		"GIT_COMMITTER_NAME=" + snapName, "GIT_COMMITTER_EMAIL=" + snapEmail}
	sha, err := run(ctx, dir, env, args...)
	if err != nil {
		return "", err
	}
	if _, err := run(ctx, dir, nil, "update-ref", "-m", "fleet snapshot", ref, sha); err != nil {
		return "", err
	}
	return sha, nil
}

// Timeline is the merge-base of base and head, the commits from it to head,
// and the snapshot refs under snapPrefix (none when it is ""), oldest
// first.
func Timeline(ctx context.Context, repoDir, base, head, snapPrefix string) (*fleetapi.Timeline, error) {
	mb, err := run(ctx, repoDir, nil, "merge-base", base, head)
	if err != nil {
		return nil, err
	}
	const f = "%H%x00%h%x00%ct%x00%s"
	out, err := run(ctx, repoDir, nil, "log", "-1", "--format="+f, mb)
	if err != nil {
		return nil, err
	}
	items := records(out, fleetapi.TimelineBase)
	if out, err = run(ctx, repoDir, nil, "log", "--reverse", "--format="+f, mb+".."+head); err != nil {
		return nil, err
	}
	items = append(items, records(out, fleetapi.TimelineCommit)...)
	if snapPrefix != "" {
		out, err := run(ctx, repoDir, nil, "for-each-ref", "--sort=committerdate",
			"--format=%(refname)%00%(objectname:short)%00%(committerdate:unix)%00%(subject)",
			strings.TrimSuffix(snapPrefix, "/")+"/")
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
