package fleetapi

import (
	"context"
	"time"
)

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
