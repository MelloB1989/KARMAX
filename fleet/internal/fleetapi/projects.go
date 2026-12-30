package fleetapi

import (
	"context"
	"encoding/json"
	"time"
)

// Routes for big projects (docs/superpowers/specs/2026-12-21-fleet-projects-design.md).
const (
	PathProjects  = "/v1/projects"  // GET: []ProjectSummary; POST ProjectAdd: ProjectSummary
	PathProject   = "/v1/projects/" // GET /v1/projects/{id}: ProjectDetail; POST /v1/projects/{id}/import: re-read plan.yaml; POST /v1/projects/{id}/dispatch ProjectDispatch: PlanTask; POST /v1/projects/{id}/task PlanTaskBy: PlanTask; POST {id}/close ProjectClose, POST {id}/reopen, POST {id}/lead (its missing lead brought back), GET {id}/conversation: LeadConversation
	PathThreads   = "/v1/threads"   // GET ?project=&task=&agent=&kind=&thread=&after=: []ThreadMessage; POST ThreadSend
	PathJobs      = "/v1/jobs"      // GET ?project=&task=&state=: JobBoard; POST JobRequest: Job
	PathJob       = "/v1/jobs/"     // GET /v1/jobs/{id}: Job; GET /v1/jobs/{id}/log?after=; POST /v1/jobs/{id}/cancel
	PathHosts     = "/v1/hosts"     // GET: []BuildHost; POST HostRequest: BuildHost; DELETE /v1/hosts/{name}?drain=60m
	PathArtifacts = "/v1/artifacts" // GET ?project=&task=: []Artifact; POST (multipart, from a job or agent)
	PathMerges    = "/v1/merges"    // GET ?project=&open=: []Merge; POST MergeRequest: Merge
	PathViews     = "/v1/views"     // GET ?project=: []ViewSpec; GET /v1/views/{project}/{name}/data: []ViewData
	PathBlock     = "/v1/block"     // POST BlockRequest: the link; DELETE ?id=: resolve by hand
	PathPark      = "/v1/park"      // POST ParkRequest
)

// ProjectsClient is what the project view asks of fleetd.
type ProjectsClient interface {
	Projects(ctx context.Context) ([]ProjectSummary, error)
	Project(ctx context.Context, id string) (*ProjectDetail, error)
	Threads(ctx context.Context, q ThreadQuery) ([]ThreadMessage, error)
	Jobs(ctx context.Context, q JobQuery) (*JobBoard, error)
	// JobLog is a job's log from byte after on, and the offset to ask from next.
	JobLog(ctx context.Context, id string, after int64) (text string, next int64, err error)
	Artifacts(ctx context.Context, project, task string) ([]Artifact, error)
	// ProjectApprovals are the pending approvals of a project ("" is every one, KARMAX's too).
	ProjectApprovals(ctx context.Context, project string) ([]Approval, error)
	Decide(ctx context.Context, id int64, approve bool, reason string) error
	Merge(ctx context.Context, r MergeRequest) (*Merge, error)
	Views(ctx context.Context, project string) ([]ViewSpec, error)
	// ViewData is every source of one view, as fleetd last ran or read it.
	ViewData(ctx context.Context, project, name string) ([]ViewData, error)
}

// ProjectSummary is one project on the project list.
type ProjectSummary struct {
	ID          string             `json:"id"`
	Repo        string             `json:"repo"`
	Base        string             `json:"base"`
	Source      string             `json:"source,omitempty"` // where fleetd fetches the repo from before a task
	Fetched     time.Time          `json:"fetched,omitzero"` // when it last did
	Lead        string             `json:"lead,omitempty"`
	LeadState   string             `json:"lead_state,omitempty"` // the lead desk session's status
	State       string             `json:"state"`
	PlanCommit  string             `json:"plan_commit,omitempty"`
	Milestones  []MilestoneSummary `json:"milestones"`
	Counts      map[string]int     `json:"counts"` // plan tasks by state
	Blocked     int                `json:"blocked"`
	Parked      int                `json:"parked"`
	Queue       int                `json:"queue"`     // open merges
	Approvals   int                `json:"approvals"` // pending
	Jobs        int                `json:"jobs"`      // running
	JobsQueued  int                `json:"jobs_queued"`
	Agents      []string           `json:"agents"` // workers on its tasks now
	Updated     time.Time          `json:"updated"`
	Note        string             `json:"note,omitempty"`     // what went wrong adding it (no lead, no plan yet), or closing it: nothing of its lead to keep
	CloseAt     time.Time          `json:"close_at,omitzero"`  // when fleetd closes this done project
	ClosedAt    time.Time          `json:"closed_at,omitzero"` // when it was closed
	Outcome     string             `json:"outcome,omitempty"`  // how it was closed: shipped, dropped, "" when not said
	CloseReason string             `json:"close_reason,omitempty"`
	LastLine    string             `json:"last_line,omitempty"` // a closed project's lead's last words
	// LeadSession is the lead's Claude Code session as last seen; "" when fleetd never saw one: ProjectClose can name it.
	LeadSession string `json:"lead_session,omitempty"`
}

