package selfcare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// Boundary is where KARMAX's own faults are kept.
const Boundary = "self"

const (
	// Every is how often Run checks.
	Every = 10 * time.Minute

	firstCheck    = time.Minute    // after a start, so frequent restarts do not put the check off for ever
	firstLook     = 24 * time.Hour // how far back the first check ever reads
	settle        = 5 * time.Second
	minQuiet      = 24 * time.Hour
	needSuccesses = 3
	maxAttempts   = 3
	maxTemplates  = 8 // faults per path; further wordings share one
	maxAppears    = 20
	sameAppear    = time.Hour // failures closer together than this are one appearance
	allCallsFail  = 3
	linkWithin    = 14 * 24 * time.Hour
	reopenWithin  = 14 * 24 * time.Hour // as the record of work has it
	// dismissedFor is how long a fault the operator dismissed stays away when it
	// is seen again no worse than it was. The record of work has the same rule.
	dismissedFor  = 7 * 24 * time.Hour
	judgePerCheck = 5
	judgeTimeout  = 30 * time.Second
	probeTimeout  = time.Minute
	// unreadQuiet is how long a fault has to stay away when a new build runs
	// and its source is not at hand to say whether the message still exists.
	unreadQuiet = 14 * 24 * time.Hour
	// A fault nobody took is given to a session again, after a day and then
	// ever later. Another with the same message waits for the first.
	wakeAgain, wakeAtMost, wakeCause = 24 * time.Hour, 7 * 24 * time.Hour, 6 * time.Hour
	forget                           = 90 * 24 * time.Hour
)

// deferral is in the error of a run or a turn that waits for the model's
// quota or for it to come back. It runs again by itself.
const deferral = "harness unavailable"

// checkName is the fault's gone_when check, and what the checker is called in
// the record.
const checkName = "selfcheck"

// selfAccount is the one key of the boundary map that belongs to KARMAX itself.
var selfAccount = work.AccountKey("karmax", "self")

// Source reads what failed and what worked in [from, to).
type Source func(ctx context.Context, from, to time.Time) ([]Outcome, error)

// Probe exercises one path and says whether it works.
type Probe func(ctx context.Context) error

var (
	probesMu sync.Mutex
	probes   = map[string]Probe{}
)

// RegisterProbe gives a path a test of its own, for faults silence cannot
// prove gone. path is a source file in the repository, a directory of them
// ending in "/", or a loop's name.
func RegisterProbe(path string, p Probe) {
	probesMu.Lock()
	defer probesMu.Unlock()
	probes[path] = p
}

// Options are what a Checker works with. Store and Work are required.
type Options struct {
	Store *store.Store
	Work  work.Service
	// Sources default to StoreSource. What this process logs is always read.
	Sources []Source
	// Decide says how serious a fault is. Nil, or an error, leaves it unjudged.
	Decide func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error)
	// Tell reaches the operator. It must not depend on Decide, which may be
	// the thing that is broken. An error, ErrLater among them, leaves it to
	// the next check.
	Tell func(ctx context.Context, n Notice) error
	// Wake asks a session to look at the first of these, which nobody has.
	// The others show the same message.
	Wake func(ctx context.Context, items []work.Item) error
	// Runs says whether a loop, or the agent of a turn, is still set up to
	// run. Nil takes it that all are.
	Runs func(path string) bool
	// Build identifies the running binary, and Code reads a source file as it
	// was built. Without Code a new build has to be proven by a probe.
	Build string
	Code  func(path string) ([]byte, error)
	// Probes add to those registered.
	Probes map[string]Probe
	// Changes are the changes made outside this process, such as ships.
	Changes func() ([]Change, error)
	Now     func() time.Time
	Log     *zap.Logger
}

// Notice is one message to the operator: something needs them, or is over.
type Notice struct {
	Title, Text string
	Over        bool
	// Critical: work is being lost now. Anything else waits for the end of
	// their quiet hours.
	Critical bool
}

// ErrLater is Tell's answer when this is not the time.
var ErrLater = errors.New("selfcare: held until the operator's quiet hours end")

