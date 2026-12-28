package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/memory"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// The shared memory outside of the desk: for a person at their own machine, and
// for an agent on the work that a person or a project's lead gave it. Only what
// is shared is ever told here: nobody's own notes, and not the operator's
// memory, which the same routes read for the operator's own work
// (operatorWork). A fleet without that one has the shared memory for this work
// too (InPlace).

// PeopleMemory is that memory.
type PeopleMemory struct {
	Groups *Groups
	// Ask is KARMAX's memory for one person, Suggest proposes a fact.
	Ask     func(ctx context.Context, query string, limit int, who outbound.MemoryAsker) (outbound.PersonNotes, error)
	Suggest suggestFunc
	// Admin says that a login has an admin's device.
	Admin func(login string) bool
	// Lead is the project of a task that its project's lead gave, else "".
	Lead func(ledger.Task) string
	// Notes finds the notes of a project.
	Notes projectNotesFunc
	// InPlace: fleetd reads no memory of the operator's own, so the
	// operator's side and its tasks have what is shared in its place.
	InPlace bool
	// Sessions are the desk's, nil without a desk.
	Sessions func(context.Context) ([]fleetapi.DeskSession, error)
	// Sandbox says an agent is a guest's.
	Sandbox func(agent string) bool
	Log     func(format string, args ...any)

	open held // searches, by login
}

const (
	briefWait  = 2 * time.Second // for the notes beside a brief, which nobody watches appear
	queryMost  = 4000            // characters of a text that are searched for
	sharedPath = "shared"        // where a memory is, as far as people are told
)

// WithPeopleMemory is ops with the shared memory for people and their agents.
func WithPeopleMemory(ops Ops, m *PeopleMemory) Ops { return withPeopleMemory{layer{ops}, m} }

type withPeopleMemory struct {
	layer
	m *PeopleMemory
}

func peopleMemoryOf(ops Ops) *PeopleMemory {
	if l, ok := layerOf[withPeopleMemory](ops); ok {
		return l.m
	}
	return nil
}

var errUnknownWork = errors.New("it was not given by a person whose groups say what they may read, nor by a project's lead")

func anywhere(allow.Rule) bool { return true }

// person is a caller as memory is asked for them at their own machine, where
// nobody else reads the answer.
func (m *PeopleMemory) person(c *Caller) (outbound.MemoryAsker, error) {
	if m == nil || c == nil || c.Own {
		return outbound.MemoryAsker{}, errUnknownWork
	}
	by := c.Person
	by.Login = c.Login
	return m.Groups.SharedAsker(by, c.Groups, false, m.Admin, anywhere, nil)
}

// worker is for whom memory is asked on an agent's task: whoever gave it, as
// their groups are now, and only while everybody has the shared memory too who
// reaches the task (reaches). A task of the operator's side is asked for as an
// admin's, and only InPlace.
func (m *PeopleMemory) worker(t ledger.Task) (outbound.MemoryAsker, error) {
	if t.AdminWork && !m.InPlace {
		return outbound.MemoryAsker{}, errUnknownWork
	}
	return m.sharedOn(t)
}

// sharedOn is worker for a task that has what is shared, whatever else fleetd reads.
func (m *PeopleMemory) sharedOn(t ledger.Task) (outbound.MemoryAsker, error) {
	none, base := outbound.MemoryAsker{}, identity.Base(t.Agent)
	if m.Sandbox(base) {
		return none, errUnknownWork
	}
	by, project := who.Person{Login: ledger.OwnerOf(t.Assigner)}, m.Lead(t)
	var theirs []Grant
	if t.AdminWork {
		by.Login = ledger.Operator // whatever the session that gave it calls itself
	} else if project != "" {
		names := func(r allow.Rule) bool { return r.Projects != nil && allow.Has(r.Projects, project) }
		for name, gr := range m.Groups.now() {
			if one := (Grant{name, gr}); lesser(allow.ReachShared, reachOf([]Grant{one}, names)) != "" {
				theirs = append(theirs, one)
			}
		}
	} else {
		device, shared := strings.CutPrefix(t.Given, givenShared)
		if device == "" || !strings.Contains(by.Login, "@") {
			return none, errUnknownWork
		}
		by.Email = by.Login
		theirs = m.Groups.Of(tailnet.Who{Login: by.Login, StableID: device, Shared: shared})
	}
	shown, err := m.shownIn(t, project)
	if err != nil {
		return none, err
	}
	asker, err := m.Groups.SharedAsker(by, theirs, t.AdminWork, m.Admin, anywhere, m.reaches(t, project, shown))
	if err != nil {
		return none, err
	}
	// Who started a session keeps it after their group lost the right to start
	// one like it, so no group that reaches says that they do.
	for _, s := range shown {
		if s.Owner == "" || m.Admin != nil && m.Admin(s.Owner) {
			continue
		}
		if lesser(allow.ReachShared, reachOf(m.Groups.ownerGroups(s), anywhere)) == "" {
			return none, fmt.Errorf("the session %s of the desk runs as the operator, and %s has no right to the shared memory", s.Name, ownerOf)
		}
	}
	return asker, nil
}

