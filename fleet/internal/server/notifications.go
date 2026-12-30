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
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/notify"
	"github.com/MelloB1989/karmax/fleet/internal/tailnet"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// Notifications: a person's own inbox, devices and settings, and the one route that sends.

// WithNotify is ops with notifications; groups are customize.yaml's.
func WithNotify(ops Ops, s *notify.Service, groups *Groups) *Notifier {
	n := &Notifier{layer: layer{ops}, svc: s, groups: groups, at: map[string]*presence{}, last: map[string]sawAt{}}
	s.Name = n.nameOf
	s.Known = func(d notify.Device) (bool, error) {
		c, err := n.device(d)
		return c != nil, err
	}
	s.Shows = func(ctx context.Context, d notify.Device, l []ledger.Notification) (may, unsure []ledger.Notification, err error) {
		c, err := n.device(d)
		if c == nil || err != nil { // it had a right when Known was asked: the next look says
			return nil, l, err
		}
		return n.shows(ctx, c, l)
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
	// What the desk and the agents had at the last look, by session and by chat: nil before the first.
	sessions map[string]fleetapi.DeskSession
	chats    map[string]ChatAnswers
	requests *Requests
	reads    ExtensionReads

	watchOnce sync.Once
	watch     *agentWatch
}

// ExtensionReads asks an extension which of its notices, by their keys, a person may read now.
type ExtensionReads func(ctx context.Context, extension string, p ext.Person, keys []string) ([]string, error)

// AskExtensions sets who asks the extensions; before that none answers.
func (n *Notifier) AskExtensions(f ExtensionReads) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.reads = f
}

func notifierOf(ops Ops) *Notifier {
	n, _ := layerOf[*Notifier](ops)
	return n
}

// known is a person the fleet knows, as they are on each of their devices, with the rights that each has now.
type known struct {
	notify.Person
	as []*Caller
}

func (k known) any(may func(c *Caller) bool) bool { return slices.ContainsFunc(k.as, may) }

// in says the person is in a group.
func (k known) in(groups []string) bool {
	return k.any(func(c *Caller) bool {
		return slices.ContainsFunc(c.Groups, func(g Grant) bool { return allow.Has(groups, g.Name) })
	})
}

func ofAdmin(c *Caller) bool { return c.Role == string(fleetapi.RoleAdmin) && !c.Own }

// uses says a caller may ask something of an extension.
func (c *Caller) uses(extension string) bool {
	e, ok := ext.Find(extension)
	return ok && (ofAdmin(c) || slices.ContainsFunc(e.APIs, func(a ext.API) bool { return len(c.rules(a.Name)) > 0 }))
}

// as is a login on one device with the rights it has now, nil when it has none. tags are the tagged devices by StableID.
func (n *Notifier) as(w tailnet.Who, tags map[string]fleetapi.Device) *Caller {
	c := &Caller{Login: w.Login, Name: w.Name, StableID: w.StableID, Shared: w.Shared, Groups: n.groups.Of(w), Named: true}
	if d, ok := tags[w.StableID]; ok && strings.EqualFold(d.Login, w.Login) {
		c.Role, c.Device = string(d.Role), d.Name
		if d.Role == fleetapi.RoleGuest {
			c.Lent = d.Agents
		}
	}
	if c.Role == "" && len(c.Groups) > 0 {
		c.Role = string(fleetapi.RoleGroup)
	}
	if c.Role == "" {
		return nil
	}
	return c
}

func (n *Notifier) tags() (map[string]fleetapi.Device, error) {
	l, err := n.AccessList()
	if err != nil {
		return nil, err
	}
	out := map[string]fleetapi.Device{}
	for _, d := range l.Devices {
		out[d.StableID] = d
	}
	return out, nil
}

// device is as for a device that takes notifications.
func (n *Notifier) device(d notify.Device) (*Caller, error) {
	tags, err := n.tags()
	if err != nil {
		return nil, err
	}
	return n.as(tailnet.Who{Login: d.Login, Name: n.nameOf(d.Login), StableID: d.ID, Shared: d.Shared}, tags), nil
}

