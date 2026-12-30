package server

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/attach"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// Chats with fleet agents, on the chat API's own routes: a session made with
// a profile is one of these, by its id. What a session on this host is asked
// for never reaches them, and the other way round.

// AgentChatOps is the daemon's chats with agents.
type AgentChatOps interface {
	AgentChats() *agentchat.Manager
}

type agentChats struct {
	ops     Ops
	last    *lastSaid
	streams *held // of both kinds of chat, by login
	files   *chatFiles
}

const agentChatID = "agent-"

func (a agentChats) manager() *agentchat.Manager {
	o, err := opsAs[AgentChatOps](a.ops)
	if err != nil {
		return nil
	}
	return o.AgentChats()
}

// chatAPI is which API a chat request turned out to be, for the access log.
func chatAPI(r *http.Request) string {
	if r.URL.Path == fleetapi.PathChatFolders {
		return allow.DeskCreate
	}
	if r.URL.Path == fleetapi.PathChatProfiles || strings.HasPrefix(r.PathValue("id"), agentChatID) {
		return allow.AgentsChat
	}
	names := slices.DeleteFunc(allow.For(r.Pattern), func(n string) bool { return n == allow.AgentsChat })
	if c := callerOf(r); r.PathValue("id") == "" && len(names) > 0 && c != nil {
		names = slices.DeleteFunc(names, func(n string) bool {
			return len(c.rules(n)) == 0 && !slices.ContainsFunc(c.Groups, func(g Grant) bool { return slices.Contains(g.Access, custom.Access(n)) })
		})
		if len(names) == 0 {
			return allow.AgentsChat
		}
	}
	return strings.Join(names, " or ")
}

// profile is what the caller's entries give of a profile: how many chats at once and in a day.
type profileRight struct {
	ruled
	names []string // of the entry's profiles that the file has
}

func (a agentChats) rights(c *Caller, m *agentchat.Manager) (out []profileRight) {
	conf := m.Config()
	names := slices.DeleteFunc(slices.Sorted(maps.Keys(conf.Profiles)), func(n string) bool { return !conf.Profiles[n].For(c.Login) })
	if c.Role == string(fleetapi.RoleAdmin) && !c.Own {
		return []profileRight{{ruled{Rule: allow.Rule{API: allow.AgentsChat, Sessions: "all", Open: fleetapi.ChatMaxOpen, Day: 1000}}, names}}
	}
	for _, r := range c.rules(allow.AgentsChat) {
		p := profileRight{ruled: r}
		for _, n := range names {
			if allow.Has(r.Profiles, n) {
				p.names = append(p.names, n)
			}
		}
		out = append(out, p)
	}
	return out
}

// may says the caller may use a chat: their own of a profile they still have,
// or anybody's of a profile an entry gives with sessions: all. A profile's
// people bound an admin too, and when the file has the profile no more, or cannot
// be read, nobody knows whom it named: then a chat is its owner's alone.
func (a agentChats) may(c *Caller, m *agentchat.Manager, x agentchat.Chat) bool {
	mine := strings.EqualFold(x.Owner, c.Login)
	if p, there := m.Config().Profiles[x.Profile]; !p.For(c.Login) || !there && !mine {
		return false
	}
	return slices.ContainsFunc(a.rights(c, m), func(r profileRight) bool {
		return (mine || r.All()) && (slices.Contains(r.names, x.Profile) || c.Role == string(fleetapi.RoleAdmin))
	})
}

func (a agentChats) view(m *agentchat.Manager, x agentchat.Chat) fleetapi.ChatSession {
	s := fleetapi.ChatSession{ID: x.ID, Title: x.Title, Profile: x.Profile, Subject: x.Subject, Created: x.Created, Owner: x.Owner}
	s.Status, s.Place, s.Why = m.Status(x.ID)
	s.Devpod = m.PodState(x.ID)
	if s.Can = []string{fleetapi.CanSend, fleetapi.CanEnd}; s.Status == fleetapi.ChatEnded {
		s.Can = []string{fleetapi.CanRemove}
	}
	if x.Ended.IsZero() && x.TurnID() != "" {
		s.Can = append(s.Can, fleetapi.CanStop)
	}
	s.State = fleetapi.StateOf(s.Status)
	if s.Question = openQuestion(x) != nil; s.Question {
		s.Can = append(s.Can, fleetapi.CanAnswer)
	}
	return s
}

