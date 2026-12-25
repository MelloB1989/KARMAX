package work_test

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// The randomised test plays many small worlds. In each step up to eight things
// happen at once, some in this process and some in another one on the same
// database, which now and then dies halfway. Then everything stops, and what
// is stored is compared with what was accepted.
//
// KARMAX_WORK_RANDOM=10m runs it that long; KARMAX_WORK_SEED=<n> plays one
// world again. The seed fixes what is asked for, not how the goroutines and
// the two processes interleave. KARMAX_WORK_RANDOM_DB=<url> plays one world in
// that empty Postgres or MySQL database instead of SQLite.

const (
	randomWorlds = 8
	randomSteps  = 250
)

// foundBefore are worlds that showed a fault, played every time. What they
// showed has a test of its own too, since the interleaving is never the same:
// TestUntoldOwnersDoNotEndAnEpoch, TestAJoinCarriesADeadOwner,
// TestWorkOfTwoPullRequestsIsOneWithEither and
// TestNothingIsMadeOfAnItemThatHasYetToMove.
var foundBefore = []uint64{1798075023016188207, 1798075023016188360, 1798079415679713532, 1798081685411078871}

func TestRandomWork(t *testing.T) {
	if s := os.Getenv("KARMAX_WORK_SEED"); s != "" {
		seed, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		playWorld(t, seed)
		return
	}
	first := uint64(time.Now().UnixNano())
	if os.Getenv("KARMAX_WORK_RANDOM_DB") != "" {
		playWorld(t, first)
		return
	}
	if s := os.Getenv("KARMAX_WORK_RANDOM"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			t.Fatal(err)
		}
		end := time.Now().Add(d)
		var next, steps atomic.Uint64
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				for time.Now().Before(end) { // on after a failure: the next may be another
					seed := first + next.Add(1)
					t.Run(fmt.Sprint(seed), func(t *testing.T) { playWorld(t, seed) })
					steps.Add(randomSteps)
				}
			})
		}
		wg.Wait()
		t.Logf("%d worlds, %d steps in %v", next.Load(), steps.Load(), d)
		return
	}
	for i := range uint64(randomWorlds) {
		seed := first + i
		if int(i) < len(foundBefore) {
			seed = foundBefore[i]
		}
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			playWorld(t, seed)
		})
	}
}

// ── what can happen ─────────────────────────────────────────────────────────

type op struct {
	Do            string
	Ev            work.Event
	Item, Into    string
	Event         string
	By            work.Actor
	Ref, Boundary string
	Text          string
	Dead          []string
	Blind         bool // the sweep knows nobody
}

type result struct {
	Err      string // not an answer but a failure
	Refused  string // an answer: no
	Item     string
	Won      bool
	Epoch    int64
	Previous []string
	Named    []string // items a sweep named
}

type batch struct {
	Now   int64
	Ops   []op
	Crash int // exit after so many microseconds
}

type setClock struct{ at atomic.Int64 }

func (c *setClock) Now() time.Time { return time.Unix(c.at.Load(), 0).UTC() }

var answers = []error{work.ErrNotFound, work.ErrOwned, work.ErrStale, work.ErrBoundary, work.ErrNotSame, work.ErrState, work.ErrNotGone, work.ErrInvalid}

