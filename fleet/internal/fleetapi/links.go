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
}