// now is the caller's rights at this moment.
func (a agentChats) now(r *http.Request) (*Caller, error) {
	if _, err := chatNow(r); err != nil {
		return nil, err
	}
	return callerOf(r), nil
}

// find is a chat the caller may use now; one they may not is not there.
func (a agentChats) find(r *http.Request, m *agentchat.Manager) (*Caller, agentchat.Chat, error) {
	c, err := a.now(r)
	if err != nil {
		return nil, agentchat.Chat{}, err
	}
	x, ok := m.Get(r.PathValue("id"))
	if !ok || !a.may(c, m, x) {
		return nil, agentchat.Chat{}, noChat(r.PathValue("id"))
	}
	return c, x, nil
}

var agentReads, agentWrites held

// serve answers what is asked of chats with agents; done is false for a
// request that is about sessions on this host.
func (a agentChats) serve(w http.ResponseWriter, r *http.Request, _ chatRights) (v any, done bool, err error) {
	m := a.manager()
	if m == nil {
		return nil, false, nil
	}
	c, id := callerOf(r), r.PathValue("id")
	rights := a.rights(c, m)
	switch {
	case r.URL.Path == fleetapi.PathChatProfiles:
		if len(rights) == 0 {
			return nil, true, c.refuses(allow.AgentsChat, "")
		}
		return a.profiles(c, m, rights), true, nil
	case strings.HasPrefix(id, agentChatID):
		v, err = a.one(w, r, m)
		return v, true, agentErr(err)
	case id != "", r.URL.Path == fleetapi.PathChatFolders: // the desk's
		return nil, false, nil
	case r.Method == http.MethodGet && r.URL.Query().Has("subject"): // of this kind alone
		v, err = a.withSubject(r, m)
		return v, true, err
	case r.Method == http.MethodGet: // both kinds in one list
		if len(rights) == 0 {
			return nil, false, nil
		}
		out := fleetapi.ChatList{Sessions: []fleetapi.ChatSession{}}
		if d, _ := deskOf(a.ops).(ChatDesk); d != nil {
			cr := c.chat()
			if l, err := d.Changes(r.Context(), "", 0); err == nil {
				out.Sessions = a.sessions(r.Context(), d, cr, chatSeen(cr, l.Sessions)...)
			} else if cr.admin || len(cr.groups) > 0 && cr.lists() {
				return nil, true, err
			}
		}
		if out.Undone, err = queueOf(a.ops).undone(c.Login); err != nil {
			return nil, true, err
		}
		for _, x := range m.All() {
			if a.may(c, m, x) {
				out.Sessions = append(out.Sessions, a.kind(c, m, x))
			}
		}
		if err := a.unread(c, m, out.Sessions); err != nil {
			return nil, true, err
		}
		return out, true, listOrder(r, out.Sessions)
	}
	// A new one: its body says which kind.
	if len(rights) == 0 {
		return nil, false, nil
	}
	leave, err := agentWrites.enter(c.Login, "writes")
	if err != nil {
		return nil, true, err
	}
	defer leave()
	var in fleetapi.ChatCreate
	var raw bytes.Buffer
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.TeeReader(r.Body, &raw), r.Body}
	if err := chatBody(w, r, &in); err != nil {
		return nil, true, err
	}
	if in.Profile == "" {
		if in.Subject != "" {
			return nil, true, badRequest{errors.New("only a chat with a profile has a subject")}
		}
		r.Body = io.NopCloser(&raw)
		return nil, false, nil
	}
	v, err = a.create(r, m, in)
	return v, true, agentErr(err)
}

