package fleetapi

import (
	"context"
	"time"
)

// Diffs: what an agent changed in a repository, file by file, and the
// commits and work-in-progress snapshots it made on the way.

// File statuses in a diff.
const (
	DiffAdded    = "added"
	DiffModified = "modified"
	DiffDeleted  = "deleted"
	DiffRenamed  = "renamed"
	DiffBinary   = "binary"
)

// Timeline item kinds.
const (
	TimelineCommit   = "commit"
	TimelineSnapshot = "snapshot"
	TimelineBase     = "base"
)

// DiffRequest asks for the diff of Head against its merge-base with Base,
// limited to Paths when given, with Context lines around each change.
type DiffRequest struct {
	Repo    string   `json:"repo"`
	Base    string   `json:"base"`
	Head    string   `json:"head"`
	Paths   []string `json:"paths,omitempty"`
	Context int      `json:"context,omitempty"`
}

// Diff is the change from MergeBase to Head; Truncated when it was cut at
// its size cap.
type Diff struct {
	Base      string     `json:"base"`
	Head      string     `json:"head"`
	MergeBase string     `json:"mergeBase,omitempty"`
	Files     []FileDiff `json:"files"`
	Truncated bool       `json:"truncated,omitempty"`
}

// FileDiff is one file's change; OldPath is set for a rename.
type FileDiff struct {
	Path    string `json:"path"`
	OldPath string `json:"oldPath,omitempty"`
	Status  string `json:"status"` // added, modified, deleted, renamed or binary
	Added   int    `json:"added"`
	Deleted int    `json:"deleted"`
	Hunks   []Hunk `json:"hunks,omitempty"`
}

// Hunk is one @@ block: its ranges, the text after them, and its lines.
type Hunk struct {
	OldStart int        `json:"oldStart"`
	OldLines int        `json:"oldLines"`
	NewStart int        `json:"newStart"`
	NewLines int        `json:"newLines"`
	Header   string     `json:"header,omitempty"`
	Lines    []DiffLine `json:"lines"`
}

// DiffLine is a line of a hunk: ' ' context, '+' added, '-' removed, or
// '\\' "\ No newline at end of file" about the line before it, with its line
// numbers on each side (0 where it has none).
type DiffLine struct {
	Kind byte   `json:"kind"`
	Old  int    `json:"old,omitempty"`
	New  int    `json:"new,omitempty"`
	Text string `json:"text"`
}

// Timeline is a branch's commits and snapshots, oldest first.
type Timeline struct {
	Items []TimelineItem `json:"items"`
}

// TimelineItem is a commit, a snapshot (a ref holding a worktree's state)
// or the base the branch started from.
type TimelineItem struct {
	Kind    string    `json:"kind"`
	Ref     string    `json:"ref"`
	Short   string    `json:"short"`
	Subject string    `json:"subject"`
	At      time.Time `json:"at"`
}

// Totals is how many lines the diff adds and deletes across its files.
func (d Diff) Totals() (added, deleted int) {
	for _, f := range d.Files {
		added += f.Added
		deleted += f.Deleted
	}
	return added, deleted
}

// Routes of the diff view: a task's diff, and its commits and snapshots.
const (
	PathDiff     = "/v1/diff"
	PathTimeline = "/v1/diff/timeline"
)

// DiffQuery asks for a task's diff: its branch against its base, or one
// snapshot (Snapshot n > 0, refs/fleet/snap/<task>/<n>), or one commit;
// Path limits it to a path, Stat leaves the hunks out.
type DiffQuery struct {
	Task     string `json:"task"`
	Snapshot int    `json:"snapshot,omitempty"`
	Commit   string `json:"commit,omitempty"`
	Path     string `json:"path,omitempty"`
	Stat     bool   `json:"stat,omitempty"`
}

// Commit is one commit of a task's branch, with its numstat totals.
type Commit struct {
	Hash    string    `json:"hash"`
	Short   string    `json:"short"`
	Subject string    `json:"subject"`
	Author  string    `json:"author"`
	At      time.Time `json:"at"`
	Files   int       `json:"files"`
	Added   int       `json:"added"`
	Deleted int       `json:"deleted"`
}

// SnapshotInfo is one snapshot of a task's uncommitted work, N its number in Ref.
type SnapshotInfo struct {
	N       int       `json:"n"`
	Ref     string    `json:"ref"`
	Head    string    `json:"head,omitempty"`
	Files   int       `json:"files"`
	Added   int       `json:"added"`
	Deleted int       `json:"deleted"`
	At      time.Time `json:"at"`
}

// TaskDiff is a task's diff with its branch's commits and its snapshots.
type TaskDiff struct {
	Diff
	Commits   []Commit       `json:"commits,omitempty"`
	Snapshots []SnapshotInfo `json:"snapshots,omitempty"`
}

// DiffClient is the diff view's calls; a Client may implement it.
type DiffClient interface {
	Diff(ctx context.Context, q DiffQuery) (*Diff, error)
	Timeline(ctx context.Context, task string) (*Timeline, error)
}