// A closed project's state, and its lead's.
const (
	ProjectClosed = "closed"
	LeadArchived  = "archived"
)

// ProjectClose closes a done project (POST /v1/projects/{id}/close): after the grace, or with Now at once.
// With Outcome, "shipped" or "dropped", the operator says it is over: the plan tasks in Merged become merged, the other
// unfinished ones cancelled, and it closes at once: 409 while tasks, merges, approvals or jobs are open or, without Now,
// its lead is in a turn. Shipped without Merged (absent, not []) takes what is in review as merged, and is 409 while
// other plan tasks are unfinished.
type ProjectClose struct {
	Now     bool     `json:"now,omitempty"`
	Outcome string   `json:"outcome,omitempty"`
	Merged  []string `json:"merged,omitzero"`
	Reason  string   `json:"reason,omitempty"`
	// LeadSession, with Outcome, names the lead's Claude Code session where fleetd never saw it, so that its conversation
	// is kept: 409 when fleetd knows another, 400 when it has no transcript. Nothing is closed then.
	LeadSession string `json:"lead_session,omitempty"`
}

// ProjectAdd registers a project (POST /v1/projects); fleetd starts its lead and reads its plan.
type ProjectAdd struct {
	ID   string `json:"id"`
	Repo string `json:"repo"`           // under the code directory
	Plan string `json:"plan,omitempty"` // the plan's path in the repo; default projects.plan_path
	Base string `json:"base,omitempty"` // default projects.base
	// Contacts are whom its lead may ask; projects.require_contacts wants an owner.
	Contacts []Contact `json:"contacts,omitempty"`
	// Brief is the lead's work in your words: its first message ends with it, and one started anew gets it again.
	Brief string `json:"brief,omitempty"`
}

// PlanTaskBy says that a ready plan task's work is another task of the project (POST /v1/projects/{id}/task): the plan
// task takes it as its own. From is who says so.
type PlanTaskBy struct {
	Task string `json:"task"`
	By   string `json:"by"`
	From string `json:"from,omitempty"`
}

// ProjectDispatch runs a ready or parked plan task now (POST /v1/projects/{id}/dispatch), its tries started over.
type ProjectDispatch struct {
	Task string `json:"task"` // the plan task's id
}

// MilestoneSummary is a milestone's progress.
type MilestoneSummary struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	State string `json:"state"`
	Done  int    `json:"done"` // merged
	Total int    `json:"total"`
}

// ProjectDetail is one project, whole.
type ProjectDetail struct {
	Summary    ProjectSummary `json:"summary"`
	Contacts   []Contact      `json:"contacts,omitempty"`
	Milestones []Milestone    `json:"milestones"`
	Tasks      []PlanTask     `json:"tasks"`
	Links      []TaskLink     `json:"links"`
	Merges     []Merge        `json:"merges"`
	Loops      [][]string     `json:"loops,omitempty"` // plan task ids waiting on each other in a ring
}

// Milestone is a group of tasks that ship together.
type Milestone struct {
	ID       string `json:"id"`
	Ord      int    `json:"ord"`
	Title    string `json:"title"`
	Goal     string `json:"goal,omitempty"`
	Contract string `json:"contract,omitempty"`
	State    string `json:"state"`
}