// Checker finds faults and is the only thing that closes them.
type Checker struct {
	o     Options
	tap   *logTap
	mu    sync.Mutex
	crash func(at string) bool // a test stops the check here
}

// Change is one change KARMAX made to itself. A fault that comes back after a
// change to its path has survived an attempt to fix it.
type Change struct {
	ID    string   `json:"id"`
	At    int64    `json:"at"`    // Unix milliseconds; now when 0
	Kind  string   `json:"kind"`  // recipe, config or code
	Files []string `json:"files"` // in the repository, or "recipe:<name>"
	Item  string   `json:"item,omitempty"`
	What  string   `json:"what,omitempty"`
	// Restored: the earlier version was put back, which attempts nothing.
	Restored bool `json:"restored,omitempty"`
}

// fault is what the checker remembers of one fault. Times are Unix
// milliseconds.
type fault struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	Path     string `json:"path"`
	Template string `json:"template"`
	Reason   string `json:"reason,omitempty"` // the last one, of a service
	// Item is "" until the fault is worth one; see worthAnItem.
	Item      string  `json:"item,omitempty"`
	First     int64   `json:"first"`
	Last      int64   `json:"last"`
	Count     int     `json:"count"`
	Appeared  []int64 `json:"appeared"`
	Successes int     `json:"successes"`
	Probed    bool    `json:"probed,omitempty"` // a probe passed since Last
	Unproven  bool    `json:"unproven,omitempty"`
	Build     string  `json:"build,omitempty"` // that logged it last

	Attempts int      `json:"attempts"`
	Tried    []string `json:"tried,omitempty"` // changes already counted
	Paying   bool     `json:"paying,omitempty"`
	Verdict  *verdict `json:"verdict,omitempty"`
	Shown    string   `json:"shown,omitempty"` // what the item was last given

	Alert     string `json:"alert,omitempty"`     // that told the operator of it
	Given     int64  `json:"given,omitempty"`     // to the operator
	Dismissed int64  `json:"dismissed,omitempty"` // by the operator
	// DismissedAs is how bad it was then.
	DismissedAs string `json:"dismissed_as,omitempty"`
	Woken       int64  `json:"woken,omitempty"`
	Wakes       int    `json:"wakes,omitempty"`
	Closing     int64  `json:"closing,omitempty"`
	Closed      int64  `json:"closed,omitempty"`

	related []work.Related
}

// New is a checker. It does nothing until Step or Run.
func New(o Options) (*Checker, error) {
	if o.Store == nil || o.Work == nil {
		return nil, errors.New("selfcare: a checker needs the store and the record of work")
	}
	if o.Work.Status().Mode == work.Off {
		return nil, errors.New("selfcare: faults are work items, and the record of work is off; set KARMAX_WORK")
	}
	if o.Sources == nil {
		o.Sources = []Source{StoreSource(o.Store)}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = zap.NewNop()
	}
	o.Work = o.Work.AsChecker(checkName)
	return &Checker{o: o, tap: processTap}, nil
}

// Run checks every ten minutes until ctx ends.
func (c *Checker) Run(ctx context.Context) {
	t := time.NewTimer(firstCheck)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if err := c.Step(ctx); err != nil && ctx.Err() == nil {
			c.o.Log.Error("the self-check could not finish", zap.Error(err))
		}
		t.Reset(Every)
	}
}

// StoreSource reads the runs, turns and deliveries the database records.
func StoreSource(st *store.Store) Source {
	return func(_ context.Context, from, to time.Time) ([]Outcome, error) {
		var out []Outcome
		for _, q := range []struct {
			kind, prefix string
			read         func(from, to time.Time) ([]store.PathOutcome, error)
		}{
			{KindRun, "", st.RunOutcomes},
			{KindTurn, "turn:", st.TurnOutcomes},
			{KindDelivery, "delivery:", st.DeliveryOutcomes},
		} {
			rows, err := q.read(from, to)
			if err != nil {
				return nil, err
			}
			for _, r := range rows {
				out = append(out, Outcome{Kind: q.kind, Path: q.prefix + r.Name, Message: r.Error, OK: r.OK, At: r.At, Began: r.Began})
			}
		}
		return out, nil
	}
}

