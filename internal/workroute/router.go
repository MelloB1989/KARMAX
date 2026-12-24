package workroute

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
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
	// Filter masks secrets in all that is shown to the model. It is the one
	// the record itself is written through.
	Filter func(string) string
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

	mu     sync.Mutex
	locks  map[string]*sync.Mutex // one per boundary
	read   map[string]said
	warned map[string]bool
	// unsaved holds answers that could not be stored yet, by event.
	unsaved map[string]Decision
	// onAnswer sees each first answer; only Measure sets it.
	onAnswer func([]candidate, answer)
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
	if o.Filter == nil {
		o.Filter = func(s string) string { return s }
	}
	return &Router{svc: svc, st: st, o: o, log: o.Log, locks: map[string]*sync.Mutex{}, read: map[string]said{},
		warned: map[string]bool{}, unsaved: map[string]Decision{}}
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
	Seen  []work.Related `json:"seen,omitempty"`
	Model string         `json:"model,omitempty"`
	Asked int            `json:"asked,omitempty"`
	// Again is how surely a message about finished work needs it taken up again.
	Again  float64 `json:"again,omitempty"`
	Reason string  `json:"reason,omitempty"`
	// Others are the other live items of the chat, named to whoever settles
	// an unsure join (How is work.Unsure).
	Others []string `json:"others,omitempty"`
	// OldPlace is the old item that is on the shortlist only by the place
	// Policy.OldAfter keeps.
	OldPlace string `json:"old_place,omitempty"`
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
	ReasonSticky   = "the last message of the item in this chat is recent"
	ReasonUnsure   = "not new, not sure which: the likeliest item of this chat"
	ReasonSystem   = "a system's event is not asked about"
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
	ev = r.view(ev)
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
			if err := r.again(ctx, ev, &d, &p, CallsPerDay); err != nil {
				return Result{}, err
			}
			return r.finish(ctx, row, d, p)
		}
		var kept bool
		if d, kept = r.answered(ev.ID); !kept {
			if d, err = r.decide(ctx, boundary, ev, p.Suggested, ""); err != nil {
				return Result{}, err
			}
		}
		if _, err := r.save(row, d, false); err != nil {
			r.keepAnswer(ev.ID, d)
			return Result{}, err
		}
		r.dropAnswer(ev.ID)
	}
	p, err := r.apply(ctx, ev, &d)
	if err != nil {
		return Result{}, err
	}
	if err := r.again(ctx, ev, &d, &p, CallsPerDay); err != nil {
		return Result{}, err
	}
	return r.finish(ctx, row, d, p)
}

// An answer that could not be stored is kept here for the next try: it was
// paid for, and asking again would pay twice.
func (r *Router) answered(event string) (Decision, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.unsaved[event]
	return d, ok
}

func (r *Router) keepAnswer(event string, d Decision) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if d.Asked > 0 && len(r.unsaved) < 1000 {
		r.unsaved[event] = d
	}
}

func (r *Router) dropAnswer(event string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.unsaved, event)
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
		attach := r.svc.AttachTo
		if d.How == work.Unsure {
			attach = r.svc.AttachUnsure
		}
		p, err := attach(ctx, ev.Event, d.Chosen, d.P)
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
	if r.o.Policy.NoAskSystem && !ev.personal() {
		return Decision{How: work.Started, Reason: ReasonSystem}, nil
	}
	h := hints{}
	for _, id := range suggested {
		h[id] = "an earlier message of the same thread is in it"
	}
	quoted, err := r.quoted(ctx, ev)
	if err != nil {
		return Decision{}, err
	}
	if quoted != nil && quoted.item != own {
		fact, err := r.quoteIsFact(ctx, ev, quoted)
		if err != nil {
			return Decision{}, err
		}
		switch {
		case fact:
			return Decision{Chosen: quoted.item, P: 1, How: work.Fact, Reason: ReasonQuote}, nil
		case quoted.byID:
			h[quoted.item] = "new_event quotes a message of it, which may be only a way to start something else"
		default:
			h[quoted.item] = "new_event seems to quote words said in it"
		}
	}
	for _, m := range ev.named {
		it, _, err := r.svc.Lookup(ctx, boundary, m.Ref)
		if err != nil && !errors.Is(err, work.ErrNotFound) {
			return Decision{}, err
		}
		if err == nil && it.ID != own {
			h[it.ID] = "new_event names it"
		}
	}

	cands, err := r.shortlist(ctx, boundary, ev, h, own)
	if err != nil {
		return Decision{}, err
	}
	d := Decision{How: work.Started}
	if i := slices.IndexFunc(cands, func(c candidate) bool { return c.kept }); i >= 0 {
		d.OldPlace = cands[i].item
	}
	if len(cands) == 0 {
		return d, nil
	}
	earlier, err := r.earlier(ctx, ev)
	if err != nil {
		return Decision{}, err
	}
	st, qs := r.question(ev, cands, earlier)
	limit := int64(CallsPerDay)
	switch {
	case own != "":
		limit = CallsPerDay * reaskPercent / 100
	case ev.Object:
		limit = CallsPerDay * objectPercent / 100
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
	if r.onAnswer != nil {
		r.onAnswer(cands, first)
	}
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
	si := -1
	if v.join >= 0 {
		d.Chosen, d.How = cands[v.join].item, work.Judged
	} else if si = stuck(cands, first); si >= 0 {
		d.Chosen, d.How, d.P, d.Reason = cands[si].item, work.Judged, first.p[si], ReasonSticky
		if r.doubtful(ev, cands[si]) {
			d.How = work.Unsure
		}
	} else if ui := r.unsure(ev, cands, first); ui >= 0 {
		d.Chosen, d.How, d.P, d.Reason = cands[ui].item, work.Unsure, first.p[ui], ReasonUnsure
	}
	if d.How == work.Unsure {
		// Nothing is linked through a message nobody has placed yet.
		for _, c := range cands {
			if c.item != d.Chosen && !c.linkOnly && !c.chatLast.IsZero() {
				d.Others = append(d.Others, c.item)
			}
		}
		v.links = nil
	}
	for _, l := range v.links {
		if l.at == si {
			continue
		}
		d.Links = append(d.Links, work.Related{Item: cands[l.at].item, P: l.p})
	}
	for i, c := range cands {
		d.Seen = append(d.Seen, work.Related{Item: c.item, P: first.p[i]})
	}
	return d, nil
}

