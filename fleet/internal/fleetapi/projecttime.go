package fleetapi

import "time"

// ProjectTime is GET /v1/projects/{id}/time: how long a project took and where the time went. Its parts overlap.
type ProjectTime struct {
	Project string    `json:"project"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to"` // now, while the project is not closed
	Closed  bool      `json:"closed"`
	Seconds int64     `json:"seconds"`
	// RecordedFrom is set when fleetd began to keep these times after the project did: before it they are partial.
	RecordedFrom *time.Time `json:"recorded_from,omitempty"`
	// AnswersFrom is set when messages from before it are deleted (thresholds.relay_text): what agents waited then for an
	// answer is not known, and counts as their work.
	AnswersFrom *time.Time `json:"answers_from,omitempty"`
	Parts       []TimePart `json:"parts"`
	Tasks       []TimeTask `json:"tasks"`
	Waits       []TimeWait `json:"waits"`             // the longest, longest first
	Missing     []string   `json:"missing,omitempty"` // extensions that did not give their times
	// LeadSkills are the skills the lead opened, as of the last task that reported to it or the project's close.
	LeadSkills []SkillUse `json:"lead_skills,omitempty"`
}

// Parts of a project's time. An extension's are "<extension>.<kind>".
const (
	TimeAgents      = "agents"       // agents at work
	TimeReady       = "ready"        // plan tasks waiting for an agent
	TimeNotGiven    = "not_given"    // plan tasks that failed to be handed out so often that they wait for the lead
	TimeQueued      = "jobs_queued"  // jobs waiting for a build host
	TimeRunning     = "jobs_running" // jobs running
	TimeLeadAnswer  = "lead_answer"  // agents waiting for the lead's answer
	TimePerson      = "person"       // waiting for a person
	TimeLead        = "lead"         // the lead at work
	TimeClosed      = "closed"       // the project was closed, and opened again later
	TimeNobody      = "nobody"       // nothing of all that
	TimeNotRecorded = "not_recorded" // nothing known, from before fleetd kept these times
)

// TimePart is the time in which at least one thing of its kind went on.
type TimePart struct {
	Kind    string `json:"kind"`
	Seconds int64  `json:"seconds"`
	Unknown bool   `json:"unknown,omitempty"` // it was not recorded, or rests on what was not
}

// TimeTask is one plan task, or a task outside the plan.
type TimeTask struct {
	Item   string `json:"item,omitempty"`
	Task   string `json:"task,omitempty"` // its latest fleet task
	Queued int64  `json:"queued"`
	// NotGiven is how long it could not be handed out, which Queued leaves out.
	NotGiven int64 `json:"not_given,omitempty"`
	Worked   int64 `json:"worked"`
	Waited   int64 `json:"waited"`
	Reworks  int   `json:"reworks"` // how often it was worked on again after it was reported done or closed
	// Skills is what its agents opened; given and not opened is of its latest fleet task. Nil when nothing is known.
	Skills *TaskSkills `json:"skills,omitempty"`
}

// TimeWait is one wait.
type TimeWait struct {
	Kind    string    `json:"kind"` // a part's
	Item    string    `json:"item,omitempty"`
	Task    string    `json:"task,omitempty"`
	What    string    `json:"what,omitempty"` // "question", "report", "approval 7 (merge)", "job j12", why it could not be handed out
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Seconds int64     `json:"seconds"`
	Open    bool      `json:"open,omitempty"` // it still goes on
}

// DeskTurn is the begin ("prompt", or "tool" for a turn begun without one) or the end ("stop") of a session's turn.
type DeskTurn struct {
	At    time.Time
	Event string
}

// ExtraSpan is a stretch of time an extension adds: Kind is "<extension>.<kind>", To zero while it goes on; with Wait
// it may be among the longest waits.
type ExtraSpan struct {
	Kind, Label string
	From, To    time.Time
	Wait        bool
}
