package config

import (
	"fmt"
	"regexp"
	"time"
)

// CleanupPolicy is what fleetd does with a task's worktrees once the task
// ends (daemon/worktrees.go), under fleet.yaml's cleanup:. Cleanup embeds
// it inline; its zero value is the defaults.
type CleanupPolicy struct {
	// OnDone removes a task's worktrees when its session is archived,
	// rescuing any work found nowhere else first; on unless set false.
	OnDone *bool `yaml:"on_done"`
	// RescueRemote is the remote a rescue pushes to; empty is the branch's
	// own (its push remote, else its upstream's, else origin).
	RescueRemote string `yaml:"rescue_remote"`
	// KeepFailedRescue is how long a worktree whose rescue cannot be pushed
	// is retried before you are told; it is never removed unrescued.
	// Default 24h.
	KeepFailedRescue time.Duration `yaml:"keep_failed_rescue"`
}

// Policy is the policy itself, promoted to Cleanup when it embeds it.
func (p CleanupPolicy) Policy() CleanupPolicy { return p }

// RemoveOnDone reports whether a task's worktrees go when it ends.
func (p CleanupPolicy) RemoveOnDone() bool { return p.OnDone == nil || *p.OnDone }

// FailedRescueFor is KeepFailedRescue, defaulted.
func (p CleanupPolicy) FailedRescueFor() time.Duration {
	if p.KeepFailedRescue <= 0 {
		return 24 * time.Hour
	}
	return p.KeepFailedRescue
}

// remoteName is a git remote's name or a URL: nothing git would read as an
// option, no whitespace.
var remoteName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.:/@+~-]*$`)

// Validate checks the policy.
func (p CleanupPolicy) Validate() error {
	if p.RescueRemote != "" && !remoteName.MatchString(p.RescueRemote) {
		return fmt.Errorf("cleanup: rescue_remote %q: want a remote's name (origin) or its URL", p.RescueRemote)
	}
	if p.KeepFailedRescue < 0 || p.KeepFailedRescue > 0 && p.KeepFailedRescue < time.Hour {
		return fmt.Errorf("cleanup: keep_failed_rescue %s: want at least 1h", p.KeepFailedRescue)
	}
	return nil
}
