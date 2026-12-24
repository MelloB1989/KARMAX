package workroute

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/jevgate"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// step is one made-up event, what the model is recorded to have answered about
// it, and where it should go. Steps are numbered within their case.
type step struct {
	in, who, text string
	after         time.Duration // since the step before
	p             map[int]float64
	pNew          float64 // how surely the model puts a new item; 0: it does not say
	pick          int
	quoteID       int
	quoteText     int
	data          map[string]any

	wantJoin  int // -1: a new item
	wantHow   work.How
	wantLinks []int
	// known says what would be right, where the rule is known to get this one
	// wrong. The other fields then say what it does, so a change that gets it
	// right fails the test and the mark is taken away.
	known string
}

// say is a message or an object: "wa:acme/ops" is a WhatsApp chat of the
// company acme, "mail:acme/t1" a mail thread, "gh:acme/web#7" a pull request,
// "alarm:acme/cpu", "cal:acme/<occurrence>", "task:acme/t_1". A company that
// starts with "?" is not mapped.
func say(in, who, text string, after time.Duration) *step {
	return &step{in: in, who: who, text: text, after: after, pick: -1, quoteID: -1, quoteText: -1, wantJoin: -1, wantHow: work.Started}
}

// scored is what the model gives an earlier step's item, without choosing it.
func (s *step) scored(i int, p float64) *step {
	if s.p == nil {
		s.p = map[int]float64{}
	}
	s.p[i] = p
	return s
}

// chose is the item the model picks, and its P.
func (s *step) chose(i int, p float64) *step { s.pick = i; return s.scored(i, p) }

// newAt is how surely the model puts a new item.
func (s *step) newAt(p float64) *step { s.pNew = p; return s }

func (s *step) joins(i int) *step       { s.wantJoin, s.wantHow = i, work.Judged; return s }
func (s *step) fact(i int) *step        { s.wantJoin, s.wantHow = i, work.Fact; return s }
func (s *step) linked(is ...int) *step  { s.wantLinks = is; return s }
func (s *step) quotes(i int) *step      { s.quoteID = i; return s }
func (s *step) quotesWords(i int) *step { s.quoteText = i; return s }
func (s *step) with(k string, v any) *step {
	if s.data == nil {
		s.data = map[string]any{}
	}
	s.data[k] = v
	return s
}
func (s *step) knownWrong(right string) *step { s.known = right; return s }

type rig struct {
	gate    *jevgate.Gate
	told    []jevgate.Outage
	tellErr error
	ids     map[int]string // event ids of the steps
	prefix  string         // of the ids of events that are no step
	t       testing.TB
	st      *store.Store
	svc     *work.Engine
	clock   *worktest.Clock
	r       *Router
	log     map[string]bus.Event
	asked   int
	fail    error
	model   string
	// recorded answers for the event being routed
	cur     *step
	keys    map[string][]int // where|text -> steps
	seen    []askState
	onAsk   func()
	mapped  map[string]bool
	wobble  []float64 // added to each successive answer about one event
	thisAsk int
	again   float64 // the answer about a message on finished work
	agains  []againState
}

// migrated is an empty store with every migration run, as the file it is.
var migrated = sync.OnceValues(func() ([]byte, error) {
	dir, err := os.MkdirTemp("", "workroute")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "k.db")
	st, err := store.New("file:"+path+"?_journal_mode=MEMORY&_foreign_keys=on", zap.NewNop())
	if err != nil {
		return nil, err
	}
	if err := st.Close(); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
})

// freshStore is an empty store of the test's own. It is a copy of one that was
// migrated once, since the migrations took longer than most tests.
func freshStore(t testing.TB) *store.Store {
	t.Helper()
	empty, err := migrated()
	if err != nil {
		t.Fatal(err)
	}
	return storeOf(t, empty)
}

// storeOf is a store of the test's own that begins as db. Nothing of it has to
// survive the machine, so it does not wait for the disk.
func storeOf(t testing.TB, db []byte) *store.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "k.db")
	if err := os.WriteFile(path, db, 0o600); err != nil {
		t.Fatal(err)
	}
	// Escaped: a test's name is in the path, and a # would end it.
	return worktest.Store(t, "file:"+(&url.URL{Path: path}).EscapedPath()+"?_journal_mode=MEMORY&_synchronous=OFF&_foreign_keys=on&_stmt_cache_size=100")
}