// PlanTask is one task of a plan, with the fleet task on it now.
type PlanTask struct {
	ID        string    `json:"id"`
	Milestone string    `json:"milestone"`
	Title     string    `json:"title"`
	Brief     string    `json:"brief,omitempty"` // its brief: a path in the repo, or the text
	State     string    `json:"state"`           // planned ready working blocked parked review queued merged cancelled
	Repo      string    `json:"repo,omitempty"`
	Task      string    `json:"task,omitempty"` // the fleet task
	Agent     string    `json:"agent,omitempty"`
	Branch    string    `json:"branch,omitempty"`
	WaitsOn   []string  `json:"waits_on,omitempty"` // open links' targets
	Note      string    `json:"note,omitempty"`
	Files     int       `json:"files,omitempty"` // in its latest snapshot
	Added     int       `json:"added,omitempty"`
	Deleted   int       `json:"deleted,omitempty"`
	Messages  int       `json:"messages,omitempty"` // peer messages on its task
	Skills    []string  `json:"skills,omitempty"`   // from the project's skills library, besides fleet
	Updated   time.Time `json:"updated"`
}

// TaskLink is Src waiting on Dst.
type TaskLink struct {
	ID       int64     `json:"id"`
	Src      string    `json:"src"`
	Dst      string    `json:"dst"`
	Kind     string    `json:"kind"` // depends_on | blocked_on
	Reason   string    `json:"reason,omitempty"`
	By       string    `json:"by,omitempty"`
	At       time.Time `json:"at"`
	Resolved time.Time `json:"resolved,omitzero"`
}

// ThreadQuery picks messages between agents.
type ThreadQuery struct {
	Project string
	Task    string
	Agent   string
	Kind    string
	Thread  int64
	After   int64
}

// ThreadMessage is one message between two agents, with what the orchestrator needs to follow it.
type ThreadMessage struct {
	ID        int64     `json:"id"`
	Project   string    `json:"project,omitempty"`
	From      string    `json:"from"`
	To        string    `json:"to"`
	FromTask  string    `json:"from_task,omitempty"`
	ToTask    string    `json:"to_task,omitempty"`
	Kind      string    `json:"kind"` // question answer blocker handoff fyi progress
	Text      string    `json:"text"`
	ReplyTo   int64     `json:"reply_to,omitempty"`
	Thread    int64     `json:"thread,omitempty"`
	Sent      time.Time `json:"sent"`
	Delivered time.Time `json:"delivered,omitzero"`
	Read      time.Time `json:"read,omitzero"`
	Held      bool      `json:"held,omitempty"`
	Error     string    `json:"error,omitempty"`
}

// ThreadSend is a message from one agent to another, filed with its metadata (POST /v1/threads).
type ThreadSend struct {
	From    string `json:"from"`
	To      string `json:"to"` // an agent, or a plan task id of the sender's project
	Kind    string `json:"kind"`
	Text    string `json:"text"`
	ReplyTo int64  `json:"reply_to,omitempty"`
}

// BlockRequest says a task cannot go on until another's work lands.
type BlockRequest struct {
	From    string `json:"from"`           // the blocked agent
	On      string `json:"on"`             // a fleet task id or a plan task id
	Reason  string `json:"reason"`         // what it needs
	Park    bool   `json:"park,omitempty"` // leave now: Handoff says where it got to
	Handoff string `json:"handoff,omitempty"`
}

// ParkRequest frees an agent's slot; fleetd resumes its session when its links resolve.
type ParkRequest struct {
	From    string `json:"from"`
	Handoff string `json:"handoff"`
}

// JobQuery picks jobs.
type JobQuery struct {
	Project string
	Task    string
	State   string // queued running done ... ; "open" is queued, starting and running
}

// JobBoard is the build hosts' load and the jobs on them.
type JobBoard struct {
	Hosts []BuildHostLoad `json:"hosts"`
	Jobs  []Job           `json:"jobs"`
	// Waiting is how long the oldest queued job has waited, for the capacity alert.
	Waiting time.Duration `json:"waiting_ns"`
}

