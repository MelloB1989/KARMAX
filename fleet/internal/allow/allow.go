// Package allow is what a group of customize.yaml can be given: one table of
// every API, the routes behind each and the limits each understands. fleetd's
// tailnet listener asks it for every route; a route that is not in the table
// is closed to groups.
package allow

import (
	"fmt"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/MelloB1989/karmax/fleet/internal/claudemodels"
)

// The APIs a group can be given.
const (
	ChatView    = "chat.view"
	ChatCreate  = "chat.create"
	ChatSend    = "chat.send"
	ChatDelete  = "chat.delete"
	AgentsChat  = "agents.chat"
	AgentsView  = "agents.view"
	QuotaView   = "quota.view"
	TasksView   = "tasks.view"
	TasksRun    = "tasks.run"
	TasksFollow = "tasks.follow"
	TasksCancel = "tasks.cancel"
	Projects    = "projects.view"
	FilesGet    = "files.get"
	// MemoryRecall is about what fleetd adds to a session, too.
	MemoryRecall = "memory.recall"
	// ApprovalsView and ApprovalsDecide are the fleet's approvals: ApprovalView names the kind that is a command on
	// fleetd's host.
	ApprovalsView   = "approvals.view"
	ApprovalsDecide = "approvals.decide"
	NotifySend      = "notify.send"
	DeskView        = "desk.view"
	DeskSend        = "desk.send"
	DeskAnswer      = "desk.answer"
	DeskCreate      = "desk.create"
	DeskEnd         = "desk.end"
	FleetBoard      = "fleet.board"
	AgentsWatch     = "agents.watch"
	AgentsSteer     = "agents.steer"
	PeopleSetup     = "people.setup"
)

// The limits an entry can set.
const (
	Profiles = "profiles" // names or globs of profiles
	Agents   = "agents"   // names or globs of agents
	Repos    = "repos"    // names or globs of repos; of agents.chat, the ones to read there
	Models   = "models"   // names or globs of models; of agents.chat and desk.send, the ones to switch to
	Efforts  = "efforts"  // how hard such a model may be told to think
	ProjectN = "projects" // names or globs of projects
	Files    = "files"    // names of file folders
	Sessions = "sessions" // own | all; of a desk.* entry, names or globs of desk sessions
	Dirs     = "dirs"     // folders a session may start in, and below
	Tasks    = "tasks"    // own | all
	Open     = "open"     // how many at once, per login
	Day      = "day"      // how many new ones in 24 hours, per login
	TurnsDay = "turns"    // how many answers of an agent in 24 hours, per login
	// PerSubject is how many chats on one subject that are not ended, per login; not set, no limit.
	PerSubject = "per_subject"
	Reach      = "reach"   // of memory: shared | own | organisation | all
	Kinds      = "kinds"   // kinds of approvals
	Groups     = "groups"  // of customize.yaml
	Detail     = "detail"  // all | words: how much of an agent's tools is shown
	Trusted    = "trusted" // true: the agents need not be sandboxes
)

// Defaults of an entry's counts.
const (
	DefaultOpen = 2
	DefaultDay  = 20
	// DefaultTurns is the answers of a day: a chat may go on, but not for the whole of an account's quota.
	DefaultTurns = 150
)

// API is one row of the table.
type API struct {
	Name  string
	About string
	// Routes are the patterns it opens, as fleetd's mux has them.
	Routes []string
	// Limits an entry may set, and the ones of them it must.
	Limits []string
	Needs  []string
	// Named: the entry is about the desk sessions it names, by sessions: (a
	// list, never own or all) or, for projects' leads, by projects:, or about
	// the chats of its profiles:; it must have one that its limits have. With
	// Needs agents: it is about the agents it names.
	Named bool
	// Access: given with a group's access: list, with the group's own dirs,
	// sessions, user and as_operator; every other API with allow:.
	Access bool
}

const (
	chats    = "/v1/chat/sessions"
	chatOne  = chats + "/{id}"
	chatMsgs = chatOne + "/messages"
	chatBack = chatMsgs + "/{message}"
	chatOut  = chatBack + "/out"
	chatAnsw = chatOne + "/answer"
	chatLive = chatOne + "/stream"
	chatSets = chatOne + "/settings"
	chatAcc  = chatOne + "/access"
	chatBkp  = chatOne + "/backup"
	chatStop = chatOne + "/stop"
	chatCall = chatOne + "/tools/{call}"
	chatRead = chatOne + "/read"
	watched  = "/v1/agents/{slot}/chat"
)

