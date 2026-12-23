package workroute

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// Service is the part of the record routing uses.
type Service interface {
	work.Reader
	work.Router
	Boundary(ctx context.Context, a work.Arrival) (string, error)
}

// Linker is a record that can add links to an item that already exists. An
// event that joins one item and also belongs to another needs it; without it
// the link is kept in the decision only.
type Linker interface {
	Relate(ctx context.Context, item string, related []work.Related, eventID string) error
}

// Embedder turns texts into vectors, one each, in order.
type Embedder func(ctx context.Context, texts []string) ([][]float64, error)

type Options struct {
	// Decide asks the model. Nil means there is none: everything facts do not
	// place starts its own item.
	Decide Decider
	// Words reads an earlier event back by its bus id.
	Words func(ctx context.Context, busID string) (Event, bool)
	Embed Embedder
	// Model is the version the policy was tuned for; another one answering is
	// reported once.
	Model string
	// Tell is told once when the model starts refusing the account and once
	// when it answers again. An error makes it be told again later. It must
	// not need the model.
	Tell   func(ctx context.Context, o Outage) error
	Policy Policy // default Tuned
	Now    func() time.Time
	Log    *zap.Logger
}

// Router places events on items. It is safe for concurrent use.
type Router struct {
	svc Service
	st  *store.Store
	o   Options
	log *zap.Logger

	gate   gate
	outage sync.Mutex // guards what is stored of an outage
	// spending guards the day's count of calls.
	spending sync.Mutex

	mu     sync.Mutex
	locks  map[string]*sync.Mutex // one per boundary
	read   map[string]said
	warned map[string]bool
}

func New(svc Service, st *store.Store, o Options) *Router {
	if o.Policy == (Policy{}) {
		o.Policy = Tuned
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = zap.NewNop()
	}
	// An outage told about before a restart is not told again, and its end is.
	v, _, _ := st.KVGet(refusedGroup, refusedKey)
	var was refused
	_ = json.Unmarshal([]byte(v), &was)
	return &Router{gate: gate{now: o.Now, denied: !was.Since.IsZero() && was.Until.IsZero()}, svc: svc, st: st, o: o, log: o.Log, locks: map[string]*sync.Mutex{}, read: map[string]said{}, warned: map[string]bool{}}
}

// Decision is what was decided about one event, as it is stored: ids and
// numbers only.
type Decision struct {
	// Chosen is the item joined, "" for a new one.
	Chosen string         `json:"chosen,omitempty"`
	P      float64        `json:"p"`
	How    work.How       `json:"how"`
	Links  []work.Related `json:"links,omitempty"`
	// Seen is every item asked about and what the model gave it.
	Seen   []work.Related `json:"seen,omitempty"`
	Model  string         `json:"model,omitempty"`
	Asked  int            `json:"asked,omitempty"`
	Reason string         `json:"reason,omitempty"`
}

const (
	// Undecided: facts did not place the event and the model did not answer.
	// It has an item of its own for now.
	Undecided work.How = "undecided"
	// NotRouted: the event has no item, because it names no piece of work.
	NotRouted work.How = "not routed"
)

// Reasons a decision was not the model's plain answer.
const (
	ReasonQuote    = "quotes a message of the item"
	ReasonNoAnswer = "no answer from the model"
	ReasonLimit    = "the day's calls are used up"
	ReasonUnusable = "the model could not use the question, or its answer was incomplete"
	ReasonRefused  = "the record refused the join"
)

// Result is where an event went. Repeat: it was routed before, nothing changed.
type Result struct {
	Placed   work.Placed
	Decision Decision
	Repeat   bool
}

