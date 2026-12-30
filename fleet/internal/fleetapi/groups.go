package fleetapi

import "time"

// Groups of customize.yaml: who may do what, and who did (docs/FLEET-ACCESS.md).
const (
	PathAccessExplain = "/v1/access/explain" // GET ?login=L[&api=A]: AccessExplained; admins
	PathAccessLog     = "/v1/access/log"     // GET [?login=L][&n=N]: []AccessUse, oldest first; admins
	PathAccessCheck   = "/v1/access/check"   // GET: AccessChecked, of the file fleetd reads; POST AccessCheck: of a text not saved yet; admins
)

// AccessUse is one request made with a group's rights, or refused.
type AccessUse struct {
	At      time.Time `json:"at,omitzero"`
	Login   string    `json:"login"`
	Device  string    `json:"device"`
	API     string    `json:"api"`   // "" for a route no group can be given
	Route   string    `json:"route"` // as fleetd's API index has it
	Path    string    `json:"path"`
	Allowed bool      `json:"allowed"`
	Code    int       `json:"code"` // the HTTP status; StatusClientClosed when the caller hung up before the answer
}

// StatusClientClosed is an AccessUse's Code when the caller closed its request before the answer and the request
// failed for that reason: nobody received an answer, and it was no failure of fleetd's.
const StatusClientClosed = 499

// AccessRight is one line of what somebody may do.
type AccessRight struct {
	Group  string `json:"group"`
	Line   int    `json:"line,omitempty"` // in customize.yaml
	API    string `json:"api"`
	About  string `json:"about,omitempty"`
	Limits string `json:"limits,omitempty"`
}

// AccessExplained is GET PathAccessExplain.
type AccessExplained struct {
	Login  string        `json:"login"`
	API    string        `json:"api,omitempty"` // asked about this one alone
	Groups []string      `json:"groups"`
	Rights []AccessRight `json:"rights"`
	Not    []string      `json:"not,omitempty"`   // the APIs no group of theirs has
	Notes  []string      `json:"notes,omitempty"` // what a login alone does not tell
	// Warning is what is wrong with customize.yaml, "" while it is good.
	Warning string `json:"warning,omitempty"`
}

// AccessCheck is a customize.yaml to try: its briefs and folders are looked
// for beside the one fleetd reads.
type AccessCheck struct {
	Text string `json:"text"`
}

// AccessChecked is GET PathAccessCheck.
type AccessChecked struct {
	OK      bool   `json:"ok"`
	Warning string `json:"warning,omitempty"`
}

// RosterRow is a worker as GET /v1/status shows it to a member of a group.
type RosterRow struct {
	Agent       string   `json:"agent"`
	SlotOf      string   `json:"slot_of"`
	Slot        int      `json:"slot"`
	State       string   `json:"state"`
	Busy        bool     `json:"busy"` // it holds a task
	Models      []string `json:"models"`
	Unreachable bool     `json:"unreachable,omitempty"`
	Rotating    bool     `json:"rotating,omitempty"`
	Waits       *Waits   `json:"waits,omitempty"` // Bare
}