// Changed records a change KARMAX made to itself.
func (c *Checker) Changed(ch Change) error {
	return saveChange(c.o.Store, c.o.Now(), ch)
}

func saveChange(st *store.Store, now time.Time, ch Change) error {
	if ch.At == 0 {
		ch.At = now.UnixMilli()
	}
	if ch.ID == "" {
		ch.ID = digest(fmt.Sprint(ch.At, ch.Kind, ch.Files, ch.What))[:16]
	}
	row, err := rowOf("change", ch.ID, ch.At, ch)
	if err != nil {
		return err
	}
	return st.SaveSelfcare(row)
}

func rowOf(kind, id string, at int64, v any) (store.SelfcareRow, error) {
	b, err := json.Marshal(v)
	return store.SelfcareRow{Kind: kind, ID: id, At: at, Doc: string(b)}, err
}

func loadRows[T any](st *store.Store, kind string) ([]*T, error) {
	rows, err := st.SelfcareRows(kind)
	if err != nil {
		return nil, err
	}
	out := make([]*T, 0, len(rows))
	for _, r := range rows {
		v := new(T)
		if err := json.Unmarshal([]byte(r.Doc), v); err != nil {
			return nil, fmt.Errorf("selfcare: %s %s: %w", kind, r.ID, err)
		}
		out = append(out, v)
	}
	return out, nil
}

func faultRows(faults []*fault) []store.SelfcareRow {
	rows := make([]store.SelfcareRow, 0, len(faults)+1)
	for _, f := range faults {
		r, _ := rowOf("fault", f.ID, f.Last, f) // numbers and strings only
		rows = append(rows, r)
	}
	return rows
}

func (c *Checker) save(faults ...*fault) error { return c.o.Store.SaveSelfcare(faultRows(faults)...) }

var errCrash = errors.New("selfcare: stopped by a test")

func (c *Checker) stops(at string) bool { return c.crash != nil && c.crash(at) }

// round is one check.
type round struct {
	c       *Checker
	now     time.Time
	faults  []*fault
	byID    map[string]*fault
	changes []*Change
	alerts  []*alert
	place   work.Arrival
	where   string
}

// Step is one check: record what failed, then act on every fault that is open.
func (c *Checker) Step(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := &round{c: c, now: c.o.Now(), byID: map[string]*fault{}, place: work.Arrival{Accounts: []string{selfAccount}}}
	if err := r.load(ctx); err != nil {
		return err
	}
	if err := r.dropped(ctx); err != nil {
		return err
	}
	if err := r.record(ctx); err != nil {
		return err
	}
	return r.act(ctx)
}