func (a agentChats) profiles(c *Caller, m *agentchat.Manager, rights []profileRight) fleetapi.ChatProfiles {
	conf := m.Config()
	open := map[string]int{}
	for _, x := range m.All() {
		if x.Ended.IsZero() && !x.Sleeps() && strings.EqualFold(x.Owner, c.Login) {
			open[x.Profile]++
		}
	}
	out := fleetapi.ChatProfiles{Profiles: []fleetapi.ChatProfile{}, IDs: true}
	for _, name := range slices.Sorted(maps.Keys(conf.Profiles)) {
		if conf.Profiles[name].Closed {
			continue
		}
		p := fleetapi.ChatProfile{Name: name, About: conf.Profiles[name].About, Devpod: conf.Profiles[name].Devpod}
		for _, r := range rights { // the best entry's count: entries are not summed
			if slices.Contains(r.names, name) && r.MaxOpen() > p.Limit {
				p.Limit, p.Open = r.MaxOpen(), 0
				for _, n := range r.names {
					p.Open += open[n]
				}
			}
		}
		if p.Limit > 0 {
			out.Profiles = append(out.Profiles, p)
		}
	}
	return out
}

func (a agentChats) create(r *http.Request, m *agentchat.Manager, in fleetapi.ChatCreate) (any, error) {
	switch {
	case in.Dir != "" || in.Model != "":
		return nil, badRequest{errors.New("a chat with a profile has no dir and no model of its own")}
	}
	if err := agentchat.CheckTitle(in.Title); err != nil {
		return nil, badRequest{err}
	}
	if in.Subject != "" {
		if err := agentchat.CheckSubject(in.Subject); err != nil {
			return nil, badRequest{err}
		}
	}
	if err := chatText(in.Text); err != nil {
		return nil, err
	}
	if err := askID(in.ID); err != nil {
		return nil, err
	}
	c, err := a.now(r) // the body took its time
	if err != nil {
		return nil, err
	}
	who, _ := r.Context().Value(whoKey{}).(tailnet.Who)
	x := agentchat.Chat{Profile: in.Profile, Title: in.Title, Subject: in.Subject, Own: in.New && in.Subject == "", Owner: c.Login, Device: c.StableID, Shared: who.Shared, Admin: c.Role == string(fleetapi.RoleAdmin), By: c.Person}
	if x.Title == "" {
		x.Title = in.Profile
	}
	// Each entry is asked on its own: its counts are over its own profiles.
	at := attach.At{Kind: attach.KindChat}
	if a.files.m != nil && len(in.Files) > 0 {
		var had *ledger.ChatAsk
		if in.ID != "" {
			if had, err = a.files.m.DB.ChatAsked(c.Login, "", in.ID); err != nil {
				return nil, err
			}
		}
		if had != nil { // asked again, its files are that chat's already
			at.Chat = had.Chat
		} else {
			at.Chat = a.joins(c, m, x)
		}
	}
	with, facts, err := a.files.forChat(r, m, in.Profile, at, in.Text, in.Files)
	if err != nil {
		return nil, err
	}
	// Another request may have come first: a file of a chat goes to that one or nowhere.
	bound := slices.ContainsFunc(with, func(f ledger.File) bool { return f.Chat != "" })
	x, err = m.Create(x, in.Text, in.ID, time.Now(), func(held, day []agentchat.Chat) error {
		open, ps := awake(held), a.starts(c, m, in.Profile)
		if t := taken(ps, in.Profile, x.About(), held); t != nil && !x.Own {
			return t
		}
		if m.Config().Profiles[in.Profile].Closed {
			return c.refuses(allow.AgentsChat, fmt.Sprintf("profile %q takes no new chats", in.Profile))
		}
		var why error = c.refuses(allow.AgentsChat, fmt.Sprintf("profile %q is not one of theirs", in.Profile))
		for _, p := range ps {
			of := func(l []agentchat.Chat) (n int) {
				for _, x := range l {
					if slices.Contains(p.names, x.Profile) {
						n++
					}
				}
				return n
			}
			switch {
			case !x.Own && p.full(x.About(), held): // another entry has room on the subject, and must have the rest too
			case of(open) >= p.MaxOpen():
				why = tooMany{fmt.Errorf("%s has %d chats open, the most there may be: end one first", c.Login, of(open))}
			case of(day) >= p.MaxDay():
				why = tooMany{fmt.Errorf("%s started %d chats in the last 24 hours, the most there may be", c.Login, of(day))}
			case bound:
				return attachErr(attach.ErrElsewhere)
			default:
				return nil
			}
		}
		return why
	}, func(x agentchat.Chat) error {
		if !a.may(c, m, x) {
			return noChat(x.ID)
		}
		if bound && x.ID != at.Chat {
			return attachErr(attach.ErrElsewhere)
		}
		return nil
	}, facts...)
	if err != nil {
		return nil, err
	}
	// Its id is new, so only now: a file that a stop leaves unmarked here is found by its message (ledger.DropUnsentFiles).
	if err := a.files.going(attach.At{Chat: x.ID, Kind: attach.KindChat}, with, func() error { return nil }); err != nil {
		chatLog("files: %s has its first message, and the ledger does not have its files: %v", x.ID, err)
	}
	did := "started"
	if x.Existing {
		did = "went on, by a start, in"
	}
	chatLog("chat: %q %s %s with profile %s", c.Login, did, x.ID, x.Profile)
	s := a.view(m, x)
	s.Existing = x.Existing
	if x.Filed > 0 {
		s.Message = strconv.FormatInt(x.Filed, 10)
	}
	return s, nil
}

