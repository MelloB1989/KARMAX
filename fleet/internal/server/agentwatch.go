package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/fleet/internal/agentwatch"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/attach"
	"github.com/MelloB1989/karmax/fleet/internal/claudemodels"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// Watching an agent at its work (fleetapi.PathAgentChat): its session's
// transcript as the desk's sessions are shown, by the same parser, with what
// looks like a secret blanked. It goes on from one session to the next.

const (
	watchFirst  = 200                    // messages of a first page, about
	watchLook   = 500 * time.Millisecond // how often a stream looks at the rights and the slot
	watchPause  = 50 * time.Millisecond  // after a transcript grew
	watchBegin  = 10 * time.Second       // for a reader to have begun
	watchHead   = 3 * time.Second        // for it, when only the settings are asked for
	watchGone   = 5 * time.Second        // of a transcript that does not come through before the agent is offline
	watchBehind = 16 << 20               // bytes a cursor may be behind what is in memory
	steerKeep   = 1000                   // requests remembered
)

// agentWatchOps is a fleet whose agents can be watched.
type agentWatchOps interface {
	AgentWatch() *agentwatch.Manager
	ChatsOn(agent string) []string
	OpenQuestion(task string) (*ledger.Question, error)
	AnswerQuestion(ctx context.Context, task string, question int64, from, text string, now time.Time) error
	WroteTo(to, from, words string, at time.Time) (*who.Person, string)
}

type agentWatch struct {
	ops    Ops
	plans  *boardPlans
	files  *chatFiles
	open   held // streams and reads, by login
	writes held

	rowsMu  sync.Mutex
	rowsAt  time.Time
	rowsWas []daemon.Row

	mu    sync.Mutex
	asked map[string]*steered // by login and request
	order []string
}

// steered is a request to steer: done is closed once err is known.
type steered struct {
	what string
	done chan struct{}
	err  error
}

// watched is a slot as one caller sees it now.
type watched struct {
	fleetapi.AgentChat
	task, session string
	seen          string // names the task; AgentChat.Session, when there is something to show
	words         bool   // of tools only what they are on
	login         string // the viewer's
	emails        bool   // the viewer may see the email of whoever wrote
	wrote         func(to, from, words string, at time.Time) (*who.Person, string)
}

// same says that what was read for v may be shown to one who sees now.
func (v watched) same(now watched) bool {
	return v.session == now.session && v.seen == now.seen && v.task == now.task && v.words == now.words && v.emails == now.emails
}

// watcher is the caller, as the readers count them.
func (v watched) watcher(r *http.Request) agentwatch.Watcher {
	return agentwatch.Watcher{Login: strings.ToLower(callerOf(r).Login), Steers: slices.Contains(v.Can, fleetapi.CanWrite)}
}

func watchedRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope),
	long func(func(http.ResponseWriter, *http.Request) (any, error)) func(http.ResponseWriter, *http.Request) (any, error), ops Ops) {
	a := &agentWatch{ops: ops, plans: &boardPlans{ops: ops}, files: newChatFiles(ops)}
	handle := func(pattern, api string, h func(w http.ResponseWriter, r *http.Request, m *agentwatch.Manager, c *Caller) (any, error)) {
		route(pattern, long(live(func(w http.ResponseWriter, r *http.Request) (any, error) {
			if _, err := chatCaller(r); err != nil {
				return nil, err
			}
			usedAPI(r, api)
			o, err := opsAs[agentWatchOps](ops)
			if err != nil || o.AgentWatch() == nil {
				return nil, notFound{errors.New("this fleet's agents cannot be watched")}
			}
			c := callerOf(r)
			leave, err := a.open.enter(c.Login, "agents watched")
			if err != nil {
				return nil, err
			}
			defer leave()
			v, err := h(w, r, o.AgentWatch(), c)
			if errors.Is(err, agentwatch.ErrBusy) {
				err = tooMany{err}
			}
			if h := (*daemon.Held)(nil); errors.As(err, &h) {
				return nil, h
			}
			return v, chatErr(r, err)
		})), tailscale)
	}
	handle("GET "+fleetapi.PathAgentChat, allow.AgentsWatch, a.head)
	handle("GET "+fleetapi.PathAgentChat+fleetapi.PathChatMessages, allow.AgentsWatch, a.read)
	handle("GET "+fleetapi.PathAgentChat+fleetapi.PathChatStream, allow.AgentsWatch, a.stream)
	handle("POST "+fleetapi.PathAgentChat+fleetapi.PathChatMessages, allow.AgentsSteer, a.steer)
	handle("POST "+fleetapi.PathAgentChat+fleetapi.PathChatAnswer, allow.AgentsSteer, a.answer)
}

