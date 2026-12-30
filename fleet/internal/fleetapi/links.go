package fleetapi

import "time"

// HostLink is the health of fleetd's ssh link to a host, and of its code mirrors.
type HostLink struct {
	Up       bool      `json:"up"`
	Since    time.Time `json:"since,omitzero"`
	Err      string    `json:"err,omitempty"` // why it last went down
	Restarts int       `json:"restarts"`
	Synced   time.Time `json:"synced,omitzero"` // the mirrors' last good sync
	SyncErr  string    `json:"sync_err,omitempty"`
	// Held are "<repo>: <branch>" for local branches of fleetd's clone that did not go to the host's mirror because
	// no remote has them (sync.branches or a task's base sends one); at most 20, HeldMore counts the rest.
	Held     []string `json:"held,omitempty"`
	HeldMore int      `json:"held_more,omitempty"`
}
