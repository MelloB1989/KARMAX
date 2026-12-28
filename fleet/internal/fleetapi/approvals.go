package fleetapi

import (
	"encoding/json"
	"time"
)

// Approvals as a person sees and decides them (docs/FLEET-ACCESS.md).
const (
	PathApprovalBoard = "/v1/approvals/board" // GET [?wait=50s]: ApprovalBoard, with an ETag; with If-None-Match it is held until something changes
	PathApprovals     = "/v1/approvals/"      // GET {id}/detail: ApprovalItem; POST {id}/decide ApprovalDecide: ApprovalItem
)

// ApprovalsKept is how long a decided approval stays on the board, and ApprovalsMaxWait the longest it is held.
const (
	ApprovalsKept    = 7 * 24 * time.Hour
	ApprovalsMaxWait = time.Minute
)

// ApprovalBoard is every approval that waits, oldest first, and the ones decided lately, newest first.
type ApprovalBoard struct {
	Open    []ApprovalItem `json:"open"`
	Decided []ApprovalItem `json:"decided"`
}

// ApprovalItem is one approval in words a person can decide on.
type ApprovalItem struct {
	ID   int64  `json:"id"`
	Kind string `json:"kind"` // karmax, merge, plan, spec, view
	// Title is what is asked, Reason why, in the asker's words, and Effect what a yes does.
	Title  string `json:"title"`
	Reason string `json:"reason,omitempty"`
	Effect string `json:"effect"`
	// Agent asks: an agent, or a project's lead.
	Agent   string `json:"agent"`
	Task    string `json:"task,omitempty"`
	Project string `json:"project,omitempty"`
	Tool    string `json:"tool,omitempty"`
	// Args are the exact arguments; Masked says that a secret in them is not shown.
	Args    json.RawMessage `json:"args"`
	Masked  bool            `json:"masked,omitempty"`
	At      time.Time       `json:"at"`
	Expires time.Time       `json:"expires"`
	State   string          `json:"state"` // pending, approved, denied, expired, ran
	// Decided is when, and DecidedBy who; Note is a deny's reason, or how the run went.
	Decided   time.Time `json:"decided,omitzero"`
	DecidedBy *Person   `json:"decided_by,omitempty"`
	Note      string    `json:"note,omitempty"`
	// Seen is this version of it, to send along with a decision.
	Seen string `json:"seen"`
	// MayDecide says the caller may; when not, WhyNot is why.
	MayDecide bool   `json:"may_decide"`
	WhyNot    string `json:"why_not,omitempty"`
	// NeedsCode: a yes also takes the code that fleetd sends to the operator's chat.
	NeedsCode bool `json:"needs_code,omitempty"`
}

// Person is somebody by login, and by name where fleetd knows it.
type Person struct {
	Login string `json:"login"`
	Name  string `json:"name,omitempty"`
}

// ApprovalDecide is a decision. Seen is the ApprovalItem.Seen it was made on; a no needs Reason.
type ApprovalDecide struct {
	Approve *bool  `json:"approve"`
	Seen    string `json:"seen"`
	Reason  string `json:"reason,omitempty"`
	Code    string `json:"code,omitempty"`
}
