package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/notify"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
)

// Notifications: a person's own inbox, devices and settings, and the one route that sends.

// WithNotify is ops with notifications; groups are customize.yaml's.
func WithNotify(ops Ops, s *notify.Service, groups *Groups) *Notifier {
	n := &Notifier{layer: layer{ops}, svc: s, groups: groups, at: map[string]*presence{}, last: map[string]sawAt{}}
	s.Name = n.nameOf
	s.Known = func(login string) (bool, error) {
		all, err := n.people()
		_, ok := all[strings.ToLower(login)]
		return ok, err
	}
	return n
}

// Notifier knows who there is to tell, and tells them.
type Notifier struct {
	layer
	svc    *notify.Service
	groups *Groups
	holds  held
	send   sync.Mutex // one count of a day's messages at a time

	mu   sync.Mutex
	at   map[string]*presence // by login and chat
	last map[string]sawAt     // by login
}

func notifierOf(ops Ops) *Notifier {
	n, _ := layerOf[*Notifier](ops)
	return n
}

// known is a person the fleet knows, with the rights they have now.
type known struct {
	notify.Person
	as *Caller
}

func (k known) admin() bool { return k.as.Role == string(fleetapi.RoleAdmin) }

// uses says the person may ask something of an extension.
func (k known) uses(extension string) bool {
	e, ok := ext.Find(extension)
	return ok && (k.admin() || slices.ContainsFunc(e.APIs, func(a ext.API) bool { return len(k.as.rules(a.Name)) > 0 }))
}

// people are all who have a tagged device or are in a group now, by login. One who signed in once and has no right any
// more is none of them.
func (n *Notifier) people() (map[string]known, error) {
	l, err := n.AccessList()
	if err != nil {
		return nil, err
	}
	saw, err := n.svc.DB.NotifyPeople()
	if err != nil {
		return nil, err
	}
	whos := map[string]tailnet.Who{}
	role := map[string]string{}
	for _, d := range l.Devices {
		login := strings.ToLower(d.Login)
		if login == "" || d.Role == "" {
			continue
		}
		whos[login] = tailnet.Who{Login: login}
		if role[login] != string(fleetapi.RoleAdmin) {
			role[login] = string(d.Role)
		}
	}
	for _, g := range n.groups.now() {
		for _, login := range g.Logins {
			whos[strings.ToLower(login)] = tailnet.Who{Login: strings.ToLower(login)}
		}
	}
	for _, p := range saw {
		whos[p.Login] = tailnet.Who{Login: p.Login, Name: p.Name, StableID: p.StableID, Shared: p.Shared}
	}
	out := map[string]known{}
	for login, w := range whos {
		grants := n.groups.Of(w)
		if role[login] == "" && len(grants) == 0 {
			continue
		}
		c := &Caller{Login: login, Name: w.Name, Role: role[login], StableID: w.StableID, Groups: grants, Named: true}
		if c.Role == "" {
			c.Role = string(fleetapi.RoleGroup)
		}
		p := notify.Person{Login: login, Name: w.Name}
		if strings.Contains(login, "@") {
			p.Email = login
		}
		out[login] = known{p, c}
	}
	return out, nil
}

func (n *Notifier) nameOf(login string) string {
	l, err := n.svc.DB.NotifyPeople()
	if err != nil {
		return ""
	}
	if i := slices.IndexFunc(l, func(p ledger.NotifyPerson) bool { return strings.EqualFold(p.Login, login) }); i >= 0 {
		return l[i].Name
	}
	return ""
}

// me is who asks about their own notifications: a person, never a token.
func (n *Notifier) me(r *http.Request) (*Caller, error) {
	if n == nil {
		return nil, notFound{errors.New("this fleetd has no notifications (it needs tailnet: in fleet.yaml)")}
	}
	c := callerOf(r)
	if c == nil || c.Login == "" {
		return nil, forbidden{errors.New("notifications are a person's own: ask from their device on the tailnet, not with a token")}
	}
	if err := n.saw(c); err != nil {
		return nil, err
	}
	return c, nil
}