// Attached files go with the right to the chat they are for: who may write to
// it, or start it, attaches; who may read it opens them.
var (
	about       = []string{"GET /v1/about"}
	filesAttach = append([]string{"POST /v1/files", "POST /v1/files/{id}/done"}, about...)
	filesOpen   = append([]string{"GET /v1/files/{id}", "GET /v1/chat/files"}, about...)
)

func with(routes []string, more ...[]string) []string {
	for _, m := range more {
		for _, r := range m {
			if !slices.Contains(routes, r) {
				routes = append(routes, r)
			}
		}
	}
	return routes
}

// Table is every API a group can be given.
var Table = []API{
	{Name: ChatView, Access: true, About: "list and read chat sessions on fleetd's host",
		Routes: with([]string{"GET " + chats, "GET " + chatOne, "GET " + chatMsgs, "GET " + chatLive, "GET " + chatCall}, filesOpen)},
	{Name: ChatCreate, Access: true, About: "start a chat session on fleetd's host", Routes: with([]string{"POST " + chats}, filesAttach)},
	{Name: ChatSend, Access: true, About: "write to a chat session on fleetd's host", Routes: with([]string{"POST " + chatMsgs, "DELETE " + chatBack, "POST " + chatOut, "POST " + chatAnsw, "POST " + chatStop}, filesAttach)},
	{Name: ChatDelete, Access: true, About: "end a chat session on fleetd's host", Routes: []string{"DELETE " + chatOne}},
	{Name: AgentsChat, About: "chat with a fleet agent by a profile: list, start, read, write, end",
		Routes: with([]string{"GET /v1/chat/profiles", "GET " + chats, "POST " + chats, "GET " + chatOne, "DELETE " + chatOne, "PATCH " + chatOne, "GET " + chatMsgs, "GET " + chatLive, "POST " + chatMsgs, "POST " + chatSets, "GET " + chatCall, "POST " + chatStop, "POST " + chatRead, "POST " + chatAnsw,
			"GET " + chatAcc, "PUT " + chatAcc, "DELETE " + chatAcc, "POST " + chatAcc + "/{ask}", "GET " + chatBkp, "PUT " + chatBkp}, filesAttach, filesOpen),
		Limits: []string{Profiles, Repos, Sessions, Models, Efforts, Open, Day, TurnsDay, PerSubject}, Needs: []string{Profiles}},
	{Name: AgentsView, About: "the roster: which agents are free or at work, never on what",
		Routes: []string{"GET /v1/status"}, Limits: []string{Agents}},
	{Name: QuotaView, About: "the quota of the agents' accounts", Routes: []string{"GET /v1/quota"}, Limits: []string{Agents}},
	{Name: TasksView, About: "one's own tasks, with their texts and results; with tasks: all, also that others' are there, without a word of them",
		Routes: []string{"GET /v1/tasks", "GET /v1/tasks/{id}", "GET /v1/wait"}, Limits: []string{Tasks, Repos}},
	{Name: TasksRun, About: "give an agent a task", Routes: []string{"POST /v1/run"},
		Limits: []string{Agents, Repos, Models, Open, Day, Trusted}, Needs: []string{Agents, Repos}},
	{Name: TasksFollow, About: "write to one's own open task: a follow-up or an answer",
		Routes: []string{"POST /v1/tasks/{id}/followup", "POST /v1/tasks/{id}/answer"}},
	{Name: TasksCancel, About: "cancel one's own task", Routes: []string{"POST /v1/tasks/{id}/cancel"}},
	{Name: Projects, About: "projects and their plans' progress, without briefs",
		Routes: []string{"GET /v1/projects", "GET /v1/projects/{id}", "GET /v1/projects/{id}/time"}, Limits: []string{ProjectN}, Needs: []string{ProjectN}},
	{Name: DeskView, Named: true, About: "list and read the named sessions of the desk, a project's lead among them",
		Routes: with([]string{"GET " + chats, "GET " + chatOne, "GET " + chatMsgs, "GET " + chatLive, "GET " + chatCall}, filesOpen), Limits: []string{Sessions, ProjectN}},
	{Name: DeskSend, Named: true, About: "write to the named sessions of the desk: a shell as the OS user each runs as",
		Routes: with([]string{"POST " + chatMsgs, "DELETE " + chatBack, "POST " + chatOut, "POST " + chatSets, "POST " + chatStop}, filesAttach), Limits: []string{Sessions, ProjectN, Models, Efforts}},
	{Name: DeskAnswer, Named: true, About: "answer the questions of the named sessions of the desk, in one's own words too",
		Routes: []string{"POST " + chatAnsw}, Limits: []string{Sessions, ProjectN}},
	{Name: DeskCreate, Named: true, About: "start a session of the desk by one of these names: a shell as the group's OS user, or as fleetd's own with as_operator",
		Routes: with([]string{"GET /v1/chat/folders", "POST " + chats}, filesAttach), Limits: []string{Sessions, Dirs, Models, Efforts, Open}, Needs: []string{Dirs}},
	{Name: DeskEnd, Named: true, About: "end the named sessions of the desk",
		Routes: []string{"DELETE " + chatOne}, Limits: []string{Sessions, ProjectN}},
	{Name: FleetBoard, About: "the board: each agent, its state and the title, project and repo of its task, never a brief",
		Routes: []string{"GET /v1/board"}, Limits: []string{Agents, ProjectN}},
	{Name: MemoryRecall, Named: true, About: "what memory tells the person in the named sessions of the desk, and in their chats with an agent by these profiles; what is shared of it also at their own machine, and to agents on their tasks",
		Routes: []string{"GET /v1/memory/recall", "POST /v1/memory/suggest"},
		Limits: []string{Sessions, ProjectN, Profiles, Reach}, Needs: []string{Reach}},
	{Name: ApprovalsView, About: "the approvals that wait and the ones decided in the last 7 days, with their arguments: what an agent wants to send too",
		Routes: []string{"GET /v1/approvals/board", "GET /v1/approvals/{id}/detail"}, Limits: []string{Agents, ProjectN, Kinds}},
	{Name: ApprovalsDecide, About: "say yes or no to an approval one sees, for the operator: a karmax call runs in the operator's accounts, a view's command on fleetd's host",
		Routes: []string{"POST /v1/approvals/{id}/decide"}, Limits: []string{Agents, ProjectN, Kinds}, Needs: []string{Kinds}},
	{Name: NotifySend, About: "send a notification to people of the fleet, in one's own name",
		Routes: []string{"POST /v1/notifications/send"}, Limits: []string{Groups, Day}},
	{Name: AgentsWatch, Named: true, About: "watch the named agents at their work, read only: who has it reads their briefs, code and tool output",
		Routes: with([]string{"GET " + watched, "GET " + watched + "/messages", "GET " + watched + "/stream"}, filesOpen), Limits: []string{Agents, ProjectN, Detail}, Needs: []string{Agents}},
	{Name: AgentsSteer, Named: true, About: "write to the named agents about their open task, beside agents.watch: who has it makes an agent do things with the agent's rights",
		Routes: with([]string{"POST " + watched + "/messages", "POST " + watched + "/answer"}, filesAttach), Limits: []string{Agents, ProjectN}, Needs: []string{Agents}},
	{Name: PeopleSetup, About: "who may chat and how far each is set up: login, groups, client version, the state of their Claude token, when they last came",
		Routes: []string{"GET /v1/people/setup", "GET /v1/setup/card"}},
	{Name: FilesGet, About: "download from a folder of files:", Limits: []string{Files}, Needs: []string{Files}},
}