// shownIn are the sessions of the desk that show something of a task: that of
// the lead who gave it, and for one of the operator's side each that runs as
// the operator, and every lead's.
func (m *PeopleMemory) shownIn(t ledger.Task, project string) ([]fleetapi.DeskSession, error) {
	if !t.AdminWork {
		if project == "" {
			return nil, nil
		}
		return []fleetapi.DeskSession{{Name: t.Assigner, Label: "lead " + project}}, nil // one of the desk's own
	}
	if m.Sessions == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), briefWait)
	defer cancel()
	all, err := m.Sessions(ctx)
	if err != nil {
		return nil, errors.New("the sessions of the desk cannot be read now, so it is not known who may read them: try again")
	}
	return slices.DeleteFunc(slices.Clone(all), func(s fleetapi.DeskSession) bool { return s.User != "" && ledProject(s) == "" }), nil
}

// reaches says of a group whether its people may see anything of a task, or
// have a hand in it: read the agent's session, give it work or write to it in
// its container, or write or answer in any lead's session, for a lead of
// another project can put work into a slot of the same container. project is
// that of the lead who gave the task, shown are the sessions that show
// something of it (shownIn).
//
// A task of the operator's side is seen by more. It can be filed under any
// project after it was given, whose lead and watchers then see it; its results
// go to a session of the operator's; its calls for the operator's accounts
// stand on the board of approvals; and whoever runs commands as the operator
// sees all of it.
//
// This is not sight.go's to say: that decides on one request by its token, and
// knows no groups. It must follow the rights of allow.Table; a test wants a
// word on each of them.
func (m *PeopleMemory) reaches(t ledger.Task, project string, shown []fleetapi.DeskSession) func(Grant) bool {
	base, own := identity.Base(t.Agent), t.AdminWork
	return func(gr Grant) bool {
		return own && gr.AsOperator || slices.ContainsFunc(shown, func(s fleetapi.DeskSession) bool { return readsSession(s)(gr) }) || slices.ContainsFunc(gr.Allow, func(r allow.Rule) bool {
			switch r.API {
			case allow.AgentsSteer: // on any project: its other slots are in the same container
				return r.Agents != nil && allow.Has(r.Agents, base)
			case allow.AgentsWatch:
				return r.Agents != nil && allow.Has(r.Agents, base) && (own || allow.Has(r.Projects, project))
			case allow.TasksRun:
				return base != "" && allow.Has(r.Agents, base) && r.Trusted
			case allow.DeskSend, allow.DeskAnswer:
				return someLead(r)
			case allow.DeskView:
				return own && someLead(r)
			case allow.ApprovalsView:
				r.Projects = nil // any
				return own && r.Approval(ledger.ApprovalKarmax, base, "")
			}
			return false
		})
	}
}