// dropped takes an item the operator had and dropped as dismissed: nobody else
// drops what is theirs. Before record, which would open it again.
func (r *round) dropped(ctx context.Context) error {
	for _, f := range r.faults {
		if f.Closed != 0 || f.Item == "" || f.Closing != 0 {
			continue
		}
		it, _, err := r.c.o.Work.Lookup(ctx, r.where, f.ref())
		if errors.Is(err, work.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if dropped(it) {
			if err := r.dismiss(f); err != nil {
				return err
			}
		}
	}
	return nil
}

// dropped: by the operator, who is the only one the record lets do that.
func dropped(it work.Item) bool {
	return it.Status == work.Dropped && it.Owner.Kind == work.Operator
}

func (r *round) dismiss(f *fault) error {
	f.Dismissed, f.DismissedAs = r.now.UnixMilli(), f.severity()
	f.Closed = f.Dismissed
	return r.c.save(f)
}

func (r *round) load(ctx context.Context) (err error) {
	if r.faults, err = loadRows[fault](r.c.o.Store, "fault"); err != nil {
		return err
	}
	for _, f := range r.faults {
		r.byID[f.ID] = f
	}
	if r.changes, err = loadRows[Change](r.c.o.Store, "change"); err != nil {
		return err
	}
	if r.c.o.Changes != nil {
		more, err := r.c.o.Changes()
		if err != nil {
			return fmt.Errorf("read what was shipped: %w", err)
		}
		for i := range more {
			r.changes = append(r.changes, &more[i])
		}
	}
	sort.SliceStable(r.changes, func(i, j int) bool { return r.changes[i].At < r.changes[j].At })

	if r.where, err = r.c.o.Work.Boundary(ctx, r.place); err != nil {
		return err
	}
	return nil
}

type cursor struct {
	Until time.Time `json:"until"`
}

// record turns what happened since the last check into faults and their items.
// All of it is remembered at once at the end; run again after a crash, the
// same outcomes give the same event ids, which the record of work ignores.
func (r *round) record(ctx context.Context) error {
	c := r.c
	from, to := r.now.Add(-firstLook), r.now.Add(-settle)
	at, err := loadRows[cursor](c.o.Store, "cursor")
	if err != nil {
		return err
	}
	if len(at) > 0 {
		from = at[0].Until
	}
	if !from.Before(to) {
		return nil
	}
	seen := c.tap.read(to)
	for _, src := range c.o.Sources {
		more, err := src(ctx, from, to)
		if err != nil {
			return fmt.Errorf("read what failed: %w", err)
		}
		seen = append(seen, more...)
	}
	sort.SliceStable(seen, func(i, j int) bool { return seen[i].At.Before(seen[j].At) })

	touched, failed := map[*fault]bool{}, map[*fault]bool{}
	for _, o := range seen {
		if !o.OK && strings.Contains(o.Message, deferral) {
			continue // neither worked nor failed
		}
		if o.OK {
			for _, f := range r.on(o.Kind, o.Path) {
				r.worked(f, o)
				touched[f] = true
			}
			continue
		}
		f := r.failed(o)
		touched[f], failed[f] = true, true
		if o.Kind != KindLog {
			// Whatever a run, a turn or a call fails with, it did not work.
			for _, other := range r.on(o.Kind, o.Path) {
				other.Successes = 0
				touched[other] = true
			}
		}
	}
	for f := range failed {
		if f.Dismissed != 0 {
			continue
		}
		if f.Item != "" || r.worthAnItem(f) {
			if err := r.place1(ctx, f); err != nil {
				return err
			}
		}
	}
	if c.stops("recorded") {
		return errCrash
	}

	var rows []store.SelfcareRow
	for f := range touched {
		row, err := rowOf("fault", f.ID, f.Last, f)
		if err != nil {
			return err
		}
		rows = append(rows, row)
	}
	row, err := rowOf("cursor", "outcomes", to.UnixMilli(), cursor{Until: to})
	if err != nil {
		return err
	}
	if err := c.o.Store.SaveSelfcare(append(rows, row)...); err != nil {
		return err
	}
	c.tap.drop(to)
	return nil
}

// on are the open faults of a path.
func (r *round) on(kind, path string) []*fault {
	var out []*fault
	for _, f := range r.faults {
		if f.Kind == kind && f.Path == path && f.Closed == 0 {
			out = append(out, f)
		}
	}
	return out
}

func (r *round) worked(f *fault, o Outcome) {
	if o.Began.UnixMilli() <= f.Last {
		return
	}
	f.Successes++
	if f.Item == "" {
		// Not every call fails, so it was a slip and the count starts again.
		f.Count = 0
	}
}

// failed puts one failure on its fault, new or known.
func (r *round) failed(o Outcome) *fault {
	at := o.At.UnixMilli()
	tpl := Template(o.Message)
	reason := ""
	if o.Kind == KindCall {
		// One service being down is one fault, whatever it answers.
		tpl, reason = "every call fails", tpl
	}
	id := Fingerprint(o.Kind, o.Path, tpl)
	f := r.byID[id]
	if f == nil {
		if len(r.on(o.Kind, o.Path)) >= maxTemplates {
			tpl = "(further errors)"
			id = Fingerprint(o.Kind, o.Path, tpl)
			f = r.byID[id]
		}
		if f == nil {
			f = &fault{ID: id, Kind: o.Kind, Path: o.Path, Template: tpl, First: at}
			r.faults, r.byID[id] = append(r.faults, f), f
			r.inherit(f)
		}
	}
	if f.Dismissed != 0 && at-f.Dismissed < dismissedFor.Milliseconds() {
		f.Paying = f.Paying || needsPaying(o.Message)
		if rank(f.severity()) <= rank(f.DismissedAs) {
			f.Count++
			f.Last = max(f.Last, at)
			return f
		}
	}
	if f.Closed != 0 {
		if at-f.Closed > reopenWithin.Milliseconds() {
			// Too long ago to be the same work: the record starts a new item.
			f.First, f.Attempts, f.Tried, f.Verdict = at, 0, nil, nil
		}
		f.Closed, f.Dismissed, f.Given, f.Woken, f.Wakes, f.Unproven, f.Paying = 0, 0, 0, 0, 0, false, false
	}
	if f.Item == "" && f.Count == 0 {
		f.First, f.Appeared = at, nil
	}
	for _, ch := range r.changes {
		if !ch.Restored && ch.At > f.First && ch.At < o.Began.UnixMilli() && ch.For(f) && !has(f.Tried, ch.ID) {
			f.Attempts++
			f.Tried = append(f.Tried, ch.ID)
		}
	}
	if n := len(f.Appeared); n == 0 || at-f.Last > sameAppear.Milliseconds() {
		if f.Appeared = append(f.Appeared, at); n == maxAppears {
			f.Appeared = f.Appeared[1:]
		}
	}
	f.Count++
	f.Last = max(f.Last, at)
	f.Successes, f.Probed, f.Closing, f.Build = 0, false, 0, r.c.o.Build
	if reason != "" {
		f.Reason = reason
	}
	f.Paying = f.Paying || needsPaying(o.Message)
	return f
}

// inherit links a new fault to those a recent change to its path was made to
// fix. Their failed attempts are its own: moving a fault is not fixing it.
func (r *round) inherit(f *fault) {
	for _, ch := range r.changes {
		if ch.Restored || ch.At >= f.First || f.First-ch.At > linkWithin.Milliseconds() || !changedPath(ch, f.Path) {
			continue
		}
		for _, was := range r.faults {
			if was == f || was.Item == "" || was.First >= ch.At || was.Closed != 0 && was.Closed < ch.At || !ch.For(was) {
				continue
			}
			f.Attempts = max(f.Attempts, was.Attempts)
			linked := false
			for _, l := range f.related {
				linked = linked || l.Item == was.Item
			}
			if !linked {
				f.related = append(f.related, work.Related{Item: was.Item, P: 1})
			}
		}
	}
}

// For reports whether the change says it was made for this fault. That it
// touches the same file says nothing: other work does so every day.
func (ch *Change) For(f *fault) bool { return ch.Item != "" && ch.Item == f.Item }

func changedPath(ch *Change, path string) bool {
	for _, file := range ch.Files {
		// A line logged from package main names its file without the first
		// directories.
		if file == path || strings.HasSuffix(file, "/"+path) && strings.Contains(path, "/") {
			return true
		}
	}
	return false
}

func has(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// worthAnItem: a call to a service may fail now and then; it is a fault when
// all of them do, or when it will not work again by itself.
func (r *round) worthAnItem(f *fault) bool {
	return f.Kind != KindCall || f.Paying || f.Count >= allCallsFail
}

func (f *fault) ref() work.Ref {
	return work.Ref{Kind: "fault", Key: f.Kind + ":" + f.Path + ":" + f.ID}
}

func (f *fault) title() string {
	switch f.Kind {
	case KindRun:
		return f.Path + " fails: " + f.Template
	case KindTurn:
		return "turns of " + strings.TrimPrefix(f.Path, "turn:") + " fail: " + f.Template
	case KindDelivery:
		return strings.TrimPrefix(f.Path, "delivery:") + " was given up on: " + f.Template
	case KindCall:
		return "every call to the " + f.Path + " fails: " + f.Reason
	}
	return f.Path + ": " + f.Template
}

// place1 puts the fault's newest failure on its item.
func (r *round) place1(ctx context.Context, f *fault) error {
	return r.event(ctx, f, fmt.Sprintf("%s:%s:%d", checkName, f.ID, f.Last), fmt.Sprintf("seen %d times", f.Count))
}

func (r *round) event(ctx context.Context, f *fault, id, what string) error {
	p, err := r.c.o.Work.Create(ctx, work.Event{
		ID: id, Arrival: r.place, Refs: []work.Ref{f.ref()}, Kind: work.KindFault,
		Title: f.title(), What: what, At: time.UnixMilli(f.Last), Severity: f.severity(),
		GoneWhen: work.GoneWhen{Check: checkName, QuietS: int64(minQuiet / time.Second), Successes: needSuccesses},
	}, f.related)
	if err != nil {
		return fmt.Errorf("record a fault: %w", err)
	}
	if f.Item != p.Item.ID {
		f.Item, f.Shown = p.Item.ID, ""
	}
	return nil
}

func (r *round) me(why string) work.Actor {
	return work.Actor{Kind: work.Loop, Session: checkName, Reason: "the fault checker: " + why}
}

// act does what each open fault needs. One that cannot be done is logged and
// tried again at the next check; it does not hold up the others.
func (r *round) act(ctx context.Context) error {
	c := r.c
	var open []*fault
	items := map[*fault]work.Item{}
	for _, f := range r.faults {
		if f.Closed != 0 || f.Item == "" {
			continue
		}
		it, err := r.stillOpen(ctx, f)
		if err != nil {
			return err
		}
		if f.Closed == 0 {
			open = append(open, f)
			items[f] = it
		}
	}
	c.judge(ctx, open, items)

	var wake, tell []*fault
	for _, f := range open {
		it := items[f]
		if err := r.show(ctx, f, it); err != nil {
			c.o.Log.Error("a fault's item could not be updated", zap.String("item", f.Item), zap.Error(err))
			continue
		}
		if stop, why := f.forOperator(); stop {
			if err := r.give(ctx, f, it, why); err != nil {
				c.o.Log.Warn("a fault could not be given to the operator; trying again at the next check",
					zap.String("item", f.Item), zap.Error(err))
			}
			tell = append(tell, f)
		} else if it.Owner.Kind == "" && !f.noise() {
			wake = append(wake, f)
		}
	}
	if err := r.alert(ctx, tell); err != nil {
		return err
	}
	if err := r.wake(ctx, wake, items); err != nil {
		c.o.Log.Warn("no session could be woken for a fault; trying again at the next check", zap.Error(err))
	}
	if err := r.close(ctx, open, items); err != nil {
		return err
	}
	if err := r.allClear(ctx); err != nil {
		return err
	}
	return r.forget()
}

// stillOpen puts back an item somebody else closed, and remembers one this
// checker closed just before it stopped.
func (r *round) stillOpen(ctx context.Context, f *fault) (work.Item, error) {
	it, _, err := r.c.o.Work.Lookup(ctx, r.where, f.ref())
	if err == nil && it.Status.Live() {
		if f.Item != it.ID {
			f.Item, f.Shown = it.ID, ""
			err = r.c.save(f)
		}
		return it, err
	}
	if err != nil && !errors.Is(err, work.ErrNotFound) {
		return it, err
	}
	if err == nil && dropped(it) && f.Closing == 0 {
		return it, r.dismiss(f)
	}
	if err == nil && f.Closing != 0 {
		f.Closed, f.Closing = f.Closing, 0
		return it, r.c.save(f)
	}
	if err == nil && it.Dismissed != nil {
		// The operator's word. The record brings it back when it is seen again
		// a week later, or worse than it was.
		f.Closed = r.now.UnixMilli()
		return it, r.c.save(f)
	}
	if err := r.event(ctx, f, fmt.Sprintf("%s:%s:open:%d", checkName, f.ID, r.now.UnixMilli()), "closed without its check; open again"); err != nil {
		return it, err
	}
	if it, _, err = r.c.o.Work.Lookup(ctx, r.where, f.ref()); err != nil {
		return it, err
	}
	return it, r.c.save(f)
}

// show gives the item the fault's severity and what is known of it.
func (r *round) show(ctx context.Context, f *fault, it work.Item) error {
	severity, summary := f.severity(), f.summary()
	if shown := severity + "\n" + summary; shown != f.Shown {
		if _, err := r.c.o.Work.Update(ctx, it.ID, r.me("what is known of it changed"), work.Change{Severity: &severity, Summary: &summary}); err != nil {
			return err
		}
		f.Shown = shown
		return r.c.save(f)
	}
	return nil
}

// forOperator: KARMAX cannot or may no longer fix this one itself.
func (f *fault) forOperator() (bool, string) {
	switch {
	case f.Paying:
		return true, "It has to be paid for, or needs credits, and only you can pay."
	case f.Attempts >= maxAttempts:
		return true, fmt.Sprintf("KARMAX tried %d times to fix it and has stopped.", f.Attempts)
	case f.Verdict != nil && f.Verdict.operators():
		return true, "It looks like something only you can put right."
	}
	return false, ""
}

// give makes the item the operator's, whose items every session leaves alone.
// A session that has it keeps it until it lets go. Once: given back by the
// operator, it stays given back.
func (r *round) give(ctx context.Context, f *fault, it work.Item, why string) error {
	if f.Given != 0 {
		return nil
	}
	if it.Owner.Kind != work.Operator {
		_, err := r.c.o.Work.Release(ctx, it.ID, r.me(why), work.Actor{Kind: work.Operator})
		if errors.Is(err, work.ErrOwned) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	f.Given = r.now.UnixMilli()
	return r.c.save(f)
}

func (r *round) wake(ctx context.Context, faults []*fault, items map[*fault]work.Item) error {
	if r.c.o.Wake == nil {
		return nil
	}
	now := r.now.UnixMilli()
	asked := map[string]int64{} // by message, when a session was last asked
	for _, f := range r.faults {
		asked[f.Template] = max(asked[f.Template], f.Woken)
	}
	var due []*fault
	for _, f := range faults {
		again := min(wakeAgain<<max(f.Wakes-1, 0), wakeAtMost).Milliseconds()
		if (f.Woken == 0 || f.Last > f.Woken && now-f.Woken >= again) && now-asked[f.Template] >= wakeCause.Milliseconds() {
			due = append(due, f)
		}
	}
	if len(due) == 0 {
		return nil
	}
	sort.SliceStable(due, func(i, j int) bool {
		if a, b := rank(due[i].severity()), rank(due[j].severity()); a != b {
			return a > b
		}
		return due[i].Woken < due[j].Woken
	})
	f := due[0]
	its := []work.Item{items[f]}
	for _, other := range faults {
		if other != f && other.Template == f.Template {
			its = append(its, items[other])
		}
	}
	for i := range its {
		// As it is now, with the severity show gave it.
		it, err := r.c.o.Work.Get(ctx, its[i].ID)
		if err != nil {
			return err
		}
		its[i] = it
	}
	if err := r.c.o.Wake(ctx, its); err != nil {
		return err
	}
	f.Woken = now
	f.Wakes = min(f.Wakes+1, 8)
	return r.c.save(f)
}

// quiet is how long the fault has to stay away.
func (f *fault) quiet() time.Duration {
	var gaps []int64
	for i := 1; i < len(f.Appeared); i++ {
		gaps = append(gaps, f.Appeared[i]-f.Appeared[i-1])
	}
	if len(gaps) == 0 {
		return minQuiet
	}
	sort.Slice(gaps, func(i, j int) bool { return gaps[i] < gaps[j] })
	return max(minQuiet, 3*time.Duration(gaps[len(gaps)/2])*time.Millisecond)
}

// gone reports whether a fault may be closed, and why.
func (r *round) gone(ctx context.Context, f *fault) (bool, string) {
	silent := time.Duration(r.now.UnixMilli()-f.Last) * time.Millisecond
	if silent < f.quiet() {
		return false, ""
	}
	heard, known := true, true
	if f.Kind == KindLog && f.Build != r.c.o.Build {
		heard, known = stillLogged(r.c.o.Code, f.Path, f.Template)
	}
	if (heard || !known && silent >= unreadQuiet) && f.Successes >= needSuccesses {
		return true, fmt.Sprintf("quiet for %s, and it worked %d times since", silent.Round(time.Hour), f.Successes)
	}
	p := r.c.probe(f.Path)
	if p == nil {
		if known && !heard && !f.Unproven {
			// Said once, so whoever works on it knows what is missing.
			f.Unproven = true
			if err := r.c.save(f); err == nil {
				_, _ = r.c.o.Work.AddNote(ctx, work.Note{Item: f.Item, By: checkName, ExpiresAt: r.now.Add(linkWithin).Unix(),
					Text: "The message of this fault is no longer logged as an error in " + f.Path +
						", so silence does not show it is gone. A probe for this path has to pass, and none is registered (selfcare.RegisterProbe); or the operator dismisses it."})
			}
		}
		return false, ""
	}
	pctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	if err := p(pctx); err != nil {
		f.Successes, f.Probed = 0, false
	} else {
		f.Successes, f.Probed = f.Successes+1, true
	}
	if err := r.c.save(f); err != nil {
		return false, ""
	}
	return f.Probed && f.Successes >= needSuccesses,
		fmt.Sprintf("quiet for %s, and its probe passes", silent.Round(time.Hour))
}

func (c *Checker) probe(path string) Probe {
	probesMu.Lock()
	defer probesMu.Unlock()
	for {
		if p := c.o.Probes[path]; p != nil {
			return p
		}
		if p := probes[path]; p != nil {
			return p
		}
		i := strings.LastIndex(strings.TrimSuffix(path, "/"), "/")
		if i < 0 {
			return nil
		}
		path = path[:i+1]
	}
}

// removed: what failed no longer exists or was switched off, so it will never
// work three times either.
func (r *round) removed(f *fault) bool {
	return r.c.o.Runs != nil && (f.Kind == KindRun || f.Kind == KindTurn) &&
		r.now.UnixMilli()-f.Last >= minQuiet.Milliseconds() && !r.c.o.Runs(f.Path)
}

// close finishes the items whose every fault is gone.
func (r *round) close(ctx context.Context, open []*fault, items map[*fault]work.Item) error {
	type group struct {
		faults  []*fault
		gone    bool
		removed bool
		why     string
	}
	groups, order := map[string]*group{}, []string{}
	for _, f := range open {
		id := items[f].ID
		g := groups[id]
		if g == nil {
			g = &group{gone: true}
			groups[id], order = g, append(order, id)
		}
		g.faults = append(g.faults, f)
		if r.removed(f) {
			g.removed = true
			continue
		}
		ok, why := r.gone(ctx, f)
		g.gone, g.why = g.gone && ok, why
	}
	for _, id := range order {
		g := groups[id]
		if !g.gone {
			continue
		}
		least := g.faults[0].Successes
		for _, f := range g.faults {
			f.Closing = r.now.UnixMilli()
			least = min(least, f.Successes)
		}
		if err := r.c.save(g.faults...); err != nil {
			return err
		}
		var err error
		if g.removed {
			_, err = r.c.o.Work.Drop(ctx, id, r.me("it no longer runs"), "What failed was removed or switched off.")
		} else {
			_, err = r.c.o.Work.Finish(ctx, work.Finish{Item: id, By: r.me("its check passed"), Fact: true, CheckPassed: true, Successes: least, Outcome: "Gone: " + g.why + "."})
		}
		if errors.Is(err, work.ErrNotGone) {
			// Something else about it was put on the item lately.
			for _, f := range g.faults {
				f.Closing = 0
			}
			if err := r.c.save(g.faults...); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if r.c.stops("closed") {
			return errCrash
		}
		for _, f := range g.faults {
			f.Closed, f.Closing = f.Closing, 0
		}
		if err := r.c.save(g.faults...); err != nil {
			return err
		}
	}
	return nil
}

// ReadChanges reads the changes something outside the daemon wrote to a file,
// one JSON object a line. No file means none. A line cut short by a crash is
// passed over: the others still count.
func ReadChanges(path string) ([]Change, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Change
	for _, line := range strings.Split(string(b), "\n") {
		var ch Change
		if json.Unmarshal([]byte(line), &ch) == nil && ch.ID != "" && ch.At > 0 {
			out = append(out, ch)
		}
	}
	return out, nil
}