// Always is what every member of a group may ask: who they are, and which
// extensions they may use.
const (
	Whoami     = "GET /v1/whoami"
	Extensions = "GET /v1/x"
)

// Always says a route's pattern is one of those.
func Always(pattern string) bool { return pattern == Whoami || pattern == Extensions }

// Own says a route's pattern is about the caller's own notifications, their own Claude token or their own setup card: everybody in a group may ask it, within the
// limits of a member's requests.
func Own(pattern string) bool { return slices.Contains(own, pattern) }

var own = []string{"GET /v1/devices", "POST /v1/devices", "DELETE /v1/devices", "DELETE /v1/devices/{id}", "GET /v1/notifications", "POST /v1/notifications/read",
	"GET /v1/notifications/settings", "PUT /v1/notifications/settings", "GET /v1/requests", "GET /v1/requests/{id}", "POST /v1/requests/{id}/answer",
	"GET /v1/claude-tokens/me", "PUT /v1/claude-tokens/me", "POST /v1/setup/card"}

// Add puts an extension's APIs into the table. It is for a program's start
// alone, before anything reads the table.
func Add(rows ...API) error {
	t := slices.Clone(Table)
	for _, a := range rows {
		if slices.ContainsFunc(t, func(b API) bool { return b.Name == a.Name }) {
			return fmt.Errorf("the API %s is there already", a.Name)
		}
		t = append(t, a)
	}
	mux, err := muxOf(t)
	if err != nil {
		return err
	}
	Table, routes = t, mux
	return nil
}