// saw files who a caller is, for others to find them by name: at once when it is new, else once an hour.
func (n *Notifier) saw(c *Caller) error {
	p := ledger.NotifyPerson{Login: strings.ToLower(c.Login), Name: c.Name, StableID: c.StableID, Shared: c.Shared}
	n.mu.Lock()
	was, ok := n.last[p.Login]
	n.mu.Unlock()
	if ok && was.p == p && time.Since(was.at) < time.Hour {
		return nil
	}
	if err := n.svc.DB.SawPerson(p, time.Now()); err != nil {
		return err
	}
	n.mu.Lock()
	n.last[p.Login] = sawAt{p, time.Now()}
	n.mu.Unlock()
	return nil
}

type sawAt struct {
	p  ledger.NotifyPerson
	at time.Time
}

func notifyErr(err error) error {
	if errors.Is(err, notify.ErrBad) {
		return badRequest{err}
	}
	return err
}

func notifyRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), long func(func(http.ResponseWriter, *http.Request) (any, error)) func(http.ResponseWriter, *http.Request) (any, error), ops Ops) {
	n := notifierOf(ops)
	own := func(pattern string, h func(w http.ResponseWriter, r *http.Request, c *Caller) (any, error)) {
		route(pattern, func(w http.ResponseWriter, r *http.Request) (any, error) {
			c, err := n.me(r)
			if err != nil {
				return nil, err
			}
			v, err := h(w, r, c)
			return v, notifyErr(err)
		}, full, guest, member)
	}
	own("GET "+fleetapi.PathNotifyDevices, func(_ http.ResponseWriter, _ *http.Request, c *Caller) (any, error) {
		return n.svc.Devices(c.Login)
	})
	own("POST "+fleetapi.PathNotifyDevices, func(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
		var in fleetapi.NotifyRegister
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return n.svc.Register(c.Login, in)
	})
	own("DELETE "+fleetapi.PathNotifyDevices+"/{id}", func(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
		was, err := n.svc.DB.DropNotifyDevice(c.Login, r.PathValue("id"))
		if err == nil && !was {
			err = notFound{errors.New("no such device of yours")}
		}
		return map[string]bool{"ok": true}, err
	})
	route("GET "+fleetapi.PathNotifications, long(live(func(w http.ResponseWriter, r *http.Request) (any, error) {
		c, err := n.me(r)
		if err != nil {
			return nil, err
		}
		var before int64
		if q := r.URL.Query().Get("before"); q != "" {
			if before, err = strconv.ParseInt(q, 10, 64); err != nil || before < 1 {
				return nil, badRequest{fmt.Errorf("before %q: want a notification's id", q)}
			}
		}
		return heldUntilNew(w, r, &n.holds, c.Login, "inboxes", n.svc.DB.NotificationsChanged, func() (any, error) {
			return n.svc.Inbox(c.Login, before, n.nameOf)
		})
	})), full, guest, member)
	own("POST "+fleetapi.PathNotifyRead, func(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
		var in fleetapi.NotifyRead
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if len(in.IDs) == 0 && in.Upto < 1 || len(in.IDs) > 500 {
			return nil, badRequest{errors.New("say which: ids (at most 500), or upto")}
		}
		if err := n.svc.DB.ReadNotifications(c.Login, in.IDs, in.Upto, time.Now()); err != nil {
			return nil, err
		}
		return n.svc.Inbox(c.Login, 0, n.nameOf)
	})
	own("GET "+fleetapi.PathNotifySettings, func(_ http.ResponseWriter, _ *http.Request, c *Caller) (any, error) {
		return n.svc.Settings(c.Login)
	})
	own("PUT "+fleetapi.PathNotifySettings, func(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
		var in fleetapi.NotifySettings
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return n.svc.SetSettings(c.Login, in)
	})
	route("POST "+fleetapi.PathNotifySend, func(w http.ResponseWriter, r *http.Request) (any, error) {
		return n.message(w, r, nil)
	}, fullOnly...)
}