func carryOut(e *work.Engine, o op) (r result) {
	var err error
	item := func(it work.Item, e error) { r.Item, r.Epoch, err = it.ID, it.Epoch, e }
	switch o.Do {
	case "event":
		var p work.Placed
		if p, err = e.Attach(ctx, o.Ev); err == nil && p.How == work.Unmatched {
			p, err = e.Create(ctx, o.Ev, nil)
		}
		r.Item = p.Item.ID
	case "claim":
		var c work.Claimed
		c, err = e.Claim(ctx, work.Claim{Item: o.Item, By: o.By})
		r.Item, r.Epoch, r.Won = c.Item.ID, c.Item.Epoch, c.Won
		if c.Previous != nil {
			r.Previous = c.Previous.Sessions
		}
	case "release":
		item(e.Release(ctx, o.Item, o.By, work.Actor{}))
	case "give":
		item(e.Release(ctx, o.Item, o.By, work.Actor{Kind: work.Orchestrator, Session: o.Into}))
	case "join":
		item(e.Join(ctx, o.Item, o.Into, o.By))
	case "split":
		item(e.Split(ctx, o.Item, o.Event, o.By))
	case "map":
		_, err = e.SetMapping(ctx, o.Ref, o.Boundary)
	case "note":
		_, err = e.AddNote(ctx, work.Note{Item: o.Item, Event: o.Event, Text: o.Text, ExpiresAt: 1 << 40})
	case "update":
		item(e.Update(ctx, o.Item, o.By, work.Change{Summary: &o.Text, NextStep: &o.Text}))
	case "finish":
		item(e.Finish(ctx, work.Finish{Item: o.Item, By: o.By, Outcome: o.Text}))
	case "drop":
		item(e.Drop(ctx, o.Item, o.By, o.Text))
	case "fold":
		var it work.Item
		if it, err = e.StartFold(ctx, o.Item); err == nil {
			item(e.FinishFold(ctx, it.ID))
		}
	case "beat":
		_, err = e.Heartbeat(ctx, work.Beat{Session: o.By.Session, Kind: o.By.Kind, Directory: "/w/" + o.By.Session})
	case "sweep":
		alive := func(_ contextT, it work.Item) work.Liveness {
			switch {
			case o.Blind:
				return work.LifeUnknown
			case slices.ContainsFunc(it.Owner.Sessions, func(s string) bool { return !slices.Contains(o.Dead, s) }):
				return work.Alive
			}
			return work.Dead
		}
		var s work.Swept
		s, err = e.Sweep(ctx, work.Sweep{Every: time.Minute, Alive: alive})
		for _, l := range [][]work.Item{s.Redeliver, s.TakenOver, s.Held, s.Stuck, s.Ownerless, s.Displaced} {
			r.Named = append(r.Named, ids(l)...)
		}
		if err == nil && o.Text != "" {
			for _, it := range append(s.Displaced, s.Ownerless[:min(1, len(s.Ownerless))]...) {
				if err = e.MarkTold(ctx, it); err != nil {
					break
				}
			}
		}
	}
	if err != nil {
		if slices.ContainsFunc(answers, func(a error) bool { return errors.Is(err, a) }) {
			r.Refused = err.Error()
		} else {
			r.Err = err.Error()
		}
	}
	return r
}

func atOnce(e *work.Engine, ops []op) []result {
	out := make([]result, len(ops))
	var wg sync.WaitGroup
	for i, o := range ops {
		wg.Go(func() { out[i] = carryOut(e, o) })
	}
	wg.Wait()
	return out
}

// ── the other process ───────────────────────────────────────────────────────

func openRandom(t testing.TB, path string) (*work.Engine, *store.Store, *setClock) {
	c := &setClock{}
	st := worktest.Store(t, path)
	return work.New(st, work.Options{Mode: work.On, Claims: true, Now: c.Now, Install: "random"}), st, c
}

// TestRandomWorkOther is the second process of TestRandomWork.
func TestRandomWorkOther(t *testing.T) {
	path := os.Getenv("KARMAX_WORK_RANDOM_OTHER")
	if path == "" {
		t.Skip("run by TestRandomWork")
	}
	e, _, c := openRandom(t, path)
	in := json.NewDecoder(os.Stdin)
	for {
		var b batch
		if err := in.Decode(&b); err != nil {
			return
		}
		c.at.Store(b.Now)
		if b.Crash > 0 {
			time.AfterFunc(time.Duration(b.Crash)*time.Microsecond, func() { os.Exit(3) })
		}
		out, _ := json.Marshal(atOnce(e, b.Ops))
		if b.Crash > 0 {
			select {} // it dies, done or not
		}
		fmt.Printf("answer %s\n", out)
	}
}