// Find is the API of a name.
func Find(name string) (API, bool) {
	i := slices.IndexFunc(Table, func(a API) bool { return a.Name == name })
	if i < 0 {
		return API{}, false
	}
	return Table[i], true
}

// Names are the APIs given with allow:, or with access:.
func Names(access bool) (out []string) {
	for _, a := range Table {
		if a.Access == access {
			out = append(out, a.Name)
		}
	}
	return out
}

// Opens says any of the named APIs opens a route's pattern.
func Opens(pattern string, given func(api string) bool) bool {
	return slices.ContainsFunc(Table, func(a API) bool { return slices.Contains(a.Routes, pattern) && given(a.Name) })
}

// For is the APIs a route's pattern is part of.
func For(pattern string) (out []string) {
	for _, a := range Table {
		if slices.Contains(a.Routes, pattern) {
			out = append(out, a.Name)
		}
	}
	return out
}

var routes = func() *http.ServeMux {
	mux, err := muxOf(Table)
	if err != nil {
		panic(err)
	}
	return mux
}()

// muxOf has every route of a table; one that a mux does not take, or that
// overlaps another, is an error.
func muxOf(table []API) (mux *http.ServeMux, err error) {
	defer func() {
		if p := recover(); p != nil {
			mux, err = nil, fmt.Errorf("%v", p)
		}
	}()
	mux = http.NewServeMux()
	seen := map[string]bool{Whoami: true, Extensions: true}
	mux.Handle(Whoami, http.NotFoundHandler())
	mux.Handle(Extensions, http.NotFoundHandler())
	for _, r := range own {
		mux.Handle(r, http.NotFoundHandler())
	}
	for _, a := range table {
		for _, r := range a.Routes {
			if !seen[r] {
				seen[r] = true
				mux.Handle(r, http.NotFoundHandler())
			}
		}
	}
	return mux, nil
}

// Pattern is the route of the table a request asks for, "" for one that is
// closed to groups.
func Pattern(r *http.Request) string {
	_, p := routes.Handler(r)
	return p
}

// InTable says a mux's pattern is one a group can be given.
func InTable(pattern string) bool {
	return Opens(pattern, func(string) bool { return true })
}

// Rule is one entry of a group's allow: list.
type Rule struct {
	API      string   `yaml:"api"`
	Profiles []string `yaml:"profiles,omitempty"`
	Agents   []string `yaml:"agents,omitempty"`
	Repos    []string `yaml:"repos,omitempty"`
	Models   []string `yaml:"models,omitempty"`
	Efforts  []string `yaml:"efforts,omitempty"`
	Projects []string `yaml:"projects,omitempty"`
	Files    []string `yaml:"files,omitempty"`
	Dirs     []string `yaml:"dirs,omitempty"`
	Sessions Which    `yaml:"sessions,omitempty"`
	Tasks    string   `yaml:"tasks,omitempty"`
	Open     int      `yaml:"open,omitempty"`
	Day      int      `yaml:"day,omitempty"`
	Turns    int      `yaml:"turns,omitempty"`
	Trusted  bool     `yaml:"trusted,omitempty"`
	Reach    string   `yaml:"reach,omitempty"`
	Kinds    []string `yaml:"kinds,omitempty"`
	Groups   []string `yaml:"groups,omitempty"`
	// PerSubject has no default: 0 is no limit.
	PerSubject int    `yaml:"per_subject,omitempty"`
	Detail     string `yaml:"detail,omitempty"`

	Line int `yaml:"-"` // in customize.yaml
}

// Which is a sessions: limit: the word own or all, or a list of names and
// globs. It keeps a list as one string, a newline before each, so that a list
// is never taken for the word, nor the word for a name.
type Which string

func (w *Which) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind != yaml.SequenceNode {
		return n.Decode((*string)(w))
	}
	var l []string
	if err := n.Decode(&l); err != nil {
		return err
	}
	*w = Listed(l...)
	return nil
}