// rows are the fleet's slots as they were at since, or later: many who ask at once have one answer.
func (a *agentWatch) rows(since time.Time) []daemon.Row {
	a.rowsMu.Lock()
	defer a.rowsMu.Unlock()
	if !a.rowsAt.After(since) {
		began := time.Now()
		a.rowsWas, a.rowsAt = a.ops.Status(began), began
	}
	return a.rowsWas
}

// look is the slot a request names, as the caller may see it at this moment.
func (a *agentWatch) look(r *http.Request) (watched, error) { return a.lookAt(r, time.Now()) }

// lookAgain is look on the way: the rights as they are now, the slot as it was a moment ago at most.
func (a *agentWatch) lookAgain(r *http.Request) (watched, error) {
	return a.lookAt(r, time.Now().Add(-watchLook))
}

func (a *agentWatch) lookAt(r *http.Request, since time.Time) (v watched, err error) {
	if _, err := chatStill(r); err != nil {
		return v, err
	}
	return a.see(callerOf(r), r.PathValue("slot"), since)
}

// see is a slot as a person may see it, with the fleet as it was at since or later.
func (a *agentWatch) see(c *Caller, slot string, since time.Time) (v watched, err error) {
	v.login, v.emails = c.Login, c.Role == string(fleetapi.RoleAdmin) && !c.Own
	if o, err := opsAs[agentWatchOps](a.ops); err == nil {
		v.wrote = o.WroteTo
	}
	var watch, steer []allow.Rule
	if c.Role == string(fleetapi.RoleAdmin) && !c.Own {
		watch, steer = []allow.Rule{{}}, []allow.Rule{{}}
	} else {
		of := func(api string) (out []allow.Rule) {
			for _, x := range c.rules(api) {
				if x.Agents != nil && allow.Has(x.Agents, identity.Base(slot)) {
					out = append(out, x.Rule)
				}
			}
			return out
		}
		watch, steer = of(allow.AgentsWatch), of(allow.AgentsSteer)
	}
	if len(watch) == 0 { // the same for a slot that is not there
		return v, c.refuses(allow.AgentsWatch, "no entry of theirs names this agent")
	}
	now := time.Now()
	rows := a.rows(since)
	i := -1
	for n := range rows {
		if rows[n].Agent == slot {
			i = n
		}
	}
	if i < 0 {
		return v, notFound{fmt.Errorf("no agent %q", clip(slot))}
	}
	row := rows[i]
	v.AgentChat = fleetapi.AgentChat{Agent: row.Agent, State: row.State, Can: []string{fleetapi.CanRead}}
	var task ledger.Task
	var p boardPlan
	if row.Task != "" {
		plans, err := a.plans.now()
		if err != nil {
			return v, err
		}
		// A session can have had more than one task, and all of them are in its
		// transcript: each must be the caller's to see, and one with words alone makes it so for all.
		had, err := a.ops.SessionTasks(row.Agent, row.Session)
		private := err != nil
		if slices.ContainsFunc(append([]string{row.Task}, had...), func(id string) bool { _, ok := plans[id]; return !ok }) {
			if plans, err = a.plans.since(since); err != nil { // it may have come into a project since
				return v, err
			}
		}
		for _, id := range append([]string{row.Task}, had...) {
			t, err := a.ops.TaskAgent(id)
			if err != nil || !a.shows(c, *t) {
				private = true
				break
			}
			if id == row.Task {
				task = *t
			}
			may, words := false, true
			for _, x := range watch {
				if allow.Has(x.Projects, plans[id].project) {
					may, words = true, words && x.Detail == "words"
				}
			}
			private, v.words = private || !may, v.words || words
		}
		if private {
			v.Why = fleetapi.WatchPrivate
			return v, nil
		}
		p = plans[row.Task]
		v.Since, v.Repo, v.Project, v.Title = task.Assigned, task.Repo, p.project, cmp.Or(p.title, taskTitle(row.Task))
	}
	switch {
	case row.State == string(reconcile.Down), row.State == string(reconcile.Unreachable), row.State == string(reconcile.CodeMissing):
		v.Why = fleetapi.WatchOffline
	case row.Task == "":
		v.Why, v.Since = fleetapi.WatchIdle, now.Add(-time.Duration(row.IdleS)*time.Second).UTC().Truncate(time.Second)
	}
	if row.Task == "" {
		if o, err := opsAs[agentWatchOps](a.ops); err == nil && v.Why == fleetapi.WatchIdle && len(o.ChatsOn(identity.Base(slot))) > 0 {
			v.Why, v.Since = fleetapi.WatchPrivate, time.Time{} // a person's own chat has it
		}
		return v, nil
	}
	v.task = row.Task
	task.ID = row.Task
	v.seen = taskSeen(task)
	for _, x := range steer {
		if allow.Has(x.Projects, p.project) {
			v.Can = []string{fleetapi.CanRead, fleetapi.CanWrite}
			break
		}
	}
	if v.Why == "" {
		if v.session = row.Session; v.session != "" {
			v.Session = v.seen
		}
	}
	return v, nil
}