type other struct {
	t    testing.TB
	path string
	cmd  *exec.Cmd
	in   io.WriteCloser
	out  *bufio.Reader
}

func (o *other) start() {
	o.t.Helper()
	o.cmd = exec.Command(os.Args[0], "-test.run=^TestRandomWorkOther$", "-test.timeout=20m")
	o.cmd.Env = append(os.Environ(), "KARMAX_WORK_RANDOM_OTHER="+o.path)
	o.cmd.Stderr = os.Stderr
	in, err := o.cmd.StdinPipe()
	if err != nil {
		o.t.Fatal(err)
	}
	out, err := o.cmd.StdoutPipe()
	if err != nil {
		o.t.Fatal(err)
	}
	if err := o.cmd.Start(); err != nil {
		o.t.Fatal(err)
	}
	o.in, o.out = in, bufio.NewReader(out)
}

func (o *other) stop() { _ = o.in.Close(); _ = o.cmd.Wait() }

// run is nil when the process died before it answered.
func (o *other) run(b batch) []result {
	line, _ := json.Marshal(b)
	died := func() []result {
		if err := o.cmd.Wait(); b.Crash == 0 {
			o.t.Errorf("the other process ended by itself: %v", err)
		}
		o.start()
		return nil
	}
	if _, err := o.in.Write(append(line, '\n')); err != nil {
		return died() // it had the batch, and crashed before the write came back
	}
	for {
		s, err := o.out.ReadString('\n')
		if err != nil {
			return died()
		}
		if rest, ok := strings.CutPrefix(s, "answer "); ok {
			var out []result
			if err := json.Unmarshal([]byte(rest), &out); err != nil {
				o.t.Error(err)
			}
			return out
		}
	}
}

// ── the world and its model ─────────────────────────────────────────────────

type given struct {
	place      int
	pr, thread string
	ev         work.Event
	accepted   bool
	closed     int64 // when its item may be purged, 0 while it may not
}

type holding struct {
	item  string
	epoch int64
}

type world struct {
	t     testing.TB
	r     *rand.Rand
	seed  uint64
	step  int
	e     *work.Engine
	st    *store.Store
	clock *setClock
	other *other
	log   []string

	places []work.Arrival
	keys   []string
	events map[string]*given
	order  []string
	items  []string // every id ever answered
	kinds  map[string]work.OwnerKind
	living []string
	dead   []string
	made   int
	placed int
	// held is what each living session believes to have.
	held map[string]map[string]int64
	won  map[holding]string
	last map[string]work.Item // as the step before left them
}

func (w *world) fail(format string, a ...any) {
	w.t.Helper()
	w.t.Fatalf("seed %d, step %d: %s\nthe last steps:\n%s", w.seed, w.step, fmt.Sprintf(format, a...), strings.Join(w.log[max(0, len(w.log)-12):], "\n"))
}

func pick[T any](r *rand.Rand, of []T) T { return of[r.IntN(len(of))] }

func playWorld(t *testing.T, seed uint64) {
	path := os.Getenv("KARMAX_WORK_RANDOM_DB")
	if path == "" {
		path = filepath.Join(t.TempDir(), "k.db")
	}
	w := &world{t: t, seed: seed, r: rand.New(rand.NewPCG(seed, 1)), events: map[string]*given{}, kinds: map[string]work.OwnerKind{},
		held: map[string]map[string]int64{}, won: map[holding]string{}}
	w.e, w.st, w.clock = openRandom(t, path)
	w.clock.at.Store(worktest.NewClock().Now().Unix())
	for i := range 4 { // chats, two to an account
		w.places = append(w.places, work.Arrival{Chats: []string{work.ChatKey(fmt.Sprint("conv:x:", i))}, Accounts: []string{work.AccountKey("x", fmt.Sprint(i/2))}})
	}
	for i := range 3 { // mail, and mail that came to two accounts
		w.places = append(w.places, work.Arrival{Accounts: []string{work.AccountKey("mail", fmt.Sprint(i))}})
	}
	w.places = append(w.places, work.Arrival{Accounts: []string{work.AccountKey("mail", "0"), work.AccountKey("mail", "1")}})
	for i := range 3 { // repositories
		w.places = append(w.places, work.Arrival{Owners: []string{work.OwnerKey("host", fmt.Sprint("org", i))}, ObjectIsEvent: true})
	}
	for _, p := range w.places {
		for _, k := range slices.Concat(p.Chats, p.Accounts, p.Owners) {
			if !slices.Contains(w.keys, k) {
				w.keys = append(w.keys, k)
			}
		}
	}
	w.other = &other{t: t, path: path}
	w.other.start()
	defer func() { w.other.stop() }()
	for w.step = range randomSteps {
		w.play()
	}
	// What GitLoom ends up with is what is here.
	clock := worktest.NewClock()
	srv := worktest.NewStateServer(t, func() time.Time { return clock.Now().Add(-20 * 365 * 24 * time.Hour) })
	rig := &copyRig{t: t, st: w.st, e: w.e, srv: srv}
	rig.cp = work.NewCopier(w.e, rig.client())
	rig.step()
	rig.same()
}