// Listed is a list of names and globs.
func Listed(names ...string) (w Which) {
	for _, n := range names {
		w += Which("\n" + strings.ReplaceAll(n, "\n", " "))
	}
	return w
}

// List is the names and globs, nil when it is not a list.
func (w Which) List() []string {
	rest, ok := strings.CutPrefix(string(w), "\n")
	if !ok {
		return nil
	}
	return strings.Split(rest, "\n")
}

// Names says a desk.* entry names a session: by its name or, for the lead of
// a project ("" is none), by the project's.
func (r Rule) Names(session, project string) bool {
	l := r.Sessions.List()
	return l != nil && Has(l, session) || r.Projects != nil && Has(r.Projects, project)
}

// All says the entry covers everybody's, not only one's own.
func (r Rule) All() bool { return r.Sessions == "all" || r.Tasks == "all" }

// MaxOpen, MaxDay and MaxTurns are the entry's counts.
func (r Rule) MaxOpen() int  { return orDefault(r.Open, DefaultOpen) }
func (r Rule) MaxDay() int   { return orDefault(r.Day, DefaultDay) }
func (r Rule) MaxTurns() int { return orDefault(r.Turns, DefaultTurns) }

func orDefault(n, def int) int {
	if n == 0 {
		return def
	}
	return n
}

// ReachShared is what a company shares and nothing else.
const ReachShared = "shared"

// Reaches are what reach: can be: what a company shares, what a person told
// themselves, both, and that with everything that is no other person's, which
// is for operators. All but the first need fleet.yaml's memory.wide. shared is
// not less than own: neither has what the other has.
var Reaches = []string{ReachShared, "own", "organisation", "all"}

// Has says a list limit takes a name: by one of its globs, or because the
// entry does not set it. A * takes a / too.
func Has(list []string, name string) bool {
	if list == nil {
		return true
	}
	return name != "" && slices.ContainsFunc(list, func(p string) bool {
		if p == "*" {
			return true
		}
		ok, err := path.Match(p, name)
		return ok && err == nil
	})
}

// Limited is the entry's limits in words, defaults too.
func (r Rule) Limited() string {
	a, _ := Find(r.API)
	var out []string
	for _, l := range a.Limits {
		switch l {
		case Profiles, Agents, Repos, Models, Efforts, ProjectN, Files, Dirs:
			if v := r.list(l); v != nil {
				out = append(out, l+": "+strings.Join(v, ", "))
			}
		case Detail:
			if r.Detail != "" {
				out = append(out, l+": "+r.Detail)
			}
		case Sessions, Tasks:
			if a.Named {
				if v := r.Sessions.List(); l == Sessions && v != nil {
					out = append(out, l+": "+strings.Join(v, ", "))
				}
				continue
			}
			v := "own"
			if r.All() {
				v = "all"
			}
			out = append(out, l+": "+v)
		case Open:
			out = append(out, l+": "+strconv.Itoa(r.MaxOpen()))
		case Day:
			out = append(out, l+": "+strconv.Itoa(r.MaxDay()))
		case TurnsDay:
			out = append(out, l+": "+strconv.Itoa(r.MaxTurns()))
		case PerSubject:
			if r.PerSubject > 0 {
				out = append(out, l+": "+strconv.Itoa(r.PerSubject))
			}
		case Reach:
			out = append(out, l+": "+r.Reach)
		case Trusted:
			if r.Trusted {
				out = append(out, "trusted: true")
			}
		}
	}
	return strings.Join(out, "; ")
}

func (r Rule) list(limit string) []string {
	switch limit {
	case Profiles:
		return r.Profiles
	case Agents:
		return r.Agents
	case Repos:
		return r.Repos
	case Models:
		return r.Models
	case Efforts:
		return r.Efforts
	case ProjectN:
		return r.Projects
	case Files:
		return r.Files
	case Dirs:
		return r.Dirs
	case Kinds:
		return r.Kinds
	case Groups:
		return r.Groups
	}
	return nil
}