// people are all who have a tagged device or are in a group now, by login. One who signed in once and has no right any
// more is none of them.
func (n *Notifier) people() (map[string]known, error) {
	tags, err := n.tags()
	if err != nil {
		return nil, err
	}
	saw, err := n.svc.DB.NotifyPeople()
	if err != nil {
		return nil, err
	}
	phones, err := n.svc.DB.NotifyDevices("")
	if err != nil {
		return nil, err
	}
	name := map[string]string{}
	whos := map[string]map[string]tailnet.Who{} // by login and StableID
	add := func(login, device string, shared bool) {
		login = strings.ToLower(login)
		if login == "" {
			return
		}
		if whos[login] == nil {
			// Whom a group names has its rights on any device, one of another tailnet too.
			whos[login] = map[string]tailnet.Who{"": {Login: login, Shared: true}}
		}
		if device != "" {
			whos[login][device] = tailnet.Who{Login: login, StableID: device, Shared: shared}
		}
	}
	for _, d := range tags {
		add(d.Login, d.StableID, false)
	}
	for _, g := range n.groups.now() {
		for _, login := range g.Logins {
			add(login, "", true)
		}
	}
	for _, p := range saw {
		name[p.Login] = n.named(p.Login, p.Name)
		add(p.Login, p.StableID, p.Shared)
	}
	for _, d := range phones {
		add(d.Login, d.StableID, d.Shared)
	}
	out := map[string]known{}
	for login, on := range whos {
		k := known{Person: notify.Person{Login: login, Name: name[login]}}
		if strings.Contains(login, "@") {
			k.Email = login
		}
		for _, w := range on {
			w.Name = name[login]
			if c := n.as(w, tags); c != nil {
				k.as = append(k.as, c)
			}
		}
		if len(k.as) > 0 {
			out[login] = k
		}
	}
	return out, nil
}

// ---- what a device may read ----

const changedAlone = "Something changed" // a notice of an extension that does not say who may read it

// shows are those of a login's notifications that c, one device of theirs, may read now, and those of which fleetd
// cannot say it before its next look at the sessions.
func (n *Notifier) shows(ctx context.Context, c *Caller, l []ledger.Notification) (out, unsure []ledger.Notification, err error) {
	now := time.Now()
	may := map[string]bool{}   // of the keys "x:<extension>:<key>"
	asked := map[string]bool{} // the extensions that answered
	keys := map[string][]string{}
	for _, x := range l {
		if from, key, ok := changeKey(x); ok && c.uses(from) {
			keys[from] = append(keys[from], key)
		}
	}
	n.mu.Lock()
	reads := n.reads
	n.mu.Unlock()
	for from, ks := range keys {
		if reads == nil {
			break
		}
		still, err := reads(ctx, from, personAs(c), ks)
		if err != nil {
			continue
		}
		asked[from] = true
		for _, k := range still {
			may["x:"+from+":"+k] = true
		}
	}
	people := sync.OnceValues(n.people)
	for _, x := range l {
		ok, err := false, error(nil)
		id := ledger.RequestOf(x.Key)
		if id != 0 {
			ok, err = n.showsRequest(ctx, c, id, people)
		}
		switch kind := x.Kind; {
		case id != 0:
		case ledger.IsReminder(x.Key):
			ok, err = n.showsReminder(ctx, c, &x, people)
		case kind == fleetapi.NotifyMessage:
			ok = true
		case kind == fleetapi.NotifyApproval:
			ok, err = n.showsApproval(c, x.Key)
		case kind == fleetapi.NotifyQuestion:
			ok, err = n.showsQuestion(c, x.Key, now)
		case kind == fleetapi.NotifyAnswer:
			ok, err = n.showsAnswer(c, x.Key)
		case kind == fleetapi.NotifyChange && isTerminalNotice(x.Key):
			ok = ofAdmin(c)
		case kind == fleetapi.NotifyChange:
			if strings.HasPrefix(x.Key, queueKeys) || strings.HasPrefix(x.Key, hungKeys) { // of their own message, and it names nothing
				ok = true
			} else if from, _, is := changeKey(x); is && c.uses(from) {
				if ok = may[x.Key]; !asked[from] {
					ok, x.Title, x.Body, x.Link = true, changedAlone, "", ""
				}
			}
		}
		switch {
		case errors.Is(err, errNotLooked):
			unsure = append(unsure, x)
		case err != nil:
			return nil, nil, err
		case ok:
			out = append(out, x)
		}
	}
	return out, unsure, nil
}