// dump is the store as it is now, for storeOf.
func (g *rig) dump() []byte {
	g.t.Helper()
	path := filepath.Join(g.t.TempDir(), "dump.db")
	if _, err := g.st.DB().Exec("VACUUM INTO ?", path); err != nil {
		g.t.Fatal(err)
	}
	db, err := os.ReadFile(path)
	if err != nil {
		g.t.Fatal(err)
	}
	return db
}

// on is a rig for t that goes on from where g was when db was dumped, as a new
// process does. g is only read.
func (g *rig) on(t testing.TB, db []byte) *rig {
	n := &rig{t: t, clock: worktest.NewClock(), log: maps.Clone(g.log), keys: map[string][]int{}, ids: map[int]string{}, mapped: maps.Clone(g.mapped), model: g.model}
	n.clock.Add(g.clock.Now().Sub(n.clock.Now()))
	n.st = storeOf(t, db)
	n.svc = worktest.Open(t, n.st, n.clock)
	n.restart(Tuned)
	return n
}

func newRig(t testing.TB) *rig {
	g := &rig{t: t, clock: worktest.NewClock(), log: map[string]bus.Event{}, keys: map[string][]int{}, ids: map[int]string{}, mapped: map[string]bool{}, model: "jev-1.14.0"}
	g.st = freshStore(t)
	g.svc = worktest.Open(t, g.st, g.clock)
	g.restart(Tuned)
	return g
}

// options asks the recorded answers through a real gate, as the daemon does.
func (g *rig) options(p Policy) Options {
	gate := jevgate.New(g.st, jevgate.Options{Now: g.clock.Now, Tell: func(_ context.Context, o jevgate.Outage) error {
		if g.tellErr == nil {
			g.told = append(g.told, o)
		}
		return g.tellErr
	}})
	g.gate = gate
	return Options{Words: g.words, Policy: p, Now: g.clock.Now, Model: "jev-1.14.0",
		Decide: func(ctx context.Context, state any, qs loopkit.Questions) (*loopkit.Decision, error) {
			pass, err := gate.Enter(ctx, 0)
			if err != nil {
				return nil, err
			}
			d, err := g.decide(ctx, state, qs)
			pass.Done(ctx, nil, err, false)
			return d, err
		}}
}

// restart is a new process on the same database.
func (g *rig) restart(p Policy) { g.r = New(g.svc, g.st, g.options(p)) }

func (g *rig) words(_ context.Context, id string) (Event, bool) {
	e, ok := g.log[id]
	if !ok {
		return Event{}, false
	}
	ev, skip := FromBus(e)
	return ev, skip == ""
}

func (g *rig) decide(ctx context.Context, state any, qs loopkit.Questions) (*loopkit.Decision, error) {
	g.asked++
	if g.onAsk != nil {
		g.onAsk()
	}
	if g.fail != nil {
		return nil, g.fail
	}
	if st, ok := state.(againState); ok {
		g.agains = append(g.agains, st)
		return &loopkit.Decision{Model: g.model, Answers: map[string]loopkit.Answer{againID: {Noul: g.again}}}, nil
	}
	st := state.(askState)
	g.seen = append(g.seen, st)
	d := &loopkit.Decision{Model: g.model, Answers: map[string]loopkit.Answer{"item": {Choice: choseNew}}}
	add := 0.0
	if g.thisAsk < len(g.wobble) {
		add = g.wobble[g.thisAsk]
	}
	g.thisAsk++
	for _, it := range st.OpenItems {
		p := 0.05
		for _, m := range it.Messages {
			for _, i := range g.keys[m.Where+"|"+m.Says] {
				if g.cur == nil {
					continue
				}
				if v, ok := g.cur.p[i]; ok && v > p {
					p = v
				}
				if g.cur.pick == i {
					d.Answers["item"] = loopkit.Answer{Choice: it.ID}
				}
			}
		}
		if p > 0.05 {
			p += add
		}
		d.Answers[it.ID] = loopkit.Answer{Noul: p}
	}
	if g.cur != nil && g.cur.pNew > 0 {
		a := d.Answers["item"]
		a.Probabilities = map[string]float64{choseNew: g.cur.pNew}
		d.Answers["item"] = a
	}
	if len(qs) != len(st.OpenItems)+1 {
		g.t.Errorf("%d questions about %d items", len(qs), len(st.OpenItems))
	}
	return d, nil
}