// BuildHostLoad is one build host: what it may give and what jobs hold.
type BuildHostLoad struct {
	Name         string    `json:"name"`
	Reachable    bool      `json:"reachable"`
	Waking       bool      `json:"waking,omitempty"` // a wake is under way: show "waking NAME"
	Asleep       bool      `json:"asleep,omitempty"` // stopped; a job that needs it wakes it
	Error        string    `json:"error,omitempty"`  // what is wrong with it, and what to do
	Disabled     bool      `json:"disabled,omitempty"`
	CPU          float64   `json:"cpu"`
	MemGB        float64   `json:"mem_gb"`
	DiskGB       float64   `json:"disk_gb"`
	MaxJobs      int       `json:"max_jobs,omitempty"`
	UsedCPU      float64   `json:"used_cpu"`
	UsedMemGB    float64   `json:"used_mem_gb"`
	UsedDiskGB   float64   `json:"used_disk_gb"`
	Jobs         int       `json:"jobs"`
	CacheGB      float64   `json:"cache_gb"`
	CacheEntries int       `json:"cache_entries"`
	SeenAt       time.Time `json:"seen_at,omitzero"`
}

// JobRequest is an agent's ask for compute: a command run on a build host on a copy of its worktree.
type JobRequest struct {
	From      string   `json:"from"` // the asking agent; its task and project come from fleetd
	Kind      string   `json:"kind"` // build test check custom
	Cmd       string   `json:"cmd"`
	Repo      string   `json:"repo,omitempty"`
	Dir       string   `json:"dir"` // the worktree in the agent's container to ship
	CPU       float64  `json:"cpu,omitempty"`
	MemGB     float64  `json:"mem_gb,omitempty"`
	DiskGB    float64  `json:"disk_gb,omitempty"`
	TimeoutS  int64    `json:"timeout_s,omitempty"`
	Secrets   []string `json:"secrets,omitempty"`   // env NAME=secret pairs, as secret exec takes them
	Artifacts []string `json:"artifacts,omitempty"` // globs under Dir to bring back
}

// Job is one run of a command on a build host.
type Job struct {
	ID        string    `json:"id"`
	Task      string    `json:"task,omitempty"`
	Project   string    `json:"project,omitempty"`
	Agent     string    `json:"agent"`
	Kind      string    `json:"kind"`
	Cmd       string    `json:"cmd"`
	CPU       float64   `json:"cpu"`
	MemGB     float64   `json:"mem_gb"`
	DiskGB    float64   `json:"disk_gb"`
	Host      string    `json:"host,omitempty"`
	State     string    `json:"state"`
	ExitCode  *int      `json:"exit_code,omitempty"`
	Queued    time.Time `json:"queued"`
	Started   time.Time `json:"started,omitzero"`
	Ended     time.Time `json:"ended,omitzero"`
	CacheHit  bool      `json:"cache_hit,omitempty"`
	Error     string    `json:"error,omitempty"`
	Why       string    `json:"why,omitempty"` // why a queued job waits, as fleetd last looked
	Artifacts []int64   `json:"artifacts,omitempty"`
	// What fleetd shipped, by its own look: the worktree's repo and commit, and whether the files were exactly that
	// commit's (Held aside). Each is absent until then, and when fleetd cannot tell.
	Repo   string `json:"repo,omitempty"`
	Commit string `json:"commit,omitempty"`
	Clean  *bool  `json:"clean,omitempty"`
	// Files the commit has and the job did not get, for compute.ship_deny lists their names: the first 20, and how many.
	// Clean is false with more than 20, or with source code among them.
	Held      []string `json:"held,omitempty"`
	HeldCount int      `json:"held_count,omitempty"`
	// Why the job proves nothing of the commit, and nothing against it: "FILE: why" for a file that could not be
	// compared, as one that a filter of git's writes (LFS), or that the host did not get just the files sent. Clean is
	// absent then.
	NotCompared string `json:"not_compared,omitempty"`
	// The stored secrets the job ran with, by name and never by value; empty until it runs. Always
	// there, so that a job without it is an older fleetd's.
	Secrets []string `json:"secrets"`
}

// Artifact is a file a task or job made, kept on fleetd's machine; open Path with the Files API.
type Artifact struct {
	ID      int64     `json:"id"`
	Task    string    `json:"task,omitempty"`
	Project string    `json:"project,omitempty"`
	Job     string    `json:"job,omitempty"`
	Agent   string    `json:"agent,omitempty"`
	Name    string    `json:"name"`
	Kind    string    `json:"kind"` // screenshot report build log other
	Path    string    `json:"path"`
	Size    int64     `json:"size"`
	Mime    string    `json:"mime,omitempty"`
	At      time.Time `json:"at"`
}