// taskSeen names a task as one that was given at its time: AgentChat.Session.
func taskSeen(t ledger.Task) string {
	sum := sha256.Sum256([]byte(t.ID + "\n" + t.Assigned.String()))
	return hex.EncodeToString(sum[:8])
}

// shows says the caller may see a task's work: the operator's side gave it, or
// they did. A person's is that person's alone, and so is one without a giver.
func (a *agentWatch) shows(c *Caller, t ledger.Task) bool {
	return ledger.OwnedBy(t.Assigner, c.Login) || t.Assigner != "" && !strings.Contains(t.Assigner, "@")
}

// watchStatus is the slot's state as a session's stream has it.
func (v watched) status() string {
	if v.Why == "" && v.State == string(reconcile.Working) {
		return fleetapi.ChatWorking
	}
	return fleetapi.ChatIdle
}

// show is what is shown of the transcript's texts.
func (v watched) show(ctx context.Context, r *agentwatch.Reader) (chatReader, error) {
	mask, err := r.Mask()
	if err != nil {
		return chatReader{}, err
	}
	return chatReader{peer: v.peer, files: filesIn(ctx, v.Agent), show: func(tool, text string) string {
		switch {
		case tool == "":
			return mask(text)
		case v.words:
			return agentwatch.Target(tool, text, mask)
		}
		return agentwatch.Input(tool, text, mask)
	}}, nil
}

// peer is a message to the agent and who wrote it, as the viewer may see them.
// The writer comes from fleetd's own record of what it sent: a line in the text
// proves nothing. All who watch see the name; the email is for admins and for
// the writer, so for others it is taken out of the text too.
func (v watched) peer(from, words string, at time.Time, m *fleetapi.ChatMessage, cut func(string) string) (*fleetapi.ChatBy, string) {
	var p *who.Person
	if from != "" && v.wrote != nil {
		if by, text := v.wrote(v.Agent, from, words, at); by != nil {
			p, words = by, text
		}
	}
	words = cut(words) // after the record is asked, which has the whole, and before an address is taken out
	by, claimed := chatBy(p), p
	if claimed == nil {
		claimed, _ = who.Read(words)
	}
	for _, at := range emailsOf(from, claimed) {
		if v.emails || strings.EqualFold(at, v.login) {
			continue
		}
		short, _, _ := strings.Cut(at, "@")
		words = strings.ReplaceAll(words, at, short)
		from = strings.ReplaceAll(from, at, short)
		for i := range m.Files {
			m.Files[i].Name = attach.Without(m.Files[i].Name, at)
		}
		if by != nil {
			by.Name = strings.ReplaceAll(by.Name, at, short)
			if by.Email == at {
				by.Email = ""
			}
		}
	}
	if by == nil && from != "" {
		words = "[from " + from + "] " + words
	}
	return by, words
}