// Check is what is wrong with the entry; set are the keys it writes, whatever
// their value: a limit that is there and empty is an error, not "no limit".
func (r Rule) Check(set []string) (errs []error) {
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	a, ok := Find(r.API)
	switch {
	case !ok:
		bad("api %q: want one of %s", r.API, strings.Join(Names(false), ", "))
		return errs
	case a.Access:
		bad("api %q is given with the group's access:, not with allow:", r.API)
		return errs
	}
	for _, k := range set {
		if k != "api" && !slices.Contains(a.Limits, k) {
			bad("%s does not understand %s: it takes %s", r.API, k, orNone(a.Limits))
		}
	}
	if slices.Contains(set, Efforts) && slices.Contains(a.Limits, Efforts) && !slices.Contains(set, Models) {
		bad("%s: efforts needs models, the ones it is for", r.API)
	}
	if a.Named && slices.Contains(a.Limits, Sessions) && !slices.ContainsFunc([]string{Sessions, ProjectN, Profiles}, func(l string) bool { return slices.Contains(a.Limits, l) && slices.Contains(set, l) }) {
		bad("%s needs %s, a list of session names", r.API, Sessions)
	}
	for _, l := range a.Limits {
		if !slices.Contains(set, l) {
			if slices.Contains(a.Needs, l) {
				bad("%s needs %s", r.API, l)
			}
			continue
		}
		switch l {
		case Sessions, Tasks:
			if a.Named {
				v := r.Sessions.List()
				if len(v) == 0 {
					bad(`sessions: want a list of session names or patterns, like ["lead-*"]`)
				}
				for _, p := range v {
					if _, err := path.Match(p, ""); err != nil || strings.TrimSpace(p) == "" {
						bad("%s: %q is no name or pattern", l, p)
					}
				}
				continue
			}
			if v := string(r.Sessions) + r.Tasks; v != "own" && v != "all" {
				bad("%s %q: want own or all", l, v)
			}
		case Detail:
			if r.Detail != "all" && r.Detail != "words" {
				bad("detail %q: want all or words", r.Detail)
			}
		case Open:
			if r.Open < 1 {
				bad("open: want 1 or more")
			}
		case Day:
			if r.Day < 1 {
				bad("day: want 1 or more")
			}
		case TurnsDay:
			if r.Turns < 1 {
				bad("turns: want 1 or more")
			}
		case PerSubject:
			if r.PerSubject < 1 {
				bad("per_subject: want 1 or more; without it there is no limit")
			}
		case Reach:
			if !slices.Contains(Reaches, r.Reach) {
				bad("reach %q: want one of %s", r.Reach, strings.Join(Reaches, ", "))
			}
		case Trusted:
		default:
			v := r.list(l)
			if len(v) == 0 {
				bad("%s is empty: it would allow none; name some, or leave the entry out", l)
			}
			for _, p := range v {
				if l == Efforts {
					if p != "*" && !slices.Contains(claudemodels.Efforts, p) {
						bad("efforts: %q: want some of %s, or *", p, strings.Join(claudemodels.Efforts, ", "))
					}
				} else if l == Dirs {
					if !path.IsAbs(p) || path.Clean(p) != p {
						bad("dirs: %q: want a clean absolute path", p)
					}
				} else if _, err := path.Match(p, ""); err != nil || strings.TrimSpace(p) == "" {
					bad("%s: %q is no name or pattern", l, p)
				}
			}
		}
	}
	return errs
}

func orNone(l []string) string {
	if len(l) == 0 {
		return "no limits"
	}
	return strings.Join(l, ", ")
}

// ApprovalKinds are the kinds of approvals that kinds: names, as the ledger has them.
var ApprovalKinds = []string{"karmax", "merge", "plan", "spec", ApprovalOfView, ApprovalOfAssistant}

// ApprovalOfView is the approval of a view's command, a shell on fleetd's host: a decide entry must name it, no
// pattern covers it.
const ApprovalOfView = "view"

// ApprovalOfAssistant is what the assistant (KARMAX) asks for itself. Its words can quote the operator's private chats:
// an entry must name it, to see as to decide, and no pattern covers it, nor an entry without kinds.
const ApprovalOfAssistant = "assistant"

// Approval says an entry covers an approval of a kind, by an agent, in a project ("" is none).
func (r Rule) Approval(kind, agent, project string) bool {
	if kind == ApprovalOfAssistant && !slices.Contains(r.Kinds, kind) {
		return false
	}
	if r.API == ApprovalsDecide && kind == ApprovalOfView && !slices.Contains(r.Kinds, kind) {
		return false
	}
	return Has(r.Kinds, kind) && Has(r.Agents, agent) && Has(r.Projects, project)
}