// changeKey takes an extension's notice apart.
func changeKey(x ledger.Notification) (extension, key string, ok bool) {
	rest, ok := strings.CutPrefix(x.Key, "x:")
	if !ok || x.Kind != fleetapi.NotifyChange {
		return "", "", false
	}
	return strings.Cut(rest, ":")
}

// numbered is the number of a key with this beginning.
func numbered(key, prefix string) (int64, bool) {
	rest, ok := strings.CutPrefix(key, prefix)
	id, err := strconv.ParseInt(rest, 10, 64)
	return id, ok && err == nil
}

func (n *Notifier) showsApproval(c *Caller, key string) (bool, error) {
	id, ok := numbered(key, "approval:")
	desk, err := opsAs[ApprovalOps](n.Ops)
	if !ok || err != nil {
		return false, err
	}
	if ledger.OfAssistant(id) { // by kind alone, so that it is known while the assistant is away
		return sightOf(desk, c).given(allow.ApprovalsView, anyOfAssistant), nil
	}
	a, err := desk.ApprovalByID(id)
	if errors.Is(err, daemon.ErrNoTask) {
		return false, nil
	}
	return err == nil && sightOf(desk, c).given(allow.ApprovalsView, a), err
}

func (n *Notifier) showsQuestion(c *Caller, key string, now time.Time) (bool, error) {
	if rest, ok := strings.CutPrefix(key, stuckKeys); ok {
		name := rest[:max(0, strings.LastIndex(rest, ":"))]
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.sessions == nil {
			return false, errNotLooked
		}
		s, there := n.sessions[name]
		return there && frees(c, s), nil
	}
	if rest, ok := strings.CutPrefix(key, lostKeys); ok {
		name := rest[:max(0, strings.LastIndex(rest, ":"))]
		n.mu.Lock()
		defer n.mu.Unlock()
		if n.sessions == nil {
			return false, errNotLooked
		}
		if s, there := n.sessions[name]; there {
			return frees(c, s), nil
		}
		return ofAdmin(c), nil
	}
	if rest, ok := strings.CutPrefix(key, "asked:"); ok {
		name := rest[:max(0, strings.LastIndex(rest, ":"))]
		n.mu.Lock()
		s, there := n.sessions[name]
		looked := n.sessions != nil
		n.mu.Unlock()
		if !looked {
			return false, errNotLooked
		}
		return there && asksThem(c, s), nil
	}
	if strings.HasPrefix(key, adriftKeys) {
		return ofAdmin(c), nil
	}
	id, ok := numbered(key, "question:")
	of, err := opsAs[NoticeSources](n.Ops)
	if !ok || err != nil || !of.AgentQuestionsToPeople() {
		return false, err
	}
	q, err := of.Question(id)
	if errors.Is(err, daemon.ErrNoTask) {
		return false, nil
	}
	return err == nil && n.asks(c, q, now), err
}