func mark(place int) string { return fmt.Sprintf("@p%d@", place) }

var reMark = regexp.MustCompile(`@p(\d+)@`)

func (w *world) someone() work.Actor {
	if w.r.IntN(12) == 0 {
		return operator
	}
	if len(w.living) < 6 || w.r.IntN(15) == 0 {
		w.made++
		s := fmt.Sprint("s", w.made)
		w.kinds[s] = pick(w.r, []work.OwnerKind{work.Task, work.Orchestrator, work.Loop, work.Fleet})
		w.living = append(w.living, s)
	}
	s := pick(w.r, w.living)
	return work.Actor{Kind: w.kinds[s], Session: s}
}

func (w *world) newOp() op {
	if len(w.items) == 0 {
		return w.newEvent()
	}
	o := op{Item: w.items[max(0, len(w.items)-1-w.r.IntN(25))], By: w.someone()}
	if hs := w.held[o.By.Session]; len(hs) > 0 && w.r.IntN(2) == 0 {
		for _, id := range slices.Sorted(maps(hs)) { // something it has, with the epoch it was given
			o.Item, o.By.Epoch = id, hs[id]
			break
		}
	}
	switch n := w.r.IntN(100); {
	case n < 30:
		return w.newEvent()
	case n < 50:
		o.Do = "claim"
		o.By.Epoch = 0
	case n < 55:
		o.Do = "release"
	case n < 60:
		o.Do, o.Into = "give", w.someone().Session
		if w.kinds[o.Into] != work.Orchestrator {
			o.Into = ""
		}
	case n < 66:
		o.Do, o.Into, o.By = "join", pick(w.r, w.items), operator
	case n < 70:
		o.Do, o.Event, o.By = "split", pick(w.r, w.order), operator
		if it, ok := w.itemOf(o.Event); ok {
			o.Item = it
		}
	case n < 76:
		o.Do, o.Ref, o.Boundary = "map", pick(w.r, w.keys), pick(w.r, []string{"alpha", "beta", "gamma"})
	case n < 80:
		o.Do = "finish"
	case n < 82:
		o.Do = "drop"
	case n < 84:
		o.Do = "fold"
	case n < 88:
		o.Do = "beat"
	case n < 94:
		o.Do = pick(w.r, []string{"note", "update"})
		o.Event = pick(w.r, w.order)
		if o.Do == "note" {
			o.Item, _ = w.itemOf(o.Event)
		}
	default:
		o.Do, o.Dead, o.Blind = "sweep", slices.Clone(w.dead), w.r.IntN(4) == 0
		if w.r.IntN(3) == 0 {
			o.Text = "tell"
		}
	}
	return o
}