// Route places one event. An event routed before gets the same answer without
// a question being asked. An error means nothing is decided, or decided and
// not yet applied; calling again continues from there.
func (r *Router) Route(ctx context.Context, ev Event) (Result, error) {
	boundary, err := r.svc.Boundary(ctx, ev.Arrival)
	if err != nil {
		return Result{}, err
	}
	// One at a time per boundary: the second of two related events must see
	// the item the first one started.
	defer r.lock(boundary)()

	row, stored, err := r.stored(ev.ID)
	if err != nil {
		return Result{}, err
	}
	var d Decision
	if stored {
		if err := json.Unmarshal([]byte(row.Doc), &d); err != nil {
			return Result{}, fmt.Errorf("workroute: decision of %s: %w", ev.ID, err)
		}
	}
	if stored && row.Applied != 0 {
		p, err := r.svc.Attach(ctx, ev.Event)
		return Result{Placed: p, Decision: d, Repeat: true}, err
	}
	row = store.WorkDecisionRow{EventID: ev.ID, BusID: ev.BusID, Boundary: boundary, Chat: ev.Chat(), MsgID: ev.MessageID,
		At: ev.At.Unix(), Placed: r.o.Now().UnixMilli()}

	if !stored {
		p, err := r.svc.Attach(ctx, ev.Event)
		if err != nil {
			return Result{}, err
		}
		if p.How != work.Unmatched {
			d = Decision{Chosen: p.Item.ID, P: 1, How: p.How}
			if p.Created {
				d = Decision{How: work.Started}
			}
			return r.finish(ctx, row, d, p)
		}
		if d, err = r.decide(ctx, boundary, ev, p.Suggested, ""); err != nil {
			return Result{}, err
		}
		if _, err := r.save(row, d, false); err != nil {
			return Result{}, err
		}
	}
	p, err := r.apply(ctx, ev, &d)
	if err != nil {
		return Result{}, err
	}
	return r.finish(ctx, row, d, p)
}