// Approval is a decision waiting on the operator: a KARMAX write, or a project's gate.
type Approval struct {
	ID      int64     `json:"id"`
	Kind    string    `json:"kind"` // karmax merge spec plan milestone
	Project string    `json:"project,omitempty"`
	Ref     string    `json:"ref,omitempty"`
	Agent   string    `json:"agent"`
	Task    string    `json:"task,omitempty"`
	Tool    string    `json:"tool"`
	Reason  string    `json:"reason"`
	State   string    `json:"state"`
	At      time.Time `json:"at"`
	Expires time.Time `json:"expires"`
}

// MergeRequest asks fleetd to merge a reported task's branch; fleetd refuses until every gate is green.
type MergeRequest struct {
	Project string `json:"project"`
	Task    string `json:"task"` // a fleet task or plan task id
	From    string `json:"from,omitempty"`
	Queue   bool   `json:"queue,omitempty"` // only queue it: run the gates, merge on the lead's next ask
	// Learned is what the lead says is worth keeping of the step it merges, or none; a lead's merge needs it.
	Learned []string `json:"learned,omitempty"`
}

// Merge is one branch in a project's merge queue.
type Merge struct {
	ID          int64     `json:"id"`
	Project     string    `json:"project"`
	Item        string    `json:"item,omitempty"`
	Task        string    `json:"task"`
	Repo        string    `json:"repo"`
	Branch      string    `json:"branch"`
	Base        string    `json:"base"`
	State       string    `json:"state"`  // waiting ready running merged failed cancelled
	Review      string    `json:"review"` // pending passed failed skipped
	ReviewNote  string    `json:"review_note,omitempty"`
	CI          string    `json:"ci"`
	CIJob       string    `json:"ci_job,omitempty"`
	Risky       []string  `json:"risky,omitempty"`
	Approval    int64     `json:"approval,omitempty"`
	At          time.Time `json:"at"`
	Updated     time.Time `json:"updated"`
	MergeCommit string    `json:"merge_commit,omitempty"`
	Error       string    `json:"error,omitempty"`
	Note        string    `json:"note,omitempty"` // what no rule of the fleet checked of it
}

// ViewSpec is one custom tab a lead wrote for a project's view, read from its YAML file.
type ViewSpec struct {
	Project string          `json:"project"`
	Name    string          `json:"name"`
	Title   string          `json:"title"`
	File    string          `json:"file"`
	Spec    json.RawMessage `json:"spec,omitempty"`  // the YAML as JSON, for the TUI's view renderer
	Error   string          `json:"error,omitempty"` // why it did not load
}

// ViewData is one source's output: a command's (run by fleetd on its machine, in the repo, once the operator approved it), a file's, or fleetd's own data.
type ViewData struct {
	Source string          `json:"source"`
	Format string          `json:"format"` // json table text markdown
	Data   json.RawMessage `json:"data,omitempty"`
	Text   string          `json:"text,omitempty"`
	At     time.Time       `json:"at"`
	Error  string          `json:"error,omitempty"`
	Stale  bool            `json:"stale,omitempty"` // the cached output; the refresh is running or failed
}

// Turn roles of a kept lead conversation.
const (
	TurnUser      = "user"
	TurnAssistant = "assistant"
	TurnTool      = "tool"   // a tool call; its Text is the tool's name
	TurnScreen    = "screen" // the lead's last screen, ANSI stripped
)

// ConversationTurn is one turn of a closed project's kept lead conversation.
type ConversationTurn struct {
	Role string    `json:"role"`
	Text string    `json:"text"`
	At   time.Time `json:"at,omitzero"`
}

// LeadConversation is a closed project's lead as fleetd kept it: its turns, oldest first, then its last screen.
type LeadConversation struct {
	Project   string             `json:"project"`
	Lead      string             `json:"lead"`
	Session   string             `json:"session,omitempty"`
	Kept      string             `json:"kept,omitempty"`
	Error     string             `json:"error,omitempty"` // what could not be kept
	ClosedAt  time.Time          `json:"closed_at"`
	Turns     []ConversationTurn `json:"turns"`
	Truncated bool               `json:"truncated,omitempty"` // older turns were left out
}

// LeadArchiveClient is the Archive tab's calls: fleetctl's apiClient has them, the demo Fake does not.
type LeadArchiveClient interface {
	ReopenProject(ctx context.Context, id string) (*ProjectSummary, error)
	LeadConversation(ctx context.Context, id string) (*LeadConversation, error)
}