func (g *rig) mapTo(ref, company string) {
	if g.mapped[ref] || strings.HasPrefix(company, "?") {
		return
	}
	g.mapped[ref] = true
	if _, err := g.svc.SetMapping(context.Background(), ref, company); err != nil {
		g.t.Fatal(err)
	}
}

// event builds step i of a case as the bus would carry it.
func (g *rig) event(steps []*step, i int) Event {
	s, now := steps[i], g.clock.Now()
	channel, rest, _ := strings.Cut(s.in, ":")
	company, name, _ := strings.Cut(rest, "/")
	key := fmt.Sprintf("%se%03d", g.prefix, i)
	var e bus.Event
	src := sources.Event{Account: company, Key: key, Title: s.text, At: now, Data: map[string]any{}}
	switch channel {
	case "wa":
		more := map[string]any{"karmax_channel_id": company, "account": company, "wacli_message_id": key, "chat_name": company + " " + name}
		text := s.text
		if s.quoteText >= 0 {
			text = "[replying to: " + steps[s.quoteText].text + "] " + text
		}
		if s.quoteID >= 0 {
			more["reply_to_id"] = fmt.Sprintf("e%03d", s.quoteID)
		}
		maps.Copy(more, s.data)
		e = chatEvent(key, name, s.who, text, now, more)
		e = bus.WithConversation(e, bus.Conversation{Channel: "whatsapp", ID: company + "/" + name, Person: s.who})
		e.ID = "comms:" + company + ":" + key
		g.mapTo(work.AccountKey("whatsapp", company), company)
	case "gc":
		// A Google Chat group chat, as internal/sources/gchat writes it.
		space := "spaces/" + name
		src.Source, src.Title = "gchat", company+" "+name+" — "+s.who+": "+s.text
		src.Summary = "From: " + s.who + "\nWhere: " + company + " " + name + " (group chat)\nSent: Mon 1 Jan 10:00 UTC\nMessage:\n" +
			first(s.text, "(no text: an attachment or card)") + "\nChat account: " + company + "@example.com (reply as this account: space " + space + ")"
		src.Data = map[string]any{"space": space, "space_name": company + " " + name, "space_type": "GROUP_CHAT",
			"message": space + "/messages/" + key, "thread": "", "sender": "users/" + s.who, "sender_name": s.who, "text": s.text}
		if s.quoteID >= 0 {
			src.Data["quoted_message"] = space + "/messages/" + fmt.Sprintf("%se%03d", g.prefix, s.quoteID)
		}
		if s.quoteText >= 0 {
			src.Data["quoted_text"], src.Data["quoted_author"] = steps[s.quoteText].text, "users/"+steps[s.quoteText].who
		}
		src.Conversation = bus.Conversation{Channel: "gchat", ID: company + "/" + space, Person: s.who}
		g.mapTo(work.AccountKey("gchat", company), company)
	case "mail":
		src.Source, src.Summary = "gmail", s.text
		src.Title = "Email from " + s.who
		src.Data = map[string]any{"thread": name, "message": key, "from": s.who}
		src.Conversation = bus.Conversation{Channel: "gmail", ID: company + "/" + name, Person: s.who}
		g.mapTo(work.AccountKey("gmail", company), company)
	case "gh":
		repo, n, _ := strings.Cut(name, "#")
		src.Source = "github"
		src.Data = map[string]any{"repo": company + "/" + repo, "number": n, "subject_title": s.text}
		src.URL = "https://github.com/" + company + "/" + repo + "/pull/" + n
		src.Conversation = bus.Conversation{Channel: "github", ID: company + "/" + name}
		src.Account = first(s.who, "bot")
		g.mapTo(work.OwnerKey("github.com", company), company)
	case "alarm":
		src.Source, src.Condition = "aws", "alarm/"+rest
		src.Data = map[string]any{"account_id": company}
		g.mapTo(work.OwnerKey("aws", company), company)
	case "cal":
		src.Source = "gcal"
		src.Data = map[string]any{"event_id": name, "recurring_id": strings.Split(name, "_")[0]}
		src.Conversation = bus.Conversation{Channel: "gcal", ID: rest}
		g.mapTo(work.AccountKey("gcal", company), company)
	case "task":
		e = bus.NewEvent(bus.EventWebhookFired, "agent", map[string]any{"route": "/" + company, "sender_verified": true,
			"body": fmt.Sprintf(`{"event":"done","task":%q,"text":%q}`, name, s.text)})
		e.ID, e.Timestamp = "hook-"+key, now
		g.mapTo(work.AccountKey("webhook", "/"+company), company)
	default:
		g.t.Fatalf("what is %q?", s.in)
	}
	if src.Source != "" {
		if s.data["clears"] != nil {
			src.Clears = true
		}
		for k, v := range s.data {
			src.Data[k] = v
		}
		e = src.BusEvent("agent")
	}
	e = logged(g.t, e)
	g.log[e.ID] = e
	ev, skip := FromBus(e)
	if skip != "" {
		g.t.Fatalf("step %d was not placed: %+v", i, e)
	}
	if g.prefix == "" {
		g.ids[i] = ev.ID
	}
	seen := g.r.view(ev) // what the question shows of it
	k := seen.Where + "|" + short(seen.Text, 280)
	g.keys[k] = append(g.keys[k], i)
	return ev
}