var plainAsk = regexp.MustCompile(`^[a-z0-9-]{8,64}$`)

// askID checks a client's own id of a request.
func askID(id string) error {
	if id != "" && !plainAsk.MatchString(id) {
		return badRequest{errors.New("id: want 8 to 64 of a-z, 0-9 and -")}
	}
	return nil
}

func agentErr(err error) error {
	many := agentchat.ErrTooMany{}
	switch {
	case errors.Is(err, agentchat.ErrEnded), errors.Is(err, agentchat.ErrOtherAsk), errors.Is(err, agentchat.ErrSubject), errors.As(err, new(*agentchat.TakenError)), errors.As(err, new(agentchat.ErrNoAgentFor)), errors.As(err, new(agentchat.ErrAnswered)):
		return conflict{err}
	case errors.As(err, new(agentchat.ErrSwitch)), errors.As(err, new(agentchat.ErrAnswer)):
		return badRequest{err}
	case errors.As(err, &many):
		return tooMany{many}
	case errors.Is(err, ledger.ErrNoChat):
		return notFound{err}
	}
	return err
}

func (a agentChats) one(w http.ResponseWriter, r *http.Request, m *agentchat.Manager) (any, error) {
	if v, done, err := a.devpod(w, r, m); done {
		return v, err
	}
	c, x, err := a.find(r, m)
	if err != nil {
		return nil, err
	}
	messages := strings.HasSuffix(r.URL.Path, fleetapi.PathChatMessages)
	if r.Method != http.MethodGet && r.Method != http.MethodDelete && !strings.HasSuffix(r.URL.Path, fleetapi.PathChatRead) {
		if err := a.maySteer(c, m, x); err != nil {
			return nil, err
		}
	}
	switch {
	case strings.HasSuffix(r.URL.Path, fleetapi.PathChatRead):
		return a.readUpto(w, r, m)
	case strings.HasSuffix(r.URL.Path, fleetapi.PathChatStop):
		return a.stop(r, m)
	case r.PathValue("call") != "":
		return a.call(r, m, x)
	case strings.HasSuffix(r.URL.Path, fleetapi.PathChatAnswer):
		return a.answer(w, r, m, x)
	case r.Method == http.MethodDelete && r.URL.Query().Get("remove") == "1":
		if err := m.Remove(x.ID, time.Now()); errors.Is(err, agentchat.ErrGoesOn) {
			return nil, conflict{err}
		} else if err != nil {
			return nil, err
		}
		chatLog("chat: %q removed %s", c.Login, x.ID)
		return map[string]bool{"ok": true}, nil
	case r.Method == http.MethodDelete:
		if err := m.End(x.ID, time.Now()); err != nil {
			return nil, err
		}
		chatLog("chat: %q ended %s", c.Login, x.ID)
		return map[string]bool{"ok": true}, nil
	case r.Method == http.MethodPatch:
		return a.setSubject(w, r, m, x)
	case strings.HasSuffix(r.URL.Path, fleetapi.PathChatSettings):
		return a.setSettings(w, r, m, x)
	case strings.HasSuffix(r.URL.Path, fleetapi.PathChatStream):
		return a.stream(w, r, m, c, x)
	case !messages:
		return fleetapi.ChatSessionOne{ChatSession: a.kind(c, m, x), Question: openQuestion(x)}, nil
	case r.Method == http.MethodGet:
		leave, err := agentReads.enter(c.Login, "reads")
		if err != nil {
			return nil, err
		}
		defer leave()
		return a.read(r, m)
	}
	leave, err := agentWrites.enter(c.Login, "writes")
	if err != nil {
		return nil, err
	}
	defer leave()
	var in fleetapi.ChatSend
	if err := chatBody(w, r, &in); err != nil {
		return nil, err
	}
	if err := chatText(in.Text); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Text) == "" && len(in.Files) == 0 {
		return nil, badRequest{errors.New("text is required")}
	}
	if err := askID(in.ID); err != nil {
		return nil, err
	}
	if in.Fresh {
		if err := m.PodFresh(x.ID); err != nil {
			return nil, err
		}
	}
	// The right is asked again as the message is filed.
	still := func() error {
		c, err := a.now(r)
		if err == nil && !a.may(c, m, x) {
			err = noChat(x.ID)
		}
		if err == nil {
			err = a.maySteer(c, m, x)
		}
		return err
	}
	at := attach.At{Chat: x.ID, Kind: attach.KindChat}
	with, facts, err := a.files.forChat(r, m, x.Profile, at, in.Text, in.Files)
	if err != nil {
		return nil, err
	}
	var id int64
	err = a.files.going(at, with, func() (err error) {
		id, err = m.Send(x.ID, in.Text, writer(r, c), in.ID, time.Now(), still, facts...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "message": strconv.FormatInt(id, 10)}, nil
}

// messages puts ms into an answer, with the cursor after them.
func (a agentChats) messages(m *agentchat.Manager, x agentchat.Chat, ms []ledger.ChatMessage, out fleetapi.ChatMessages) fleetapi.ChatMessages {
	out.Status, _, _ = m.Status(x.ID)
	out.Messages = []fleetapi.ChatMessage{}
	for _, y := range ms {
		out.Cursor = strconv.FormatInt(y.ID, 10)
		out.Messages = append(out.Messages, agentMessage(x, y))
	}
	return out
}

// pageBack is a page from a chat's end, or before a cursor: up to the message it names.
func (a agentChats) pageBack(r *http.Request, m *agentchat.Manager, page chatPage) (any, error) {
	var before int64
	if page.before != "" {
		var err error
		if before, err = strconv.ParseInt(page.before, 10, 64); err != nil || before <= 0 {
			return nil, badPage("before", page.before)
		}
	}
	_, x, err := a.find(r, m)
	if err != nil {
		return nil, err
	}
	older := ""
	if before > 0 {
		there, err := m.HasMessage(x.ID, before)
		if err != nil {
			return nil, err
		}
		if !there {
			return a.messages(m, x, nil, fleetapi.ChatMessages{Older: &older, Anew: true}), nil
		}
	}
	ms, rest, err := m.MessagesUpTo(x.ID, before, page.last)
	if err != nil {
		return nil, err
	}
	if rest > 0 {
		older = strconv.FormatInt(rest, 10)
	}
	out := a.messages(m, x, ms, fleetapi.ChatMessages{Older: &older, Cursor: page.before})
	for i := range out.Messages {
		out.Messages[i].Cursor = out.Messages[i].ID
	}
	return out, nil
}

// writer is who a request's message is from.
func writer(r *http.Request, c *Caller) agentchat.Writer {
	who, _ := r.Context().Value(whoKey{}).(tailnet.Who)
	return agentchat.Writer{Login: c.Login, Device: c.StableID, Shared: who.Shared, Admin: c.Role == string(fleetapi.RoleAdmin), Person: c.Person}
}

func (a agentChats) read(r *http.Request, m *agentchat.Manager) (any, error) {
	wait, err := intParam(r, "wait")
	if err != nil {
		return nil, err
	}
	var after int64
	cursor := r.URL.Query().Get("after")
	if cursor != "" {
		if after, err = strconv.ParseInt(cursor, 10, 64); err != nil || after < 0 {
			return nil, badRequest{fmt.Errorf("after %q: want the cursor of an earlier answer", cursor)}
		}
	}
	page, err := pageOf(r)
	if err != nil {
		return nil, err
	}
	if page.back() {
		return a.pageBack(r, m, page)
	}
	if after > 0 {
		_, x, err := a.find(r, m)
		if err != nil {
			return nil, err
		}
		there, err := m.HasMessage(x.ID, after)
		if err != nil {
			return nil, err
		}
		if !there { // from its beginning, at once
			ms, more, err := m.Messages(x.ID, 0)
			if err != nil {
				return nil, err
			}
			return a.messages(m, x, ms, fleetapi.ChatMessages{More: more, Anew: true}), nil
		}
	}
	end := time.NewTimer(time.Duration(min(max(wait, 0), fleetapi.ChatMaxWait)) * time.Second)
	defer end.Stop()
	for last := wait <= 0; ; {
		changed := m.Changed() // before the look
		_, x, err := a.find(r, m)
		if err != nil {
			return nil, err
		}
		ms, more, err := m.Messages(x.ID, after)
		if err != nil {
			return nil, err
		}
		status, _, _ := m.Status(x.ID)
		if len(ms) > 0 || status == fleetapi.ChatEnded || last {
			return a.messages(m, x, ms, fleetapi.ChatMessages{Cursor: cursor, More: more}), nil
		}
		select {
		case <-changed:
		case <-end.C:
			last = true
		case <-r.Context().Done():
			if err := ended(r.Context()); err != nil {
				return nil, err
			}
			last = true
		}
	}
}

// chatRules are the entries that give a chat's owner its profile, from the device it was started on.
func (g *Groups) chatRules(x agentchat.Chat) (out []allow.Rule) {
	if !g.Config().Profiles[x.Profile].For(x.Owner) {
		return nil
	}
	for _, gr := range g.Of(tailnet.Who{Login: x.Owner, StableID: x.Device, Shared: x.Shared}) {
		for _, r := range gr.Allow {
			if r.API == allow.AgentsChat && allow.Has(r.Profiles, x.Profile) {
				out = append(out, r)
			}
		}
	}
	return out
}

// MayChat says a chat's owner still has the right to it by the groups; an
// admin's is asked of admin. Neither is enough when the profile names its people without them.
func (g *Groups) MayChat(x agentchat.Chat, admin func(stableID string) bool) bool {
	if x.Admin {
		return admin(x.Device) && g.Config().Profiles[x.Profile].For(x.Owner)
	}
	return len(g.chatRules(x)) > 0
}

// ChatTurns are the counts of answers in a day that a chat's owner has for it;
// an admin has none.
func (g *Groups) ChatTurns(x agentchat.Chat) (out []agentchat.Turns) {
	if x.Admin {
		return nil
	}
	for _, r := range g.chatRules(x) {
		out = append(out, agentchat.Turns{Most: r.MaxTurns(), Of: func(profile string) bool { return allow.Has(r.Profiles, profile) }})
	}
	return out
}

// ChatWake says whether a sleeping chat may be open again: as many of its
// owner's may be at once as an entry that gives them its profile has room for.
func (g *Groups) ChatWake(x agentchat.Chat, open []agentchat.Chat) error {
	var rules []allow.Rule
	if !x.Admin { // whose bound is one for all profiles, as when a chat is made
		rules = g.chatRules(x)
	} else if len(open) < fleetapi.ChatMaxOpen {
		return nil
	}
	for _, r := range rules {
		n := 0
		for _, o := range open {
			if allow.Has(r.Profiles, o.Profile) {
				n++
			}
		}
		if n < r.MaxOpen() {
			return nil
		}
	}
	if len(rules) == 0 && !x.Admin { // whether the owner has a right at all is MayChat's to say
		return nil
	}
	return fmt.Errorf("%s has %d chats open, the most there may be: end one, or wait until one sleeps", x.Owner, len(open))
}