func (n *Notifier) showsAnswer(c *Caller, key string) (bool, error) {
	p := strings.SplitN(key, ":", 4) // answer:<chat>:<nth>:<owner>
	if len(p) != 4 {
		return false, nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if x, ok := n.chats[p[1]]; ok {
		return chatsWith(c, x), nil
	}
	if s, ok := n.sessions[p[1]]; ok {
		return c.chat().may(custom.ChatView, s) == nil, nil
	}
	if n.chats == nil || n.sessions == nil {
		return false, errNotLooked
	}
	return false, nil
}

var errNotLooked = errors.New("fleetd has not looked at the sessions yet")

// asks says c may answer an agent's question: they gave the task, or it was asked of the operator and c is an admin, or
// agents.steer lets them.
func (n *Notifier) asks(c *Caller, q ledger.Question, now time.Time) bool {
	// One asked of the operator or a session of theirs is the admins'; one of another agent's or of a person is not.
	operators := q.Assigner == "" || q.Assigner == ledger.Operator
	return ledger.OwnedBy(q.Assigner, c.Login) || operators && ofAdmin(c) || n.steers(c, q, now)
}

// steers says c may answer an agent's question by agents.steer: just when the agent's own page lets them write to it
// about that task.
func (n *Notifier) steers(c *Caller, q ledger.Question, now time.Time) bool {
	if len(c.rules(allow.AgentsSteer)) == 0 {
		return false
	}
	n.watchOnce.Do(func() { n.watch = &agentWatch{ops: n.Ops, plans: &boardPlans{ops: n.Ops}} })
	v, err := n.watch.see(c, q.Agent, now)
	return err == nil && v.task == q.Task && slices.Contains(v.Can, fleetapi.CanWrite)
}

// asksThem says a session's question is for c: whose session it is, else who may answer it.
func asksThem(c *Caller, s fleetapi.DeskSession) bool {
	if s.Owner != "" && !strings.EqualFold(s.Owner, c.Login) {
		return false
	}
	return c.chat().may(chatAnswer, s) == nil
}

// chatsWith says c may open a chat of their own with an agent.
func chatsWith(c *Caller, x ChatAnswers) bool {
	return strings.EqualFold(x.Owner, c.Login) && (ofAdmin(c) ||
		slices.ContainsFunc(c.rules(allow.AgentsChat), func(r ruled) bool { return allow.Has(r.Profiles, x.Profile) }))
}

func (n *Notifier) nameOf(login string) string {
	l, err := n.svc.DB.NotifyPeople()
	if err != nil {
		return ""
	}
	name := ""
	if i := slices.IndexFunc(l, func(p ledger.NotifyPerson) bool { return strings.EqualFold(p.Login, login) }); i >= 0 {
		name = l[i].Name
	}
	return n.named(login, name)
}

// named is a login's name as a session is told it: customize.yaml's people: before the one that Tailscale has. "" for none.
func (n *Notifier) named(login, name string) string {
	return shownName(who.Of(n.groups.Config().People, login, name, who.Guest, ""), "")
}

// shownName is a person's name where there is one, else or.
func shownName(p who.Person, or string) string {
	if p.Name == "" {
		return or
	}
	name, _ := p.Shown()
	return name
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

func (n *Notifier) showsTo(ctx context.Context, c *Caller) notify.Shows {
	return func(l []ledger.Notification) (may, unsure []ledger.Notification, err error) {
		return n.shows(ctx, c, l)
	}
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
		return n.svc.Register(notify.Device{Login: c.Login, ID: c.StableID, Shared: c.Shared}, in)
	})
	own("DELETE "+fleetapi.PathNotifyDevices, func(_ http.ResponseWriter, r *http.Request, _ *Caller) (any, error) {
		var in fleetapi.NotifyForget
		if err := body(r, &in); err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, n.svc.Forget(in.Token)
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
			now := callerOf(r) // the rights may change while it is held
			return n.svc.Inbox(c.Login, before, n.nameOf, n.showsTo(r.Context(), now))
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
		shows := n.showsTo(r.Context(), c)
		if err := n.svc.Read(c.Login, in.IDs, in.Upto, shows); err != nil {
			return nil, err
		}
		return n.svc.Inbox(c.Login, 0, n.nameOf, shows)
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
	var rules []ruled
	if c != nil { // whom they may not write to is not there for them
		rules = c.rules(allow.NotifySend)
		for login, p := range all {
			if !slices.ContainsFunc(rules, func(x ruled) bool { return reaches(x.Rule, p) }) {
				delete(all, login)
			}
		}
	}
	var to []notify.Person
	if in.Group != "" {
		for _, p := range all {
			if p.Login != note.Sender && p.in([]string{in.Group}) {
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
		if err := haveRoom(rules, all, sent, to); err != nil {
			return nil, tooMany{fmt.Errorf("%s may not send this: %w", c.Login, err)}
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

func reaches(r allow.Rule, p known) bool { return len(r.Groups) == 0 || p.in(r.Groups) }

// haveRoom says each receiver has an entry with room for one more today. An entry counts what went in 24 hours to whom it
// reaches.
func haveRoom(rules []ruled, all map[string]known, sent map[string]int, to []notify.Person) error {
	used := make([]int, len(rules))
	for i, x := range rules {
		for login, n := range sent {
			if p, ok := all[login]; ok && reaches(x.Rule, p) {
				used[i] += n
			}
		}
	}
	for _, t := range to {
		room, most := false, 0
		for i, x := range rules {
			if reaches(x.Rule, all[t.Login]) {
				room, most = room || used[i] < x.MaxDay(), max(most, x.MaxDay())
				used[i]++
			}
		}
		if !room {
			return fmt.Errorf("%s lets them send %d messages in 24 hours to %s and whom else that entry names", allow.NotifySend, most, t.Login)
		}
	}
	return nil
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
	Question(id int64) (ledger.Question, error)
	// AgentQuestionsToPeople says that people are told of agents' questions (notifications.agent_questions); else
	// sessions alone are, and QuestionsAdrift are those that no session can take now.
	AgentQuestionsToPeople() bool
	QuestionsAdrift(now time.Time) ([]ledger.Question, error)
}

// ChatAnswers is one chat of a person's with an agent: how many messages of theirs have an answer.
type ChatAnswers struct {
	ID, Owner, Title, Profile string
	Answered                  int64
}

// Notices tells people what the fleet has for them.
type Notices struct {
	N    *Notifier
	Of   NoticeSources
	Desk interface { // nil: no desk
		List(ctx context.Context, lines int) (fleetapi.DeskList, error)
	}
	Chats func() []ChatAnswers // nil: none
	Queue *ledger.DB           // nil: no messages wait for sessions
	Log   func(format string, args ...any)

	answered map[string]int64     // by chat
	done     map[string]time.Time // by session of the desk
	told     map[string]bool      // by login and key
	adrift   string               // the key of the notice that the orchestrator is off, "" for none
}

const (
	noticesEvery = 5 * time.Second
	// callPatience is how long the orchestrator has for a tool call of an agent before people are told of it, and
	// KARMAX's own policy for what the assistant asks for.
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
	chats := map[string]ChatAnswers{}
	if x.Chats != nil {
		for _, c := range x.Chats() {
			chats[c.ID] = c
		}
	}
	x.N.mu.Lock()
	x.N.chats = chats
	x.N.mu.Unlock()
	return errors.Join(x.approvals(all, now), x.questions(ctx, all, now), x.answers(all, chats), x.queued())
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
	hides := func() bool { return x.Of.AssistantUnread() != "" || x.Of.AssistantMore() > 0 }
	away := hides()
	l, err := x.Of.ApprovalsSince(now)
	if err != nil {
		return err
	}
	open := map[string]bool{}
	for _, a := range l {
		if a.State != ledger.Pending || a.Kind == ledger.ApprovalMemory { // which waits in the list and calls nobody
			continue
		}
		key := fmt.Sprintf("approval:%d", a.ID)
		open[key] = true
		if (a.Kind == ledger.ApprovalKarmax || a.Kind == ledger.ApprovalAssistant) && now.Sub(a.At) < callPatience {
			continue
		}
		view := x.Of.ApprovalView(a, daemon.Decider{})
		for login, p := range all {
			if !p.any(func(c *Caller) bool {
				s := sightOf(x.Of, c)
				return s.given(allow.ApprovalsView, a) && s.item(a).MayDecide
			}) {
				continue
			}
			note := notify.Note{Kind: fleetapi.NotifyApproval, Key: key, Link: fmt.Sprintf("/approvals/%d", a.ID), Body: view.Title}
			switch a.Kind {
			case ledger.ApprovalKarmax:
				note.Title = a.Agent + " waits for an approval"
				if _, ok := daemon.Deed(a.Tool, view.Args); ok { // plain words, which name no tool, receiver or content
					note.Title, note.Body = view.Title, ""
				}
			case ledger.ApprovalAssistant:
				note.Title, note.Body = "The assistant waits for an approval", "" // its words can quote a private chat
			case ledger.ApprovalView:
				note.Title, note.Body = "Project "+a.Project+" waits for an approval to run a command", "" // no command in a push
			default:
				note.Title = "Project " + a.Project + " waits for an approval"
			}
			err = errors.Join(err, x.tell(login, short(note)))
		}
	}
	if away || hides() { // asked before and after the list: what is not on it may wait still
		keys, kerr := x.N.svc.DB.WaitingKeys("approval:")
		err = errors.Join(err, kerr)
		for _, k := range keys {
			if id, ok := numbered(k, "approval:"); ok && ledger.OfAssistant(id) {
				a, gone := x.Of.ApprovalByID(id)
				open[k] = open[k] || gone != nil || a.State == ledger.Pending
			}
		}
	}
	return errors.Join(err, x.settle("approval:", open))
}

// adriftKeys are the keys of the notice that questions wait for an orchestrator that is off: "adrift:<the first one>".
const adriftKeys = "adrift:"

// lostSight tells the operators, once and without a push, that agents' questions reach no session.
func (x *Notices) lostSight(all map[string]known, now time.Time) error {
	var l []ledger.Question
	if !x.Of.AgentQuestionsToPeople() {
		var err error
		if l, err = x.Of.QuestionsAdrift(now); err != nil {
			return err
		}
	}
	if len(l) == 0 {
		x.adrift = ""
		return x.settle(adriftKeys, nil)
	}
	if x.adrift == "" { // the same notice while it lasts, after a restart too
		keys, err := x.N.svc.DB.WaitingKeys(adriftKeys)
		if err != nil {
			return err
		}
		x.adrift = fmt.Sprint(adriftKeys, l[0].ID)
		if len(keys) > 0 {
			x.adrift = keys[0]
		}
	}
	var err error
	for login, p := range all {
		if p.any(ofAdmin) {
			err = errors.Join(err, x.tell(login, notify.Note{Kind: fleetapi.NotifyQuestion, Key: x.adrift, Quiet: true,
				Title: "The orchestrator is off, and messages wait for it", Body: "Agents asked or reported something that no session has taken. It is delivered once the orchestrator is back."}))
		}
	}
	return err
}

func (x *Notices) questions(ctx context.Context, all map[string]known, now time.Time) error {
	var qs []ledger.Question
	err := x.lostSight(all, now)
	if x.Of.AgentQuestionsToPeople() { // else those told before are settled below
		l, e := x.Of.Unanswered()
		if e != nil {
			return errors.Join(err, e)
		}
		qs = l
	}
	open := map[string]bool{}
	for _, q := range qs {
		key := fmt.Sprintf("question:%d", q.ID)
		open[key] = true
		for login, p := range all {
			if p.any(func(c *Caller) bool { return x.N.asks(c, q, now) }) {
				err = errors.Join(err, x.tell(login, short(notify.Note{Kind: fleetapi.NotifyQuestion, Key: key, Title: q.Agent + " asks a question", Body: q.Text})))
			}
		}
	}
	err = errors.Join(err, x.settle("question:", open))
	var l fleetapi.DeskList
	var lerr error
	if x.Desk != nil {
		l, lerr = x.Desk.List(ctx, 0)
	}
	sessions := map[string]fleetapi.DeskSession{}
	for _, s := range l.Sessions {
		sessions[s.Name] = s
	}
	x.N.mu.Lock()
	if lerr == nil { // else what it had the last time
		x.N.sessions = sessions
	}
	x.N.mu.Unlock()
	if x.Desk == nil || lerr != nil {
		return errors.Join(err, lerr)
	}
	err = errors.Join(err, x.stuck(all, sessions, now), x.lost(all, sessions))
	open = map[string]bool{}
	for _, s := range l.Sessions {
		if !s.AskedAt.IsZero() {
			key := fmt.Sprintf("asked:%s:%d", s.Name, s.AskedAt.Unix())
			open[key] = true
			for login, p := range all {
				if p.any(func(c *Caller) bool { return asksThem(c, s) }) {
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
		if (seen && s.Note.At.After(was) || !seen && time.Since(s.Note.At) < 2*noticesEvery) &&
			all[strings.ToLower(s.Owner)].any(func(c *Caller) bool { return c.chat().may(custom.ChatView, s) == nil }) {
			err = errors.Join(err, x.answer(s.Owner, s.Name, sessionTitle(s), s.Note.At.Unix()))
		}
	}
	return errors.Join(err, x.settle("asked:", open))
}

func (x *Notices) answers(all map[string]known, chats map[string]ChatAnswers) error {
	var err error
	if x.Chats != nil {
		now := map[string]int64{}
		for _, c := range chats {
			now[c.ID] = c.Answered
			if was, seen := x.answered[c.ID]; c.Answered > was && (seen || x.answered != nil) && all[strings.ToLower(c.Owner)].any(func(d *Caller) bool { return chatsWith(d, c) }) {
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

// queueKeys are the keys of what is told of messages that waited for a session: "queue:<id>:<when it ended>".
const queueKeys = "queue:"

// hungKeys are those of one that did go in, after its client hung up.
const hungKeys = "queued:"

// queued tells once who wrote a message that waited and did not go in.
func (x *Notices) queued() error {
	if x.Queue == nil {
		return nil
	}
	l, err := x.Queue.QueueUntold(2 * queueHeld)
	for _, m := range l {
		note := notify.Note{Kind: fleetapi.NotifyChange, Key: fmt.Sprintf("%s%s:%d", queueKeys, m.ID, m.Ended.UnixMilli()),
			Title: "A message of yours was not sent", Body: "It waited for a session. " + queueEnd(m), Link: "/chat/" + m.Session}
		switch m.State {
		case ledger.QueueUnsure:
			note.Title = "A message of yours may not have arrived"
		case ledger.QueueSent: // its client hung up, and may have said that it failed
			note.Key = hungKeys + m.ID
			note.Title, note.Body = "A message of yours went in after all", "It stood in the input box of a session when your app hung up. Do not send it again."
		}
		if e := x.N.svc.Notify([]string{m.Login}, short(note)); e != nil {
			err = errors.Join(err, e)
			continue
		}
		err = errors.Join(err, x.Queue.QueueTold(m.ID))
	}
	// Put away, or found in the transcript, or sent again: it is over.
	keys, kerr := x.N.svc.DB.WaitingKeys(queueKeys)
	err = errors.Join(err, kerr)
	for _, k := range keys {
		id, _, _ := strings.Cut(strings.TrimPrefix(k, queueKeys), ":")
		if is, e := x.Queue.QueueIsUndone(id); e != nil {
			err = errors.Join(err, e)
		} else if !is {
			err = errors.Join(err, x.N.svc.Settle(k))
		}
	}
	return err
}

// lostKeys are the keys of what is told of words that were lost: "lost:<session>:<when, in ms>".
const lostKeys = "lost:"

// lost tells the operators once that words which somebody had typed at a
// session's terminal went with its Claude Code. What they were is not known.
func (x *Notices) lost(all map[string]known, sessions map[string]fleetapi.DeskSession) (err error) {
	d, ok := x.Desk.(interface {
		LostWords() []desk.LostWords
		ToldLost(desk.LostWords)
	})
	if !ok {
		return nil
	}
	for _, l := range d.LostWords() {
		s, link := l.Session, ""
		if _, there := sessions[s.Name]; there {
			link = "/chat/" + s.Name
		}
		told, failed := false, false
		for login, p := range all {
			if !p.any(func(c *Caller) bool { return frees(c, s) }) {
				continue
			}
			told = true
			if e := x.tell(login, short(notify.Note{Kind: fleetapi.NotifyQuestion, Key: fmt.Sprintf("%s%s:%d", lostKeys, s.Name, l.At.UnixMilli()), Title: "Unsent words in a session were lost",
				Body: "Words that somebody had typed in the session " + sessionTitle(s) + ", and had not sent, were lost when its Claude Code ended.", Link: link})); e != nil {
				err, failed = errors.Join(err, e), true
			}
		}
		if told && !failed {
			d.ToldLost(l)
		}
	}
	return err
}

// stuckKeys are the keys of what is told of a message left standing in a session's input box: "stuck:<session>:<id>".
const stuckKeys = "stuck:"

// frees says that c is one of the operators, and may write in s: who can look after its input box.
func frees(c *Caller, s fleetapi.DeskSession) bool {
	return ofAdmin(c) && c.chat().may(custom.ChatSend, s) == nil
}

// stuck tells the operators once that a message, or for long somebody's words, stand in the input box of a session, which keeps everybody's out.
func (x *Notices) stuck(all map[string]known, sessions map[string]fleetapi.DeskSession, now time.Time) error {
	if x.Queue == nil {
		return nil
	}
	l, err := x.Queue.QueueStuck("", now.Add(-queueTells))
	if err != nil {
		return err
	}
	boxed, err := x.Queue.QueueBoxed(now.Add(-queueBoxed))
	if err != nil {
		return err
	}
	open, told := map[string]bool{}, map[string]bool{}
	for i, m := range append(l, boxed...) {
		s, there := sessions[m.Session]
		if !there || deskAt(s).Of != m.Of {
			continue
		}
		body := "a message stands in it that fleetd could not send, and the next ones wait."
		if i >= len(l) {
			if told[m.Session] { // of what is in the box
				continue
			}
			body = "words stand in it that nobody sent, and messages wait for them to be sent or taken out."
		}
		told[m.Session] = true
		key := stuckKeys + m.Session + ":" + m.ID
		open[key] = true
		for login, p := range all {
			if p.any(func(c *Caller) bool { return frees(c, s) }) {
				err = errors.Join(err, x.tell(login, short(notify.Note{Kind: fleetapi.NotifyQuestion, Key: key, Title: "The input box of a session needs a look",
					Body: sessionTitle(s) + ": " + body, Link: "/chat/" + s.Name})))
			}
		}
	}
	return errors.Join(err, x.settle(stuckKeys, open))
}

// queueEnd is what a notification says of a message that did not go: it goes to a locked phone, and names no session.
func queueEnd(m ledger.Queued) string {
	switch {
	case m.State == ledger.QueueUnsure && m.Why == fleetapi.WhyStands:
		return "It stands in the input box of a session: it can be sent at the terminal there, or taken out, in the app too."
	case m.State == ledger.QueueUnsure:
		return "Look at the session before you write it again."
	case m.State == ledger.QueueExpired:
		return "The session took none for 6 hours."
	case m.Why == fleetapi.WhyRights:
		return "You may not write to that session any more."
	case m.Why == fleetapi.WhyDevice:
		return "The device you wrote it on is not in the tailnet any more."
	case m.Why == fleetapi.WhyOut:
		return "It stood in the input box and could not be sent, and an admin took it out."
	case m.Why == fleetapi.WhyFiles:
		return "A file of it cannot be had."
	}
	return "The session is over."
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
	if key == "" {
		return errors.New("a notice needs a key: by it the extension says who may read it")
	}
	all, err := n.people()
	if err != nil {
		return err
	}
	var logins []string
	for _, login := range to {
		if all[strings.ToLower(login)].any(func(c *Caller) bool { return c.uses(from) }) {
			logins = append(logins, login)
		}
	}
	return n.svc.Notify(logins, notify.Note{Kind: fleetapi.NotifyChange, Title: title, Body: body, Link: link, Key: "x:" + from + ":" + key})
}