// heldUntilNew answers what look returns, with an ETag; a request that has it already waits until it changes, as long as ?wait= says.
func heldUntilNew(w http.ResponseWriter, r *http.Request, holds *held, login, what string, changed func() <-chan struct{}, look func() (any, error)) (any, error) {
	var wait time.Duration
	if q := r.URL.Query().Get("wait"); q != "" {
		var err error
		if wait, err = time.ParseDuration(q); err != nil || wait < 0 {
			return nil, badRequest{fmt.Errorf("wait %q: want e.g. 50s", q)}
		}
	}
	has := r.Header.Get("If-None-Match")
	if wait > 0 && has != "" {
		leave, err := holds.enter(login, what)
		if err != nil {
			return nil, err
		}
		defer leave()
	}
	until := time.NewTimer(min(wait, fleetapi.ApprovalsMaxWait))
	defer until.Stop()
	again := time.NewTicker(heldLook)
	defer again.Stop()
	for {
		moved := changed() // before the look, so that nothing falls between the two
		out, err := look()
		if err != nil {
			return nil, err
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(b)
		tag := `"` + hex.EncodeToString(sum[:12]) + `"`
		if tag != has {
			w.Header().Set("ETag", tag)
			return out, nil
		}
		select {
		case <-moved:
		case <-again.C:
		case <-until.C:
			w.Header().Set("ETag", tag)
			w.WriteHeader(http.StatusNotModified)
			return streamed{}, nil
		case <-r.Context().Done():
			return nil, context.Cause(r.Context())
		}
	}
}

// heldLook is how often a held request looks by itself: for what changes with time, and for rights that changed.
const heldLook = 10 * time.Second

// message is POST /v1/notifications/send: by the operator's side to anybody, by a member to whom notify.send lets them.
func (n *Notifier) message(_ http.ResponseWriter, r *http.Request, c *Caller) (any, error) {
	if n == nil {
		return nil, notFound{errors.New("this fleetd has no notifications (it needs tailnet: in fleet.yaml)")}
	}
	var in fleetapi.NotifySend
	if err := body(r, &in); err != nil {
		return nil, err
	}
	if (in.To == "") == (in.Group == "") {
		return nil, badRequest{errors.New("say whom: to (a login, an email or a name) or group, not both")}
	}
	note := notify.Note{Kind: fleetapi.NotifyMessage, Title: in.Title, Body: in.Body, Link: in.Link}
	if who := callerOf(r); who != nil {
		note.Sender = strings.ToLower(who.Login)
	}
	if err := note.Check(); err != nil {
		return nil, notifyErr(err)
	}
	if in.Dedupe != "" {
		note.Key = "send:" + note.Sender + ":" + in.Dedupe
	}
	all, err := n.people()
	if err != nil {
		return nil, err
	}
	day := 0
	if c != nil { // whom they may not write to is not there for them
		rules := c.rules(allow.NotifySend)
		for login, p := range all {
			if !slices.ContainsFunc(rules, func(x ruled) bool { return reaches(x.Rule, p) }) {
				delete(all, login)
			}
		}
		for _, x := range rules {
			day = max(day, x.MaxDay())
		}
	}
	var to []notify.Person
	if in.Group != "" {
		for _, p := range all {
			if p.Login != note.Sender && slices.ContainsFunc(p.as.Groups, func(g Grant) bool { return g.Name == in.Group }) {
				to = append(to, p.Person)
			}
		}
	} else {
		var l []notify.Person
		for _, p := range all {
			l = append(l, p.Person)
		}
		to = notify.Find(l, in.To)
	}
	slices.SortFunc(to, func(a, b notify.Person) int { return strings.Compare(a.Login, b.Login) })
	switch {
	case len(to) == 0:
		who := "person %q"
		if in.Group != "" {
			who = "group %q with somebody in it"
		}
		return fleetapi.NotifyResult{Outcome: fleetapi.NotifyUnknown, Text: fmt.Sprintf("No "+who+" is known here that you may write to. Nothing was sent.", in.To+in.Group)}, nil
	case in.Group == "" && len(to) > 1:
		out := fleetapi.NotifyResult{Outcome: fleetapi.NotifySeveral}
		var names []string
		for _, p := range to {
			out.Fits = append(out.Fits, p.Shown())
			names = append(names, shownAs(p))
		}
		out.Text = fmt.Sprintf("%q fits %d people: %s. Nothing was sent: ask which one is meant, then send it to that login.", in.To, len(to), strings.Join(names, ", "))
		return out, nil
	}
	n.send.Lock()
	defer n.send.Unlock()
	if c != nil {
		sent, err := n.svc.DB.SentSince(note.Sender, time.Now().Add(-24*time.Hour))
		if err != nil {
			return nil, err
		}
		if sent+len(to) > day {
			return nil, tooMany{fmt.Errorf("%s sent %d messages in 24 hours, and %s lets them send %d: this would be %d more", c.Login, sent, allow.NotifySend, day, len(to))}
		}
	}
	logins := make([]string, len(to))
	for i, p := range to {
		logins[i] = p.Login
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
	defer cancel()
	told, err := n.svc.Tell(ctx, logins, note)
	if err != nil {
		return nil, notifyErr(err)
	}
	out := fleetapi.NotifyResult{Outcome: fleetapi.NotifySent}
	var words []string
	for _, p := range to {
		t := told[p.Login]
		out.To = append(out.To, fleetapi.NotifyTo{Person: p.Shown(), Devices: t.Devices, Why: t.Why})
		if t.Devices > 0 {
			words = append(words, fmt.Sprintf("%s: handed to the push service for %d device(s), and in the app's inbox.", shownAs(p), t.Devices))
		} else {
			words = append(words, fmt.Sprintf("%s: only in the app's inbox, on no device: %s.", shownAs(p), t.Why))
		}
	}
	out.Text = strings.Join(words, "\n")
	return out, nil
}

func reaches(r allow.Rule, p known) bool {
	if len(r.Groups) == 0 {
		return true
	}
	return slices.ContainsFunc(p.as.Groups, func(g Grant) bool { return allow.Has(r.Groups, g.Name) })
}

func shownAs(p notify.Person) string {
	if p.Name == "" {
		return p.Login
	}
	return p.Name + " (" + p.Login + ")"
}

// presence is a person at one of their chats.
type presence struct {
	open int
	left time.Time
}

// awayAfter is how long after the last look at a chat its person is away.
const awayAfter = 30 * time.Second

// looks counts a request about one chat as its person being there, until the returned func.
func (n *Notifier) looks(r *http.Request) func() {
	c := callerOf(r)
	if n == nil || c == nil || c.Login == "" {
		return func() {}
	}
	if err := n.saw(c); err != nil && n.svc.Log != nil {
		n.svc.Log("notifications: ledger: %v", err)
	}
	rest, ok := strings.CutPrefix(r.URL.Path, fleetapi.PathChat+"/")
	id, _, _ := strings.Cut(rest, "/")
	if !ok || id == "" {
		return func() {}
	}
	key := strings.ToLower(c.Login) + "\n" + id
	n.mu.Lock()
	defer n.mu.Unlock()
	for k, p := range n.at { // so that it does not grow
		if p.open == 0 && time.Since(p.left) > awayAfter {
			delete(n.at, k)
		}
	}
	p := n.at[key]
	if p == nil {
		p = &presence{}
		n.at[key] = p
	}
	p.open++
	return func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		p.open--
		p.left = time.Now()
	}
}

func (n *Notifier) isAt(login, chat string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	p := n.at[strings.ToLower(login)+"\n"+chat]
	return p != nil && (p.open > 0 || time.Since(p.left) < awayAfter)
}

// ---- what is told by itself ----

// NoticeSources is what the notices are made of, on fleetd's side.
type NoticeSources interface {
	ApprovalOps
	Unanswered() ([]ledger.Question, error)
}

// ChatAnswers is one chat of a person's with an agent: how many messages of theirs have an answer.
type ChatAnswers struct {
	ID, Owner, Title string
	Answered         int64
}

// Notices tells people what the fleet has for them.
type Notices struct {
	N    *Notifier
	Of   NoticeSources
	Desk interface { // nil: no desk
		List(ctx context.Context, lines int) (fleetapi.DeskList, error)
	}
	Chats func() []ChatAnswers // nil: none
	Log   func(format string, args ...any)

	watch    *agentWatch
	answered map[string]int64     // by chat
	done     map[string]time.Time // by session of the desk
	told     map[string]bool      // by login and key
}

const (
	noticesEvery = 5 * time.Second
	// callPatience is how long the orchestrator has for a tool call of an agent before people are told of it.
	callPatience = 30 * time.Second
)

// Run looks until ctx ends.
func (x *Notices) Run(ctx context.Context) {
	t := time.NewTicker(noticesEvery)
	defer t.Stop()
	for {
		moved := x.Of.ApprovalsChanged()
		if err := x.Look(ctx, time.Now()); err != nil && ctx.Err() == nil {
			x.Log("notifications: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-moved:
		}
	}
}

// Look tells what is new now, and ends what is over.
func (x *Notices) Look(ctx context.Context, now time.Time) error {
	all, err := x.N.people()
	if err != nil {
		return err
	}
	if len(x.told) > 10000 { // the ledger has it too
		x.told = nil
	}
	return errors.Join(x.approvals(all, now), x.questions(ctx, all, now), x.answers())
}

func (x *Notices) tell(login string, note notify.Note) error {
	k := strings.ToLower(login) + "\n" + note.Key
	if x.told[k] {
		return nil
	}
	if err := x.N.svc.Notify([]string{login}, note); err != nil {
		return err
	}
	if x.told == nil {
		x.told = map[string]bool{}
	}
	x.told[k] = true
	return nil
}

// settle ends what was told under a prefix and is not open any more.
func (x *Notices) settle(prefix string, open map[string]bool) error {
	keys, err := x.N.svc.DB.WaitingKeys(prefix)
	for _, k := range keys {
		if !open[k] {
			err = errors.Join(err, x.N.svc.Settle(k))
		}
	}
	return err
}

func (x *Notices) approvals(all map[string]known, now time.Time) error {
	l, err := x.Of.ApprovalsSince(now)
	if err != nil {
		return err
	}
	open := map[string]bool{}
	for _, a := range l {
		if a.State != ledger.Pending {
			continue
		}
		key := fmt.Sprintf("approval:%d", a.ID)
		open[key] = true
		if a.Kind == ledger.ApprovalKarmax && now.Sub(a.At) < callPatience {
			continue
		}
		for login, p := range all {
			s := approvalSight{desk: x.Of, member: p.as}
			s.who.Login, s.who.Name = p.Login, p.Name
			if p.admin() {
				s.member, s.who.Operator = nil, true
			}
			if !s.given(allow.ApprovalsView, a) {
				continue
			}
			item := s.item(a)
			if !item.MayDecide {
				continue
			}
			note := notify.Note{Kind: fleetapi.NotifyApproval, Key: key, Link: fmt.Sprintf("/approvals/%d", a.ID), Body: item.Title}
			switch a.Kind {
			case ledger.ApprovalKarmax:
				note.Title = a.Agent + " waits for an approval"
			case ledger.ApprovalView:
				note.Title, note.Body = "Project "+a.Project+" waits for an approval to run a command", "" // no command in a push
			default:
				note.Title = "Project " + a.Project + " waits for an approval"
			}
			err = errors.Join(err, x.tell(login, short(note)))
		}
	}
	return errors.Join(err, x.settle("approval:", open))
}

func (x *Notices) questions(ctx context.Context, all map[string]known, now time.Time) error {
	qs, err := x.Of.Unanswered()
	if err != nil {
		return err
	}
	open := map[string]bool{}
	for _, q := range qs {
		key := fmt.Sprintf("question:%d", q.ID)
		open[key] = true
		// One asked of the operator or a session of theirs is the admins'; one of another agent's or of a person is not.
		operators := q.Assigner == "" || q.Assigner == ledger.Operator
		for login, p := range all {
			if ledger.OwnedBy(q.Assigner, login) || operators && p.admin() || x.steers(p, q, now) {
				err = errors.Join(err, x.tell(login, short(notify.Note{Kind: fleetapi.NotifyQuestion, Key: key, Title: q.Agent + " asks a question", Body: q.Text})))
			}
		}
	}
	err = errors.Join(err, x.settle("question:", open))
	if x.Desk == nil {
		return err
	}
	l, lerr := x.Desk.List(ctx, 0)
	if lerr != nil {
		return errors.Join(err, lerr)
	}
	open = map[string]bool{}
	for _, s := range l.Sessions {
		if !s.AskedAt.IsZero() {
			key := fmt.Sprintf("asked:%s:%d", s.Name, s.AskedAt.Unix())
			open[key] = true
			for login, p := range all {
				if strings.EqualFold(s.Owner, login) || s.Owner == "" && (p.admin() || p.as.chat().may(chatAnswer, s) == nil) {
					err = errors.Join(err, x.tell(login, short(notify.Note{Kind: fleetapi.NotifyQuestion, Key: key, Title: "A session waits for your answer", Body: sessionTitle(s), Link: "/chat/" + s.Name})))
				}
			}
		}
		if s.Owner == "" || s.Note == nil || s.Note.Kind != fleetapi.NoteDone {
			continue
		}
		was, seen := x.done[s.Name]
		if x.done == nil {
			x.done = map[string]time.Time{}
		}
		x.done[s.Name] = s.Note.At
		if seen && s.Note.At.After(was) {
			err = errors.Join(err, x.answer(s.Owner, s.Name, sessionTitle(s), s.Note.At.Unix()))
		} else if !seen && time.Since(s.Note.At) < 2*noticesEvery {
			err = errors.Join(err, x.answer(s.Owner, s.Name, sessionTitle(s), s.Note.At.Unix()))
		}
	}
	return errors.Join(err, x.settle("asked:", open))
}

// steers says a person may answer an agent's question by agents.steer: just when the agent's own page lets them write to
// it about that task.
func (x *Notices) steers(p known, q ledger.Question, now time.Time) bool {
	if len(p.as.rules(allow.AgentsSteer)) == 0 {
		return false
	}
	if x.watch == nil {
		x.watch = &agentWatch{ops: x.N.Ops, plans: &boardPlans{ops: x.N.Ops}}
	}
	v, err := x.watch.see(p.as, q.Agent, now)
	return err == nil && v.task == q.Task && slices.Contains(v.Can, fleetapi.CanWrite)
}

func (x *Notices) answers() error {
	var err error
	if x.Chats != nil {
		now := map[string]int64{}
		for _, c := range x.Chats() {
			now[c.ID] = c.Answered
			if was, seen := x.answered[c.ID]; c.Answered > was && (seen || x.answered != nil) {
				err = errors.Join(err, x.answer(c.Owner, c.ID, c.Title, c.Answered))
			}
		}
		x.answered = now
	}
	// What its person looks at is read.
	keys, kerr := x.N.svc.DB.WaitingKeys("answer:")
	for _, k := range keys {
		if p := strings.SplitN(k, ":", 4); len(p) == 4 && x.N.isAt(p[3], p[1]) {
			err = errors.Join(err, x.N.svc.Settle(k))
		}
	}
	return errors.Join(err, kerr)
}

// answer tells a chat's person of its answer, when they are not looking at it.
func (x *Notices) answer(owner, id, title string, nth int64) error {
	if owner == "" || x.N.isAt(owner, id) {
		return nil
	}
	return x.tell(owner, short(notify.Note{Kind: fleetapi.NotifyAnswer, Key: fmt.Sprintf("answer:%s:%d:%s", id, nth, strings.ToLower(owner)),
		Title: "A chat of yours has answered", Body: title, Link: "/chat/" + id}))
}

func sessionTitle(s fleetapi.DeskSession) string {
	for _, t := range []string{s.Label, s.Title} {
		if t != "" {
			return t
		}
	}
	return s.Name
}

// short cuts a note to what the sender takes.
func short(n notify.Note) notify.Note {
	cut := func(s string, most int) string {
		if r := []rune(s); len(r) > most {
			return string(r[:most-1]) + "…"
		}
		return s
	}
	n.Title, n.Body = cut(n.Title, 120), cut(n.Body, 1000)
	return n
}

// NotifyChange tells logins that something of theirs changed: an extension's. Who is not known here, or
// may not use that extension now, is left out.
func (n *Notifier) NotifyChange(from string, to []string, title, body, link, key string) error {
	all, err := n.people()
	if err != nil {
		return err
	}
	var logins []string
	for _, login := range to {
		if p, ok := all[strings.ToLower(login)]; ok && p.uses(from) {
			logins = append(logins, login)
		}
	}
	if key != "" {
		key = "x:" + from + ":" + key
	}
	return n.svc.Notify(logins, notify.Note{Kind: fleetapi.NotifyChange, Title: title, Body: body, Link: link, Key: key})
}
