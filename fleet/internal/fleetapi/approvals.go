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
	// Unread are the sources that cannot be read now, for who may see theirs: without it an empty list would say that
	// nothing waits.
	Unread []UnreadSource `json:"unread"`
	// More are the sources with more that wait than Open has, for who may see theirs.
	More []MoreOpen `json:"more"`
}

// MoreOpen is how many approvals of a source wait that are not on the board: they are older than those that are.
type MoreOpen struct {
	Source string `json:"source"`
	Open   int    `json:"open"`
}

// UnreadSource is a source of approvals that cannot be read now.
type UnreadSource struct {
	Source string `json:"source"`
	Why    string `json:"why"`
}

// Where an approval comes from: the fleet's agents and projects, or the assistant (KARMAX) itself.
const (
	SourceFleet     = "fleet"
	SourceAssistant = "assistant"
)

// ApprovalFloor is whether an approval of the assistant falls under a rule that always needs a person.
type ApprovalFloor struct {
	State string `json:"state"` // on, off, unknown
	Rule  string `json:"rule,omitempty"`
}

// ApprovalItem is one approval in words a person can decide on.
type ApprovalItem struct {
	ID     int64  `json:"id"`
	Source string `json:"source"`
	Kind   string `json:"kind"` // karmax, merge, plan, spec, view, assistant
	// Title is what is asked, Reason why, in the asker's words, and Effect what a yes does.
	Title  string `json:"title"`
	Reason string `json:"reason,omitempty"`
	Effect string `json:"effect"`
	// Action is what the assistant will do, in the exact words that a yes is to; Floor the rule it falls under. Only
	// its own approvals have them.
	Action string         `json:"action,omitempty"`
	Floor  *ApprovalFloor `json:"floor,omitempty"`
	// Agent asks: an agent, or a project's lead.
	Agent   string `json:"agent"`
	Task    string `json:"task,omitempty"`
	Project string `json:"project,omitempty"`
	Tool    string `json:"tool,omitempty"`
	// Args are the exact arguments; Masked says that a secret in them is not shown.
	Args    json.RawMessage `json:"args"`
	Masked  bool            `json:"masked,omitempty"`
	At      time.Time       `json:"at"`
	Expires time.Time       `json:"expires,omitzero"`
	State   string          `json:"state"` // pending, approved, denied, expired, ran, failed, withdrawn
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
	// YesElsewhere is where alone a yes can be given; a no can be given here.
	YesElsewhere string `json:"yes_elsewhere,omitempty"`
	// CodeOnly: its code can be asked for alone (ApprovalDecide.CodeOnly).
	CodeOnly bool `json:"code_only,omitempty"`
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
	// CodeOnly asks for the code of one of the assistant's and decides nothing, whatever Approve says: the answer is an
	// ApprovalCode.
	CodeOnly bool `json:"code_only,omitempty"`
}

// ApprovalCode is what became of a request for a code alone.
type ApprovalCode struct {
	Code string `json:"code"` // sent, not_needed
}