// someLead says that a desk.* entry can name the lead of some project, one
// that is not there yet too. A pattern counts by what stands before its first
// special character, so one like "*-notes" does.
func someLead(r allow.Rule) bool {
	const lead = "lead-" // how each lead's name starts (daemon.leadName)
	return len(r.Projects) > 0 || slices.ContainsFunc(r.Sessions.List(), func(p string) bool {
		i := strings.IndexAny(p, `*?[\`)
		return strings.HasPrefix(p, lead) || i >= 0 && strings.HasPrefix(lead, p[:i])
	})
}

// givenShared stands before the device of a task's giver when another
// tailnet shares it.
const givenShared = "shared "

// givenBy is a caller as the giver of a task (ledger.Task.Given), "" for one
// whose tasks get no memory: a guest.
func givenBy(r *http.Request, c *Caller) string {
	switch {
	case scopeOf(r) != member || c.StableID == "":
		return ""
	case c.Shared:
		return givenShared + c.StableID
	}
	return c.StableID
}

// searchText is a text as it is searched for.
func searchText(s string) string {
	if r := []rune(s); len(r) > queryMost {
		return string(r[:queryMost])
	}
	return s
}

func (m *PeopleMemory) recall(ctx context.Context, by outbound.MemoryAsker, query string, limit int) (*memory.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, memorySearch)
	defer cancel()
	limit = min(cmp.Or(max(limit, 0), memory.DefaultLimit), memory.MaxLimit)
	got, err := m.Ask(ctx, searchText(query), limit, by)
	switch {
	case errors.Is(err, outbound.ErrOldKarmax):
		return nil, unavailable{err}
	case err != nil:
		if m.Log != nil {
			m.Log("memory: not read for %s: %v", by.Login, err)
		}
		return nil, unavailable{errors.New("the shared memory cannot be read now: try again")}
	}
	out := &memory.Result{Query: query, Namespace: sharedPath, Memories: []memory.Memory{}}
	if m.InPlace { // else all is as it was before there was a choice
		out.Asked = memory.AskedShared
	}
	for _, n := range got.Notes {
		out.Memories = append(out.Memories, memory.At(sharedPath, n.Content, n.Score, n.At))
	}
	return out, nil
}

// BriefNotes are the notes that go beside the brief of a task, "" for none. A
// brief never waits long for them, and goes out without them.
func (m *PeopleMemory) BriefNotes(ctx context.Context, t ledger.Task, brief string) string {
	asker, err := m.worker(t)
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, briefWait)
	defer cancel()
	got, err := m.Ask(ctx, searchText(brief), memoryFew, asker)
	if err != nil {
		if m.Log != nil {
			m.Log("memory: task %s goes out without notes: %v", t.ID, err)
		}
		return ""
	}
	return memoryNotes(got.Notes, false)
}

// openTaskOf is the open task of the agent that asks, which has proven its name.
func openTaskOf(r *http.Request, ops Ops) (*ledger.Task, error) {
	name, ok := verifiedAgent(r)
	if !ok {
		return nil, errUnknownWork
	}
	for _, row := range ops.Status(time.Now()) {
		if row.Agent == name && row.Task != "" {
			t, err := ops.TaskAgent(row.Task)
			if err != nil || !t.Closed.IsZero() || t.Agent != name {
				return nil, errUnknownWork
			}
			return t, nil
		}
	}
	return nil, errUnknownWork
}

// forAgent is for whom the shared memory is asked by an agent. not is why the
// operator's is not for it.
func (m *PeopleMemory) forAgent(r *http.Request, ops Ops, not error) (outbound.MemoryAsker, error) {
	if m == nil || scopeOf(r) != relay {
		return outbound.MemoryAsker{}, not
	}
	t, err := openTaskOf(r, ops)
	if err != nil {
		return outbound.MemoryAsker{}, not
	}
	asker, err := m.worker(*t)
	if errors.Is(err, errUnknownWork) {
		return asker, not
	}
	if err != nil {
		return asker, forbidden{fmt.Errorf("task %s has no shared memory: %w", t.ID, err)}
	}
	return asker, nil
}

// operatorSide is for whom the shared memory is asked by a request with the
// full scope. An admin at a device of theirs is a person as any other. The full
// or the operator's token names nobody: it is asked as for a task of the
// operator's that no agent has, for what is told goes on into the
// orchestrator's work. A session of the desk does not come here: fleetctl asks
// for it with the session's own key (DeskMemory.serve).
func (m *PeopleMemory) operatorSide(r *http.Request) (outbound.MemoryAsker, error) {
	if callerOf(r) != nil {
		return m.now(r)
	}
	who, err := m.worker(ledger.Task{Assigner: ledger.Operator, AdminWork: true})
	if err != nil {
		return who, forbidden{fmt.Errorf("the operator's side has no shared memory: %w", err)}
	}
	return who, nil
}

// now is the person who asks, with the rights they have at this moment.
func (m *PeopleMemory) now(r *http.Request) (outbound.MemoryAsker, error) {
	c, err := memberNow(r, allow.MemoryRecall)
	if err != nil {
		return outbound.MemoryAsker{}, err
	}
	who, err := m.person(c)
	if err != nil {
		return who, c.refuses(allow.MemoryRecall, err.Error())
	}
	return who, nil
}

// sharedFor is for whom the shared memory is asked by a request with the full
// scope or an agent's, nil when the operator's own is to be asked.
func sharedFor(r *http.Request, ops Ops) (*outbound.MemoryAsker, error) {
	m, not := peopleMemoryOf(ops), operatorWork(r, ops)
	if not == nil {
		if m == nil || !m.InPlace || scopeOf(r) != relay && !adminScope(r) {
			t, err := watchedTask(r, ops) // leadmemory.go
			if err != nil || t == nil {
				return nil, err
			}
			if m == nil {
				return nil, forbidden{errWatched}
			}
			who, err := m.sharedOn(*t)
			if err != nil {
				return nil, forbidden{fmt.Errorf("%w, and there is no shared memory for it: %w", errWatched, err)}
			}
			return &who, nil
		}
		if adminScope(r) {
			who, err := m.operatorSide(r)
			if err != nil {
				return nil, err
			}
			return &who, nil
		}
		not = daemon.ErrMemoryOff
	}
	who, err := m.forAgent(r, ops, not)
	if err != nil {
		return nil, err
	}
	return &who, nil
}

// memoryKind is which memory the caller of a request has: memory.AskedOperator,
// memory.AskedShared or "".
func memoryKind(r *http.Request, ops Ops) string {
	switch s := scopeOf(r); {
	case s == relay || adminScope(r):
		if who, err := sharedFor(r, ops); err == nil && who == nil {
			return memory.AskedOperator
		} else if err == nil {
			return memory.AskedShared
		}
	case s == member || s == guest:
		if _, err := peopleMemoryOf(ops).person(callerOf(r)); err == nil {
			return memory.AskedShared
		}
	}
	return ""
}

// memoryAsk is a member as the shared memory is asked for them, now.
func (m members) memoryAsk(r *http.Request) (*PeopleMemory, outbound.MemoryAsker, error) {
	p, none := peopleMemoryOf(m.ops), outbound.MemoryAsker{}
	if p == nil {
		return nil, none, told{fmt.Errorf("%w (for people: fleet.yaml has no karmax.api_url)", daemon.ErrMemoryOff)}
	}
	asker, err := p.now(r)
	if err != nil {
		return nil, none, err
	}
	return p, asker, nil
}

func (m members) recall(_ http.ResponseWriter, r *http.Request, _ *Caller) (any, error) {
	p, by, err := m.memoryAsk(r)
	if err != nil {
		return nil, err
	}
	q := r.URL.Query().Get("q")
	if strings.TrimSpace(q) == "" {
		return nil, badRequest{errors.New("recall needs q, what to search for")}
	}
	limit, err := intParam(r, "limit")
	if err != nil {
		return nil, err
	}
	leave, err := p.open.enter(by.Login, "searches")
	if err != nil {
		return nil, err
	}
	defer leave()
	return p.recall(r.Context(), by, q, int(limit))
}

func (m members) suggest(_ http.ResponseWriter, r *http.Request, _ *Caller) (any, error) {
	p, by, err := m.memoryAsk(r)
	if err != nil {
		return nil, err
	}
	var in struct{ Text, Why string }
	if err := body(r, &in); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Text) == "" {
		return nil, badRequest{errors.New("suggest needs text, the fact to keep")}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Minute)
	defer cancel()
	return p.suggest(ctx, by.Login, in.Text, in.Why)
}

func (m *PeopleMemory) suggest(ctx context.Context, from, text, why string) (any, error) {
	if why = strings.TrimSpace(why); why != "" {
		text = strings.TrimSpace(text) + "\nWhy: " + why
	}
	to, err := m.Suggest(ctx, noteLine(from, 300), text, "", time.Now())
	return map[string]any{"ok": err == nil, "to": to}, err
}