// emailsOf are the addresses that a message's sender and writer have.
func emailsOf(from string, p *who.Person) (out []string) {
	all := []string{from}
	if p != nil {
		all = append(all, p.Email, p.Login, p.Name)
	}
	for _, s := range all {
		if i := strings.IndexByte(s, '@'); i > 0 && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// began waits until a reader has something to say; false when it has not in time.
func began(ctx context.Context, r *agentwatch.Reader, wait time.Duration) bool {
	end := time.NewTimer(wait)
	defer end.Stop()
	for {
		ready, _, grew := r.Now()
		if ready {
			return true
		}
		select {
		case <-grew:
		case <-end.C:
			return false
		case <-ctx.Done():
			return false
		}
	}
}

func (a *agentWatch) models() []claudemodels.Model {
	if d, ok := deskOf(a.ops).(interface{ Models() []claudemodels.Model }); ok {
		return d.Models()
	}
	return nil
}

// settings are what the end of the transcript says the agent runs with.
func (a *agentWatch) settings(r *agentwatch.Reader) *fleetapi.ChatSettings {
	b, _ := r.Held()
	s := desk.RanWith(b[max(0, len(b)-lastBytes):], a.models())
	if s.Model == nil && s.Effort == "" {
		return nil
	}
	return &s
}

func (a *agentWatch) head(_ http.ResponseWriter, r *http.Request, m *agentwatch.Manager, _ *Caller) (any, error) {
	v, err := a.look(r)
	if err != nil {
		return nil, err
	}
	if v.session == "" {
		return v.AgentChat, nil
	}
	rd, leave, err := m.Watch(v.Agent, v.session, v.watcher(r))
	if err != nil {
		if errors.Is(err, agentwatch.ErrBusy) { // its transcript is for whoever reads it
			return v.AgentChat, nil
		}
		return nil, err
	}
	defer leave()
	began(r.Context(), rd, watchHead)
	if v.Question, _, err = a.question(rd, v); err != nil {
		return nil, err
	}
	v.Settings = a.settings(rd)
	return v.AgentChat, nil
}

// firstPos is where a first page begins: about the last watchFirst messages of what is in memory.
func firstPos(session string, b []byte, start int64) deskPos {
	end, n := bytes.LastIndexByte(b, '\n')+1, 0
	at := end
	for at > 0 && n < watchFirst {
		line := bytes.LastIndexByte(b[:at-1], '\n') + 1
		if line == 0 && start > 0 { // a part of one
			break
		}
		ms, _ := chatMessagesAs(b[line:at], 0, chatReader{show: func(_, s string) string { return s }})
		n, at = n+len(ms), line
	}
	return deskPos{claude: session, at: start + int64(at)}
}

// from is where a client of cursor pos goes on in a reader's session. anew: not where it was.
func (v watched) from(ctx context.Context, rd *agentwatch.Reader, pos deskPos) (at deskPos, anew bool, err error) {
	b, start := rd.Held()
	if pos.claude == v.session && pos.at <= start+int64(len(b)) && pos.at >= start-watchBehind {
		good, err := isPlace(readBefore(ctx, rd), pos.at)
		if good || errors.Is(err, os.ErrNotExist) {
			return pos, false, nil
		}
		if err != nil {
			return pos, false, err
		}
	}
	at = firstPos(v.session, b, start)
	return at, at.claude != pos.claude || at.at != pos.at, nil // a first page may begin in a line that is still written
}

// readBefore reads a transcript backward, of which rd has the end.
func readBefore(ctx context.Context, rd *agentwatch.Reader) transcript {
	held, start := rd.Held()
	return func(to int64, limit int) ([]byte, int64, error) {
		size := start + int64(len(held))
		if to < 0 || to > size {
			to = size
		}
		from := max(0, to-int64(limit))
		if from >= start {
			return held[from-start : to-start], from, nil
		}
		b, err := rd.From(ctx, from, int(to-from))
		return b, from, err
	}
}

// piece is what comes at pos, as events, and pos behind them.
func (v watched) piece(ctx context.Context, rd *agentwatch.Reader, pos *deskPos, tools map[string]fleetapi.ChatTool) (evs []deskEvent, more bool, err error) {
	show, err := v.show(ctx, rd)
	if errors.Is(err, agentwatch.ErrNoKeys) { // there is no transcript yet
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	b, err := rd.From(ctx, pos.at, chatPiece)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, false, err
	}
	was := pos.at
	evs = pos.events(b, tools, show)
	if pos.at == was && len(b) == chatPiece { // one line longer than a piece (an image): passed over
		pos.at, pos.had = pos.at+chatPiece, 0
	}
	held, start := rd.Held()
	return evs, pos.at != was && (pos.at < start || bytes.IndexByte(held[min(pos.at-start, int64(len(held))):], '\n') >= 0), nil
}

// pageBack is a page from the end of what an agent's session has, or before a cursor. view has no show when it has no transcript yet.
func (v watched) pageBack(ctx context.Context, rd *agentwatch.Reader, page chatPage, view chatReader, out fleetapi.ChatMessages) (fleetapi.ChatMessages, error) {
	_, start := rd.Held()
	none := ""
	pos, err := parseDeskPos(page.before)
	if err != nil {
		return out, err
	}
	if view.show == nil {
		if out.Older = &none; page.before == "" {
			out.Cursor = deskPos{claude: v.session}.String()
		}
		out.Anew = page.before != "" && pos.claude != v.session
		return out, nil
	}
	if page.before != "" && pos.claude == v.session && pos.at < start-watchBehind { // no further back than a reader goes on from
		out.Older = &none
		return out, nil
	}
	got, begins, err := pageBefore(readBefore(ctx, rd), func(at int64) ([]byte, error) { return rd.From(ctx, at, chatPiece) }, v.session, page, view)
	if err != nil {
		return out, err
	}
	if begins {
		out.Anew, out.Older, out.Cursor = true, &none, ""
		return out, nil
	}
	out.Messages, out.Older, out.Cursor = got.Messages, got.Older, got.Cursor
	return out, nil
}

func (a *agentWatch) read(_ http.ResponseWriter, r *http.Request, m *agentwatch.Manager, _ *Caller) (any, error) {
	wait, err := intParam(r, "wait")
	if err != nil {
		return nil, err
	}
	cursor := r.URL.Query().Get("after")
	pos, err := parseDeskPos(cursor)
	if err != nil {
		return nil, err
	}
	page, err := pageOf(r)
	if err != nil {
		return nil, err
	}
	end := time.NewTimer(time.Duration(min(max(wait, 0), fleetapi.ChatMaxWait)) * time.Second)
	defer end.Stop()
	look := time.NewTicker(watchLook)
	defer look.Stop()
	leave := func() {}
	defer func() { leave() }()
	var rd *agentwatch.Reader
	of := ""
	see := a.look
	for last := wait <= 0; ; {
		v, err := see(r)
		see = a.lookAgain
		if err != nil {
			return nil, err
		}
		if of != v.session {
			leave()
			rd, leave, of = nil, func() {}, v.session
			if v.session != "" {
				if rd, leave, err = m.Watch(v.Agent, v.session, v.watcher(r)); err != nil {
					leave = func() {}
					return nil, err
				}
			}
		}
		out := fleetapi.ChatMessages{Messages: []fleetapi.ChatMessage{}, Cursor: cursor, Status: v.status(), Why: v.Why}
		var grew <-chan struct{}
		if rd != nil {
			begun := began(r.Context(), rd, watchBegin)
			var failing time.Time
			_, failing, grew = rd.Now()
			if !begun || !failing.IsZero() && time.Since(failing) > watchGone {
				out.Why, out.Status = fleetapi.WatchOffline, fleetapi.ChatIdle
				return out, nil
			}
			at, anew, err := v.from(r.Context(), rd, pos)
			if err != nil {
				return nil, err
			}
			out.Anew = anew && pos.claude != ""
			show, err := v.show(r.Context(), rd)
			none := errors.Is(err, agentwatch.ErrNoKeys) // there is no transcript yet
			if err != nil && !none {
				return nil, err
			}
			if page.back() {
				if out, err = v.pageBack(r.Context(), rd, page, show, out); err != nil {
					return nil, err
				}
			}
			for !none && !page.back() {
				b, err := rd.From(r.Context(), at.at, chatPiece)
				if err != nil && !errors.Is(err, os.ErrNotExist) {
					return nil, err
				}
				ms, used := chatMessagesAs(b, at.at, show)
				ms = at.after(b, ms)
				if used == 0 && len(b) == chatPiece { // one line longer than a piece (an image): passed over
					used = len(b)
				}
				if used > 0 {
					at.at, at.had = at.at+int64(used), 0
				}
				out.Messages = append(out.Messages, ms...)
				held, start := rd.Held()
				out.More = used > 0 && (at.at < start || bytes.IndexByte(held[min(at.at-start, int64(len(held))):], '\n') >= 0)
				if !out.More || len(out.Messages) > 0 {
					break
				}
			}
			if (at.at > 0 || out.Anew) && !page.back() {
				out.Cursor = at.String()
			}
		} else {
			last = true // nothing to wait on: the caller asks again
		}
		if len(out.Messages) > 0 || out.Anew || page.back() || last || r.Context().Err() != nil {
			if still, err := a.look(r); err != nil { // the read took a while
				return nil, err
			} else if !v.same(still) { // nothing of it is sent: it is read again, as it is now
				continue
			}
			return out, nil
		}
		cursor, pos = out.Cursor, deskPos{}
		if pos, err = parseDeskPos(cursor); err != nil {
			return nil, err
		}
		select {
		case <-grew:
			time.Sleep(watchPause)
		case <-look.C:
		case <-end.C:
			last = true
		case <-r.Context().Done():
			last = true
		}
	}
}

func (a *agentWatch) stream(w http.ResponseWriter, r *http.Request, m *agentwatch.Manager, _ *Caller) (any, error) {
	pos, err := parseDeskPos(streamFrom(r))
	if err != nil {
		return nil, err
	}
	most, err := streamLast(r)
	if err != nil {
		return nil, err
	}
	v, err := a.look(r)
	if err != nil {
		return nil, err
	}
	leave := func() {}
	defer func() { leave() }()
	var rd *agentwatch.Reader
	if v.session != "" { // before the answer begins: it may be refused
		if rd, leave, err = m.Watch(v.Agent, v.session, v.watcher(r)); err != nil {
			leave = func() {}
			return nil, err
		}
	}
	of := v.session
	e := newEvents(w, func() error { _, err := a.lookAgain(r); return err })
	tick := time.NewTicker(watchLook)
	defer tick.Stop()
	tools := map[string]fleetapi.ChatTool{}
	var set streamSettings
	asked, askedAt := "", ""                   // the question the client has, and the task it is of
	seen, placed, busy := v.seen, false, false // seen: the task the client knows of
	var askNext time.Time
	var q *fleetapi.ChatQuestion
	for first := true; ; first = false {
		if !first {
			if v, err = a.lookAgain(r); err != nil {
				return streamed{}, nil
			}
		}
		if v.session != of || busy {
			leave()
			rd, leave, of, placed, busy = nil, func() {}, v.session, false, false
			if v.session != "" {
				if rd, leave, err = m.Watch(v.Agent, v.session, v.watcher(r)); err != nil {
					leave, busy = func() {}, true
				}
			}
		}
		moved := false // since v was looked at
		now := fleetapi.ChatStatus{Status: v.status(), Why: v.Why, Since: v.Since}
		var grew <-chan struct{}
		if rd != nil {
			var ready bool
			var failing time.Time
			ready, failing, grew = rd.Now()
			if !failing.IsZero() && time.Since(failing) > watchGone {
				now.Status, now.Why = fleetapi.ChatIdle, fleetapi.WatchOffline
			}
			if b, start := rd.Held(); placed && pos.at > start+int64(len(b)) { // it was cut
				placed = false
			}
			if ready && !placed {
				at, anew, err := v.from(r.Context(), rd, pos)
				if err != nil {
					if r.Context().Err() == nil {
						chatLog("watch: %s: %v", v.Agent, err)
					}
					return streamed{}, nil
				}
				if anew {
					most = 0
				}
				// Another task or session than the client has, or one too far on: what it has goes.
				if anew && pos.claude != "" || seen != v.seen {
					if e.send(fleetapi.EventSession, "", v.told()) != nil {
						return streamed{}, nil
					}
					set = streamSettings{}
				}
				clear(tools)
				// Without a transcript there is no place in it yet: it may begin with all that another one had.
				held, start := rd.Held()
				if placed = start+int64(len(held)) > 0; !placed && anew {
					at = deskPos{}
				}
				if !anew { // what began before the cursor may end after it
					b, start := rd.Held()
					if back := max(start, at.at-streamBack); back < at.at {
						show, err := v.show(r.Context(), rd)
						if err != nil {
							chatLog("watch: %s: %v", v.Agent, err)
							return streamed{}, nil
						}
						(&deskPos{claude: at.claude, at: back}).events(b[back-start:at.at-start], tools, show)
					}
				}
				pos, seen = at, v.seen
				if placed {
					set = streamSettings{}
				}
			}
			if placed && seen != v.seen { // the next task in the same session
				if e.send(fleetapi.EventSession, "", v.told()) != nil {
					return streamed{}, nil
				}
				seen = v.seen
			}
			for more := placed; more; {
				var evs []deskEvent
				was := pos
				if evs, more, err = v.piece(r.Context(), rd, &pos, tools); err != nil {
					if r.Context().Err() == nil {
						chatLog("watch: %s: %v", v.Agent, err)
					}
					return streamed{}, nil
				}
				if len(evs) > 0 || more { // read, and not sent yet: is it theirs to see at this moment?
					if x, err := a.look(r); err != nil {
						return streamed{}, nil
					} else if !v.same(x) {
						pos, placed, moved = was, false, true
						break
					}
				}
				if most > 0 && (more || manyShown(evs) > most) {
					_ = e.send(fleetapi.EventAnew, "", struct{}{})
					_ = e.flush()
					return streamed{}, nil
				}
				most = 0
				for _, x := range evs {
					switch {
					case x.tool != nil:
						err = e.send(fleetapi.EventTool, x.pos.String(), x.tool)
					case x.msg != nil:
						err = e.send(fleetapi.EventMessage, x.pos.String(), fleetapi.ChatStreamMessage{ChatMessage: *x.msg, Cursor: x.pos.String()})
					}
					if err != nil {
						return streamed{}, nil
					}
				}
				if len(evs) > 0 || first {
					set.now = a.settings(rd)
				}
			}
		}
		if moved {
			continue
		}
		if time.Now().After(askNext) || askedAt != v.seen {
			x, known, err := a.question(rd, v)
			if err != nil {
				chatLog("watch: %s: its question: %v", v.Agent, err)
				return streamed{}, nil
			}
			if known || askedAt != v.seen { // else what the client has stays
				q = x
			}
			if askNext = time.Now(); known {
				askNext = askNext.Add(watchLook)
			}
		}
		if e.is(now) != nil || e.asks(q, &asked, askedAt == v.seen) != nil || set.tellAll(e) != nil || e.flush() != nil {
			return streamed{}, nil
		}
		askedAt = v.seen
		select {
		case <-grew:
			time.Sleep(watchPause) // what comes in many pieces is one look
		case <-tick.C:
		case <-r.Context().Done():
			return streamed{}, nil
		}
	}
}

func (v watched) told() fleetapi.AgentSession {
	return fleetapi.AgentSession{Title: v.Title, Project: v.Project, Repo: v.Repo, Since: v.Since, Session: v.Session}
}

// steers is the slot, for who may write to it at this moment.
func (a *agentWatch) steers(r *http.Request) (watched, error) {
	if _, err := chatNow(r); err != nil {
		return watched{}, err
	}
	v, err := a.look(r)
	if err != nil {
		return v, err
	}
	if c := callerOf(r); len(v.Can) < 2 && (len(c.rules(allow.AgentsSteer)) == 0 && c.Role != string(fleetapi.RoleAdmin) || v.task != "" || v.Why == fleetapi.WatchPrivate) {
		return v, c.refuses(allow.AgentsSteer, "no entry of theirs lets them write to this agent about what it is at")
	}
	return v, nil
}

// begin is what comes before a body is read into in: the right, and room for one more write.
func (a *agentWatch) begin(w http.ResponseWriter, r *http.Request, in any) (login string, leave func(), err error) {
	if _, err := a.steers(r); err != nil {
		return "", nil, err
	}
	login = callerOf(r).Login
	if leave, err = a.writes.enter(login, "writes"); err != nil {
		return "", nil, err
	}
	if err = chatBody(w, r, in); err != nil {
		leave()
		return "", nil, err
	}
	return login, leave, nil
}

// wordsOK is a text that may go to an agent.
func wordsOK(text string) error {
	if err := chatText(text); err != nil {
		return err
	}
	switch {
	case strings.TrimSpace(text) == "":
		return badRequest{errors.New("text is required")}
	case strings.ContainsFunc(text, func(c rune) bool { return unicode.IsControl(c) && c != '\n' && c != '\t' }):
		return badRequest{errors.New("text: no control characters")}
	}
	return nil
}

var errNoSeen = badRequest{errors.New("seen is required: the session that this is about, as GET of this agent names it")}

func (v watched) moved() error {
	return conflict{fmt.Errorf("%s is not at that task any more: look again before you write", v.Agent)}
}

// steer is a word to a slot about its open task: a follow-up, as the task's
// giver sends one, in the writer's name.
func (a *agentWatch) steer(w http.ResponseWriter, r *http.Request, _ *agentwatch.Manager, _ *Caller) (any, error) {
	var in fleetapi.AgentSteer
	login, leave, err := a.begin(w, r, &in)
	if err != nil {
		return nil, err
	}
	defer leave()
	if len(in.Files) == 0 || strings.TrimSpace(in.Text) != "" {
		if err := wordsOK(in.Text); err != nil {
			return nil, err
		}
	}
	switch {
	case !plainAsk.MatchString(in.Request):
		return nil, badRequest{errors.New("request: want 8 to 64 of a-z, 0-9 and -, another for each message")}
	case in.Seen == "":
		return nil, errNoSeen
	}
	v, err := a.steers(r) // the body took its time
	if err != nil {
		return nil, err
	}
	asked := v.Agent + "\n" + in.Seen + "\n" + in.Text
	if len(in.Files) > 0 {
		asked += "\n" + strings.Join(in.Files, "\n")
	}
	what := sha256.Sum256([]byte(asked))
	id := strings.ToLower(login) + "\n" + in.Request
	x, mine := a.request(id, string(what[:]))
	if x == nil {
		return nil, conflict{errors.New("this request was another message")}
	}
	if !mine {
		select {
		case <-x.done:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return steerSaid(x.err)
	}
	func() {
		defer close(x.done)
		x.err = errChatFailed // should it panic
		if v.task == "" || v.seen != in.Seen {
			x.err = v.moved()
			return
		}
		if _, err := chatCaller(r); err != nil {
			x.err = err
			return
		}
		// Once it is on its way it is sent, whether the writer waits for it or not: they may ask again.
		away := r.WithContext(context.WithoutCancel(r.Context()))
		out, err := a.files.turns.enter(away.Context(), v.Agent) // after the words before it, which may wait for their files
		if err != nil {
			x.err = err
			return
		}
		defer out()
		now, err := a.steers(away) // the wait took its time
		if err != nil {
			x.err = err
			return
		}
		if now.task != v.task || now.seen != in.Seen {
			x.err = now.moved()
			return
		}
		files, err := a.files.take(away, v.at(), in.Files)
		if err != nil {
			x.err = err
			return
		}
		text, err := a.files.lay(away, v.at(), in.Text, files) // it takes the time that their size gives it
		if err != nil {
			x.err = err
			return
		}
		ctx, cancel := context.WithTimeout(away.Context(), 3*time.Minute)
		defer cancel()
		held := (*daemon.Held)(nil)
		err = a.files.going(v.at(), files, func() error {
			err := a.ops.Followup(ctx, v.task, login, text, time.Now())
			if errors.As(err, &held) { // it is kept, and goes out later
				return nil
			}
			return err
		})
		if x.err = err; held != nil {
			x.err = held
		}
		if err == nil {
			chatLog("watch: %q wrote to %s about its task %s", login, v.Agent, v.task)
		}
	}()
	if x.err != nil && !errors.As(x.err, new(*daemon.Held)) {
		a.forget(id) // not sent: it may be tried again
	}
	return steerSaid(x.err)
}

// answer is the answer to the question a slot's agent waits on (fleetctl ask).
func (a *agentWatch) answer(w http.ResponseWriter, r *http.Request, _ *agentwatch.Manager, _ *Caller) (any, error) {
	var in fleetapi.AgentAnswer
	login, leave, err := a.begin(w, r, &in)
	if err != nil {
		return nil, err
	}
	defer leave()
	id, idErr := strconv.ParseInt(strings.TrimPrefix(in.Question, "q"), 10, 64)
	switch {
	case !strings.HasPrefix(in.Question, "q") || idErr != nil:
		return nil, badRequest{errors.New("question is required, as GET of this agent names it")}
	case len(in.Answers) != 1 || len(in.Answers[0].Choices) > 0:
		return nil, badRequest{errors.New("answers: want one, in text: the question has no options")}
	case in.Seen == "":
		return nil, errNoSeen
	}
	if err := wordsOK(in.Answers[0].Text); err != nil {
		return nil, err
	}
	v, err := a.steers(r)
	if err != nil {
		return nil, err
	}
	if v.task == "" || v.seen != in.Seen {
		return nil, v.moved()
	}
	if _, err := chatCaller(r); err != nil {
		return nil, err
	}
	o, err := opsAs[agentWatchOps](a.ops)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 3*time.Minute)
	defer cancel()
	err = o.AnswerQuestion(ctx, v.task, id, login, in.Answers[0].Text, time.Now())
	if err == nil || errors.As(err, new(*daemon.Held)) {
		chatLog("watch: %q answered %s about its task %s", login, v.Agent, v.task)
	}
	return steerSaid(err)
}

// question is what the slot's agent waits on, as the caller may see it. It
// goes through the reader of the slot, which knows the container's own keys:
// known is false when there is none, or it does not know them yet.
func (a *agentWatch) question(rd *agentwatch.Reader, v watched) (q *fleetapi.ChatQuestion, known bool, err error) {
	if v.task == "" {
		return nil, true, nil
	}
	if rd == nil {
		return nil, false, nil
	}
	o, err := opsAs[agentWatchOps](a.ops)
	if err != nil {
		return nil, false, err
	}
	open, err := o.OpenQuestion(v.task)
	if open == nil || err != nil {
		return nil, err == nil, err
	}
	mask, err := rd.Mask()
	if errors.Is(err, agentwatch.ErrNoKeys) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &fleetapi.ChatQuestion{ID: "q" + strconv.FormatInt(open.ID, 10), Questions: []fleetapi.ChatQuestionPart{{Text: mask(open.Text), Options: []fleetapi.ChatOption{}}}}, true, nil
}

func steerSaid(err error) (any, error) {
	h := (*daemon.Held)(nil)
	switch {
	case err == nil:
		return map[string]bool{"ok": true}, nil
	case errors.As(err, &h): // why it is away is the log's
		return nil, &daemon.Held{To: h.To, Cause: errors.New("it does not answer")}
	case errors.Is(err, daemon.ErrConflict), errors.Is(err, daemon.ErrRefused):
		return nil, conflict{err}
	}
	return nil, err
}

// request is a login's request to steer: mine when it is new, nil when its id was for another message.
func (a *agentWatch) request(id, what string) (x *steered, mine bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if x := a.asked[id]; x != nil {
		if x.what != what {
			return nil, false
		}
		return x, false
	}
	if a.asked == nil {
		a.asked = map[string]*steered{}
	}
	if len(a.order) >= steerKeep {
		delete(a.asked, a.order[0])
		a.order = a.order[1:]
	}
	x = &steered{what: what, done: make(chan struct{})}
	a.asked[id], a.order = x, append(a.order, id)
	return x, true
}

func (a *agentWatch) forget(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.asked, id)
}

// asks tells of the question that is open, and that the one before is over.
func (e *events) asks(q *fleetapi.ChatQuestion, told *string, sameTask bool) error {
	id := ""
	if q != nil {
		id = q.ID
	}
	if id == *told {
		return nil
	}
	was := *told
	if *told = id; q == nil {
		return e.send(fleetapi.EventQuestion, "", fleetapi.ChatQuestionOver{ID: was, Answered: sameTask, Closed: !sameTask})
	}
	return e.send(fleetapi.EventQuestion, "", q)
}