func (g *rig) route(steps []*step, i int) Result {
	g.t.Helper()
	g.clock.Add(steps[i].after)
	return g.send(steps[i], g.event(steps, i))
}

func (g *rig) send(s *step, ev Event) Result {
	g.t.Helper()
	g.cur, g.thisAsk = s, 0
	res, err := g.r.Route(context.Background(), ev)
	if err != nil {
		g.t.Fatalf("route %s: %v", ev.ID, err)
	}
	return res
}

// id is the event id of a step.
func (g *rig) id(i int) string { return g.ids[i] }

// itemOf is where an event is now, following what was done since.
func (g *rig) itemOf(event string) string {
	g.t.Helper()
	var id string
	if err := g.st.WorkRead(func(t *store.WorkTx) error {
		row, _, err := t.Event(event)
		id = row.ItemID
		return err
	}); err != nil {
		g.t.Fatal(err)
	}
	return id
}

// groups is the partition of events into items, without the items' ids, which
// are random.
func (g *rig) groups() string {
	g.t.Helper()
	items, err := g.svc.List(context.Background(), work.Query{States: work.AllStates, Limit: 1000})
	if err != nil {
		g.t.Fatal(err)
	}
	var out []string
	for _, it := range items {
		evs, err := g.svc.Events(context.Background(), it.ID, "", 1000)
		if err != nil || it.JoinedInto != "" {
			continue
		}
		var ids []string
		for _, e := range evs {
			ids = append(ids, e.EventID)
		}
		sort.Strings(ids)
		out = append(out, strings.Join(ids, "+"))
	}
	sort.Strings(out)
	return strings.Join(out, "\n")
}

func (g *rig) routes() []work.Route {
	g.t.Helper()
	rs, err := g.svc.Routes(context.Background(), false, 1000)
	if err != nil {
		g.t.Fatal(err)
	}
	return rs
}

// spend uses up calls of routing's day.
func (g *rig) spend(n int64) {
	g.t.Helper()
	if err := g.st.WorkTx(func(t *store.WorkTx) error {
		return t.AddJevSpend(store.JevSpend{Day: g.clock.Now().UTC().Format("2006-01-02"), Use: string(jevgate.Routing), Calls: n})
	}); err != nil {
		g.t.Fatal(err)
	}
}