func (r *Router) lock(boundary string) func() {
	r.mu.Lock()
	l := r.locks[boundary]
	if l == nil {
		l = &sync.Mutex{}
		r.locks[boundary] = l
	}
	r.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (r *Router) stored(event string) (row store.WorkDecisionRow, ok bool, err error) {
	err = r.st.WorkRead(func(t *store.WorkTx) (err error) {
		row, ok, err = t.Decision(event)
		return err
	})
	return
}

// save stores a decision; an applied one goes in with its line in the route
// log, so an event has one line however often it is delivered.
func (r *Router) save(row store.WorkDecisionRow, d Decision, applied bool) (first bool, err error) {
	doc, err := json.Marshal(d)
	if err != nil {
		return false, err
	}
	row.Doc = string(doc)
	row.How, row.Reason = string(d.How), d.Reason
	if applied {
		row.Applied = 1
		if d.Reason == ReasonNoAnswer && r.o.Decide != nil {
			row.Waiting = 1
		}
	}
	err = r.st.WorkTx(func(t *store.WorkTx) (err error) {
		if first, err = t.PutDecision(row); err != nil || !first || !applied {
			return err
		}
		sum := sha256.Sum256([]byte(row.EventID))
		return t.AddRoute(store.WorkRouteRow{ID: "rt_" + hex.EncodeToString(sum[:8]), EventID: row.EventID, Boundary: row.Boundary,
			Chosen: d.Chosen, P: d.P, How: string(d.How), Model: d.Model, At: row.Placed / 1000})
	})
	return
}

func (r *Router) finish(ctx context.Context, row store.WorkDecisionRow, d Decision, p work.Placed) (Result, error) {
	if l, ok := r.svc.(Linker); ok && d.Chosen != "" && len(d.Links) > 0 {
		if err := l.Relate(ctx, p.Item.ID, d.Links, row.EventID); err != nil {
			return Result{}, err
		}
	}
	first, err := r.save(row, d, true)
	if err != nil {
		return Result{}, err
	}
	r.log.Info("work: routed", zap.String("event", row.EventID), zap.String("boundary", row.Boundary),
		zap.String("item", p.Item.ID), zap.String("how", string(d.How)), zap.Float64("p", d.P), zap.Int("links", len(d.Links)),
		zap.Int("asked", d.Asked), zap.String("reason", d.Reason))
	return Result{Placed: p, Decision: d, Repeat: !first}, nil
}

// apply carries a stored decision out. The record has the last word: a join it
// refuses becomes a new item with a link.
func (r *Router) apply(ctx context.Context, ev Event, d *Decision) (work.Placed, error) {
	if d.Chosen != "" {
		p, err := r.svc.AttachTo(ctx, ev.Event, d.Chosen, d.P)
		if err == nil {
			return p, nil
		}
		refused := false
		for _, rule := range []error{work.ErrBoundary, work.ErrNotSame, work.ErrState, work.ErrNotFound} {
			refused = refused || errors.Is(err, rule)
		}
		if !refused {
			return p, err
		}
		r.log.Info("work: a join was refused", zap.String("event", ev.ID), zap.String("item", d.Chosen), zap.Error(err))
		d.Links = append([]work.Related{{Item: d.Chosen, P: d.P}}, d.Links...)
		d.Chosen, d.How, d.Reason = "", work.Started, ReasonRefused
	}
	return r.svc.Create(ctx, ev.Event, d.Links)
}

// decide is the judgement. own is empty for a new event; an event asked about
// late already has that item.
func (r *Router) decide(ctx context.Context, boundary string, ev Event, suggested []string, own string) (Decision, error) {
	h := hints{}
	for _, id := range suggested {
		h[id] = "an earlier message of the same thread is in it"
	}
	quoted, err := r.quoted(ctx, ev)
	if err != nil {
		return Decision{}, err
	}
	if quoted != nil && quoted.item != own {
		if ev.At.Sub(quoted.at) <= r.o.Policy.QuoteFact {
			return Decision{Chosen: quoted.item, P: 1, How: work.Fact, Reason: ReasonQuote}, nil
		}
		h[quoted.item] = "new_event quotes an old message of it, which may be only a way to start something else"
	}

	cands, err := r.shortlist(ctx, boundary, ev, h, own)
	if err != nil {
		return Decision{}, err
	}
	d := Decision{How: work.Started}
	if len(cands) == 0 {
		return d, nil
	}
	st, qs := r.question(ev, cands)
	limit := CallsPerDay
	if own != "" {
		limit = int(CallsPerDay * reaskShare)
	}
	first, reason := r.consult(ctx, st, qs, len(cands), limit)
	if ctx.Err() != nil {
		return Decision{}, ctx.Err() // stopping, which is not an answer to keep
	}
	if reason != "" {
		d.How, d.Reason = Undecided, reason
		return d, nil
	}
	d.Asked = 1
	if r.o.Model != "" && first.model != r.o.Model {
		r.warnModel(first.model)
	}
	v := r.o.Policy.settle(cands, first, func() (more []answer) {
		for range extraAsks {
			if a, reason := r.consult(ctx, st, qs, len(cands), limit); reason == "" {
				d.Asked++
				more = append(more, a)
			}
		}
		return more
	})
	if ctx.Err() != nil {
		return Decision{}, ctx.Err()
	}
	d.Model, d.P = first.model, v.p
	if v.join >= 0 {
		d.Chosen, d.How = cands[v.join].item, work.Judged
	}
	for _, l := range v.links {
		d.Links = append(d.Links, work.Related{Item: cands[l.at].item, P: l.p})
	}
	for i, c := range cands {
		d.Seen = append(d.Seen, work.Related{Item: c.item, P: first.p[i]})
	}
	return d, nil
}

// quoted is the message the event replies to, if this chat had it: by its id
// when the channel gives one, else by the words it quotes.
func (r *Router) quoted(ctx context.Context, ev Event) (*said, error) {
	if ev.Chat() == "" || ev.Object {
		return nil, nil
	}
	byWords := len(ev.ReplyTo) == 0 && quotes(ev.Text)
	var recent []store.RoutedEvent
	var hit store.RoutedEvent
	err := r.st.WorkRead(func(t *store.WorkTx) (err error) {
		for _, id := range ev.ReplyTo {
			var ok bool
			if hit, ok, err = t.RoutedMessage(ev.Chat(), id); err != nil || ok {
				return err
			}
		}
		if byWords {
			recent, err = t.RoutedIn(ev.Chat(), ev.At.Unix(), ev.ID, quoteWindow)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	var texts []said
	for _, row := range recent {
		if s, ok := r.words(ctx, row); ok {
			texts = append(texts, s)
		}
	}
	if id := quotedIn(ev.Text, texts); byWords && id != "" {
		for _, row := range recent {
			if row.EventID == id {
				hit = row
			}
		}
	}
	if hit.ItemID == "" {
		return nil, nil
	}
	return &said{event: hit.EventID, item: hit.ItemID, at: time.Unix(hit.At, 0)}, nil
}

// warnModel says once that the cuts were tuned for another version.
func (r *Router) warnModel(model string) {
	r.mu.Lock()
	seen := r.warned[model]
	r.warned[model] = true
	r.mu.Unlock()
	if !seen {
		r.log.Warn("work: routing was tuned for another model version; its cuts may not hold",
			zap.String("tuned", r.o.Model), zap.String("answered", model))
	}
}