func maps(m map[string]int64) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func (w *world) newEvent() op {
	var late []string
	for _, id := range w.order {
		if !w.events[id].accepted {
			late = append(late, id)
		}
	}
	if len(late) > 0 && w.r.IntN(2) == 0 || len(w.order) > 0 && w.r.IntN(12) == 0 {
		if len(late) == 0 {
			late = w.order[max(0, len(w.order)-10):] // delivered twice
		}
		return op{Do: "event", Ev: w.events[pick(w.r, late)].ev}
	}
	g := &given{place: w.r.IntN(len(w.places))}
	w.placed++
	id := fmt.Sprint("e", w.placed)
	a := w.places[g.place]
	g.ev = work.Event{ID: id, Title: mark(g.place) + " " + id, What: mark(g.place), At: w.clock.Now(), Arrival: a}
	if a.ObjectIsEvent {
		_, org, _ := strings.Cut(strings.TrimPrefix(a.Owners[0], "owner:"), ":")
		g.pr = fmt.Sprintf("%s/repo#%d", org, w.r.IntN(3))
		g.ev.Refs = append(g.ev.Refs, work.Ref{Kind: work.RefPR, Key: g.pr})
	} else if w.r.IntN(3) > 0 {
		g.thread = fmt.Sprint("thread", w.r.IntN(5))
		g.ev.Refs = append(g.ev.Refs, work.Ref{Kind: work.RefThread, Key: g.thread})
	}
	w.events[id], w.order = g, append(w.order, id)
	return op{Do: "event", Ev: g.ev}
}

func (w *world) itemOf(event string) (id string, ok bool) {
	if err := w.st.WorkRead(func(t *store.WorkTx) error {
		row, found, err := t.Event(event)
		id, ok = row.ItemID, found
		return err
	}); err != nil {
		w.fail("%v", err)
	}
	return
}

func (w *world) play() {
	switch n := w.r.IntN(100); {
	case n < 60:
		w.clock.at.Add(w.r.Int64N(300))
	case n < 75:
		w.clock.at.Add(w.r.Int64N(6 * 3600))
	case n < 80:
		w.clock.at.Add(w.r.Int64N(20 * 24 * 3600))
	case n < 84:
		w.clock.at.Add(-w.r.Int64N(3 * 24 * 3600))
	}
	if len(w.living) > 0 && w.r.IntN(10) == 0 {
		i := w.r.IntN(len(w.living))
		w.dead = append(w.dead, w.living[i])
		delete(w.held, w.living[i])
		w.living = slices.Delete(w.living, i, i+1)
	}
	var here, there []op
	moving := false
	for range 1 + w.r.IntN(8) {
		o := w.newOp()
		moving = moving || o.Do == "map" || o.Do == "join" || o.Do == "split"
		if w.r.IntN(2) == 0 {
			here = append(here, o)
		} else {
			there = append(there, o)
		}
	}
	// Who writes about one item has read it. What they wrote before a map
	// change that is under way right now is theirs to have written, so words
	// are only written in steps that move nothing.
	words := func(ops []op) (out []op) {
		for _, o := range ops {
			switch o.Do {
			case "note":
				o.Text = "note " + mark(w.events[o.Event].place)
			case "update", "finish", "drop":
				o.Text = "says nothing"
				if at, ok := w.home(o.Item); ok && !moving {
					o.Text = mark(at)
				}
			}
			if o.Do == "note" && (moving || o.Item == "") {
				continue
			}
			out = append(out, o)
		}
		return
	}
	here, there = words(here), words(there)
	b := batch{Now: w.clock.at.Load(), Ops: there}
	if len(there) > 0 && w.r.IntN(12) == 0 {
		b.Crash = 1 + w.r.IntN(4000)
	}
	line := fmt.Sprintf("%d at %s:", w.step, w.clock.Now().Format("01-02 15:04"))
	var mine, theirs []result
	var wg sync.WaitGroup
	if len(there) > 0 {
		wg.Go(func() { theirs = w.other.run(b) })
	}
	mine = atOnce(w.e, here)
	wg.Wait()
	say := func(who string, ops []op, rs []result) {
		for i, o := range ops {
			r := "it died"
			if rs != nil {
				j, _ := json.Marshal(rs[i])
				r = string(j)
			}
			what := map[string]string{"event": o.Ev.ID, "map": o.Ref + "=" + o.Boundary}[o.Do]
			line += fmt.Sprintf("\n  %s %s %s%s %s %s by %s:%s/%d -> %s", who, o.Do, what, o.Item, o.Into, o.Event, o.By.Kind, o.By.Session, o.By.Epoch, r)
		}
	}
	say("here ", here, mine)
	say("there", there, theirs)
	w.log = append(w.log, line)
	w.settle(slices.Concat(here, there), slices.Concat(mine, fill(theirs, len(there))), theirs == nil && len(there) > 0, len(mine))
}