// unsure is the candidate Policy.Unsure keeps a message on, -1 when none: the
// model put a new item below UnsureNew, no candidate reached its cut, and the
// likeliest one is a live item of this chat with a message of it at most
// UnsureWithin before. Never for an unsigned sender or a system's object:
// every candidate is link-only for them.
func (r *Router) unsure(ev Event, cands []candidate, first answer) int {
	p := r.o.Policy
	if !p.Unsure || ev.Chat() == "" || math.IsNaN(first.pNew) || first.pNew >= p.UnsureNew {
		return -1
	}
	best := -1
	for i := range cands {
		if i < len(first.p) && (best < 0 || first.p[i] > first.p[best]) {
			best = i
		}
	}
	if best < 0 {
		return -1
	}
	if c := cands[best]; c.linkOnly || c.chatLast.IsZero() || ev.At.Sub(c.chatLast) > p.UnsureWithin {
		return -1
	}
	return best
}

// doubtful: a Sticky join of a long message that shares no rare word with
// the item may be a new matter.
func (r *Router) doubtful(ev Event, c candidate) bool {
	n := r.o.Policy.StickyUnsureWords
	return n > 0 && len(strings.FieldsFunc(ev.Text, notWord)) >= n && len(c.rare) == 0
}

// stuck is the sticky candidate when the model did not join another item and,
// in its first answer, did not clearly put a new one ahead of it; -1
// otherwise.
func stuck(cands []candidate, first answer) int {
	for i, c := range cands {
		if c.sticky && i < len(first.p) && (first.choice != choseNew || first.p[i] >= StickyClear) {
			return i
		}
	}
	return -1
}

// quoteIsFact: the event joins the item of the message it quotes without a
// question. Not on words alone, not for a sender nobody vouches for, and not
// when the item is finished: "thanks" would open it again. A thread is one
// matter whatever its age or state.
func (r *Router) quoteIsFact(ctx context.Context, ev Event, q *said) (bool, error) {
	if !q.byID || ev.Unverified {
		return false, nil
	}
	if q.thread {
		return true, nil
	}
	it, err := r.svc.Get(ctx, q.item)
	if errors.Is(err, work.ErrNotFound) {
		return false, nil
	}
	return it.Status.Live() && (r.o.Policy.QuoteIDFact || ev.At.Sub(q.at) <= r.o.Policy.QuoteFact), err
}

// quoted is the message the event replies to, if this chat had it: by its id
// when the channel gives one, else by the words it quotes.
func (r *Router) quoted(ctx context.Context, ev Event) (*said, error) {
	if ev.Chat() == "" || ev.Object {
		return nil, nil
	}
	byWords := len(ev.ReplyTo) == 0 && quotes(ev.Text)
	// The words a channel says were quoted may point to a message, but only
	// as a hint: they can be anybody's.
	quotedWords := r.o.Policy.QuoteIDFact && ev.quote.text != ""
	var recent []store.RoutedEvent
	var hit store.RoutedEvent
	byID := false
	err := r.st.WorkRead(func(t *store.WorkTx) (err error) {
		for _, id := range ev.ReplyTo {
			if hit, byID, err = t.RoutedMessage(ev.Chat(), id); err != nil || byID {
				return err
			}
		}
		if byWords || quotedWords {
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
	pick := func(id string) {
		for _, row := range recent {
			if row.EventID == id {
				hit = row
			}
		}
	}
	if id := quotedIn(ev.Text, texts); byWords && id != "" {
		pick(id)
	}
	if id := quotedIn(quotePrefix+flat(ev.quote.text)+"]", texts); !byID && quotedWords && id != "" {
		pick(id)
	}
	if hit.ItemID == "" {
		return nil, nil
	}
	return &said{event: hit.EventID, item: hit.ItemID, at: time.Unix(hit.At, 0), byID: byID, thread: ev.InThread}, nil
}

// view applies the switches that change what an event is read as. With them
// all off it returns the event as it came.
func (r *Router) view(ev Event) Event {
	p := r.o.Policy
	if p.QuoteIDFact && ev.quote.id != "" && !slices.Contains(ev.ReplyTo, ev.quote.id) {
		ev.ReplyTo = append(slices.Clone(ev.ReplyTo), ev.quote.id)
	}
	if !p.ChatText || ev.Object || ev.Chat() == "" {
		return ev
	}
	switch {
	case ev.alt.set && !ev.alt.none:
		ev.Text, ev.Title, ev.Where = ev.alt.text, ev.alt.title, ev.alt.where
	case ev.alt.set:
		ev.Text, ev.Title, ev.Where, ev.noWords = "", ev.alt.title, ev.alt.where, true
	case strings.TrimSpace(ev.Text) == "":
		ev.noWords = true
	}
	return ev
}

// readBack reads an earlier event's words back as Route reads an event.
func (r *Router) readBack(ctx context.Context, busID string) (Event, bool) {
	ev, ok := r.o.Words(ctx, busID)
	if !ok {
		return Event{}, false
	}
	return r.view(ev), true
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