func fill(r []result, n int) []result {
	if r == nil {
		return make([]result, n)
	}
	return r
}

// home is the place of an item's own arrival.
func (w *world) home(id string) (int, bool) {
	it, err := w.e.Get(ctx, id)
	for err == nil && it.JoinedInto != "" {
		it, err = w.e.Get(ctx, it.JoinedInto)
	}
	if err != nil {
		return 0, false
	}
	for i, p := range w.places {
		a, _ := json.Marshal(p)
		b, _ := json.Marshal(it.Arrival)
		if string(a) == string(b) || p.ObjectIsEvent && slices.Equal(p.Owners, it.Arrival.Owners) {
			return i, true
		}
	}
	return 0, false
}

// settle takes the answers into the model and then checks everything.
func (w *world) settle(ops []op, rs []result, died bool, mine int) {
	t := w.t
	t.Helper()
	items, events := map[string]work.Item{}, map[string]store.WorkEventRow{}
	unsettled := 0
	words := map[string]string{} // where text was found, by boundary and mark
	found := func(boundary, where, text string) {
		for _, m := range reMark.FindAllStringSubmatch(text, -1) {
			words[boundary+" "+m[1]] = where
		}
	}
	if err := w.st.WorkRead(func(tx *store.WorkTx) error {
		all, err := tx.NotesOf("", "", "", 0, 0)
		if err != nil {
			return err
		}
		notes, noted := map[string]bool{}, map[string][]store.WorkNoteRow{}
		for _, n := range all {
			notes[n.ID] = true
			noted[n.ItemID] = append(noted[n.ItemID], n)
		}
		rows, err := tx.Items(store.WorkItemFilter{})
		if err != nil {
			return err
		}
		for _, r := range rows {
			var it work.Item
			if err := json.Unmarshal([]byte(r.Doc), &it); err != nil {
				return err
			}
			items[it.ID] = it
			found(it.Boundary, "item "+r.Doc, r.Doc)
			var evs []store.WorkEventRow
			if it.JoinedInto == "" { // else it has none, or they are missed below
				if evs, err = tx.Events(it.ID, "", 0); err != nil {
					return err
				}
			}
			for _, e := range evs {
				if e.Boundary != it.Boundary {
					w.fail("event %s is filed under %s and its item %s under %s", e.EventID, e.Boundary, it.ID, it.Boundary)
				}
				events[e.EventID] = e
				found(e.Boundary, "event "+e.EventID, e.Title+e.What+e.Outcome)
			}
			for _, n := range noted[it.ID] {
				if n.Boundary != it.Boundary {
					w.fail("note %s is filed under %s and its item under %s", n.ID, n.Boundary, it.Boundary)
				}
				found(n.Boundary, "note "+n.ID, n.Doc)
			}
		}
		un, err := tx.UnsettledMap()
		unsettled = len(un)
		if err != nil || w.step%10 != 0 {
			return err
		}
		out, err := tx.StateRows("", 1<<20)
		for _, r := range out {
			_, kind, _ := strings.Cut(r.Key, "/")
			there := true
			if id, is := strings.CutPrefix(kind, "item/"); is {
				_, there = items[id]
			} else if id, is := strings.CutPrefix(kind, "note/"); is {
				there = notes[id]
			}
			if r.PurgeAfter != 0 && r.PurgeAfter <= w.clock.Now().UnixMilli() || !there {
				continue // purged, but for the copier that this test runs only at the end; the clock may have gone back since
			}
			if r.ExpiresAt == 0 || r.ExpiresAt > w.clock.Now().UnixMilli() {
				found(r.Boundary, "outbox "+r.Key, r.Value)
			}
		}
		return err
	}); err != nil {
		w.fail("%v", err)
	}
	follow := func(id string) (work.Item, bool) {
		it, ok := items[id]
		for range 100 {
			if !ok || it.JoinedInto == "" {
				return it, ok
			}
			it, ok = items[it.JoinedInto]
		}
		w.fail("%s leads round in a circle", id)
		return it, false
	}

	// Answers.
	named := map[string]bool{} // items whose owner this step says something about
	name := func(id string) {
		// An old id leads to the item as long as it is there. A sweep in this
		// step may have purged it after somebody used it.
		for range 100 {
			named[id] = true
			if it, ok := follow(id); ok {
				named[it.ID] = true
				return
			}
			if id = w.last[id].JoinedInto; id == "" {
				return
			}
		}
	}
	anything := false
	swept := slices.ContainsFunc(ops, func(o op) bool { return o.Do == "sweep" })
	for i, o := range ops {
		r := rs[i]
		if died && i >= mine {
			name(o.Item) // whatever it did, nobody heard the answer
			name(o.Into)
			anything = anything || o.Do == "sweep"
			if o.Do == "event" {
				_, w.events[o.Ev.ID].accepted = events[o.Ev.ID]
			}
			continue
		}
		if r.Err != "" {
			w.fail("%s failed: %s", o.Do, r.Err)
		}
		for _, id := range r.Named {
			name(id)
		}
		if r.Refused != "" {
			continue
		}
		if r.Item != "" && !slices.Contains(w.items, r.Item) {
			w.items = append(w.items, r.Item)
		}
		switch o.Do {
		case "event":
			w.events[o.Ev.ID].accepted = true
		case "claim":
			if !r.Won {
				break
			}
			if len(r.Previous) > 0 || o.By.Kind == work.Operator || swept {
				name(r.Item) // a sweep at the same moment took it from a dead owner first, and need not list it any more
			}
			at, who := holding{r.Item, r.Epoch}, string(o.By.Kind)+":"+o.By.Session
			if was := w.won[at]; was != "" && was != who {
				w.fail("%s and %s both won %s at epoch %d", was, who, r.Item, r.Epoch)
			}
			w.won[at] = who
			if o.By.Kind != work.Operator {
				if w.held[o.By.Session] == nil {
					w.held[o.By.Session] = map[string]int64{}
				}
				w.held[o.By.Session][r.Item] = max(r.Epoch, w.held[o.By.Session][r.Item])
			}
		case "release", "give", "finish", "drop":
			name(r.Item)
			name(o.Item)
		}
	}

	// No accepted event is lost.
	now := w.clock.Now().Unix()
	for _, id := range w.order {
		g := w.events[id]
		if !g.accepted {
			continue
		}
		ev, ok := events[id]
		if !ok {
			if g.closed == 0 || g.closed > now {
				w.fail("event %s was accepted and is gone", id)
			}
			delete(w.events, id)
			continue
		}
		it := items[ev.ItemID]
		if g.closed = it.PurgeAfter; it.Status.Live() {
			g.closed = 0
		}
	}

	w.order = slices.DeleteFunc(w.order, func(id string) bool { return w.events[id] == nil })

	// Everything is where its arrival leads.
	leads := map[int]string{}
	for i, p := range w.places {
		leads[i] = must(w.e.Boundary(ctx, p))(t)
	}
	for id, ev := range events {
		g := w.events[id]
		if g != nil && ev.Boundary != leads[g.place] && (items[ev.ItemID].Status.Live() || unsettled == 0) {
			w.fail("event %s came from place %d, which leads to %s, and is under %s (item %s, %s)", id, g.place, leads[g.place], ev.Boundary, ev.ItemID, items[ev.ItemID].Status)
		}
	}
	for at, where := range words {
		b, p, _ := strings.Cut(at, " ")
		n, _ := strconv.Atoi(p)
		if b != leads[n] && unsettled == 0 {
			w.fail("%s holds words of place %d, which belongs to %s: %s", b, n, leads[n], where)
		}
	}

	// One piece of work is one live item.
	type at struct{ boundary, ref string }
	holders := map[at][]work.Item{}
	prs := map[string][]string{}
	for id, ev := range events {
		if g := w.events[id]; g != nil && items[ev.ItemID].Status.Live() {
			for _, ref := range []string{g.pr, g.thread} {
				k, it := at{ev.Boundary, ref}, items[ev.ItemID]
				if len(it.NotSame) > 0 && !slices.ContainsFunc(it.Refs, func(r work.Ref) bool { return r.Key == ref }) {
					continue // a person took it off the work the ref stands for
				}
				if ref != "" && !slices.ContainsFunc(holders[k], func(x work.Item) bool { return x.ID == ev.ItemID }) {
					holders[k] = append(holders[k], items[ev.ItemID])
				}
			}
			if g.pr != "" {
				prs[ev.ItemID] = append(prs[ev.ItemID], g.pr)
			}
		}
	}
	// after: new began when old had been closed for so long that its ref goes to
	// a new item, linked to it. Old may be live again, for another ref.
	after := func(old, new work.Item, ref string) bool {
		has := func(it work.Item) bool {
			return slices.ContainsFunc(it.Refs, func(r work.Ref) bool { return r.Key == ref })
		}
		return has(new) && !has(old) && slices.ContainsFunc(new.Related, func(r work.Related) bool {
			return r.Item == old.ID && work.How(events[r.Event].How) == work.Started
		})
	}
	for k, its := range holders {
		for i, a := range its {
			for _, b := range its[:i] {
				apart := slices.Contains(a.NotSame, b.ID) || slices.Contains(b.NotSame, a.ID) ||
					slices.ContainsFunc(a.NotSame, func(id string) bool { return slices.Contains(b.NotSame, id) }) // both split off the same one
				if after(a, b, k.ref) || after(b, a, k.ref) {
					continue
				}
				if !strings.Contains(k.ref, "#") && len(prs[a.ID])+len(prs[b.ID]) > 0 {
					continue // two PRs can come up in one thread
				}
				if !apart {
					x, _ := json.Marshal([]work.Item{a, b})
					w.fail("%s has two live items for %s: %s", k.boundary, k.ref, x)
				}
			}
		}
	}

	// Whoever thinks they own something does, under the epoch they were given,
	// or it is on record that they do not.
	for s, hs := range w.held {
		for id, epoch := range hs {
			it, ok := follow(id)
			mineNow := ok && it.Owner.Kind == w.kinds[s] && slices.Contains(it.Owner.Sessions, s)
			switch {
			case !ok || !it.Status.Live():
				delete(hs, id)
			case mineNow && it.Epoch == epoch:
			case mineNow && slices.ContainsFunc(it.OwnerMoves, func(m work.OwnerMove) bool { return m.Epoch == epoch && m.Now == it.Epoch }):
			case named[id] || named[it.ID] || anything:
				delete(hs, id)
			case !mineNow && slices.ContainsFunc(it.OwnerMoves, func(m work.OwnerMove) bool { return m.Lost() && slices.Contains(m.Owner.Sessions, s) }):
				delete(hs, id)
			default:
				b, _ := json.Marshal(it)
				w.fail("%s holds %s at epoch %d, and nothing says that it does not any more: %s", s, id, epoch, b)
			}
		}
	}
	w.last = items
	// Nothing without an owner goes unmentioned.
	for _, it := range items {
		if it.Status.Live() && it.Owner.Kind == "" && it.DeadOwners > 0 && !it.Told {
			var tell bool
			_ = w.st.WorkRead(func(tx *store.WorkTx) error { r, _, err := tx.Item(it.ID); tell = r.Tell; return err })
			if !tell {
				w.fail("%s lost its owner and no sweep would name it", it.ID)
			}
		}
	}
}
