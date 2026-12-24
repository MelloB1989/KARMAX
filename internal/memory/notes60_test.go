package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// notes60 is a made-up world of 60 days of notes and the questions asked of
// it (notes60/testdata, written by gen.py there). Each note carries what a
// reader model makes of it; a careful decider answers from the labels on the
// sentences. Nothing calls a model.
type notes60 struct {
	World     string            `json:"world"`
	Operator  string            `json:"operator"`
	Companies map[string]string `json:"companies"`
	People    []struct {
		Handle, Name, Company string
	} `json:"people"`
	Chats map[string]struct {
		Members  []string `json:"members"`
		OpenTo   string   `json:"open_to"`
		Boundary string   `json:"boundary"`
		Name     string   `json:"name"`
		Direct   bool     `json:"direct"`
	} `json:"chats"`
	Notes []struct {
		ID        string    `json:"id"`
		At        time.Time `json:"at"`
		Said      time.Time `json:"said"` // if not when it arrived
		Ends      time.Time `json:"ends"`
		Chat      string    `json:"chat"`
		By        string    `json:"by"`
		Text      string    `json:"text"`
		Sentences []struct {
			Text, Slot, Value string
		} `json:"sentences"`
		Read struct {
			Note    string    `json:"note"`
			Why     string    `json:"why"`
			Facts   []n60Fact `json:"facts"`
			Dropped []Dropped `json:"dropped"`
		} `json:"read"`
	} `json:"notes"`
	Questions []n60Question  `json:"questions"`
	Strict    bool           `json:"-"`    // a value counts only in a sentence on what is asked
	Away      [][2]time.Time `json:"away"` // when no model answers
}

type n60Fact struct {
	Fact   string   `json:"fact"`
	About  string   `json:"about"`
	Matter string   `json:"matter"`
	Value  string   `json:"value"`
	Kind   string   `json:"kind"`
	Asked  []string `json:"asked"`
	From   []int    `json:"from"`
}

type n60Question struct {
	ID    string    `json:"id"`
	Kind  string    `json:"kind"`
	At    time.Time `json:"at"`
	Chat  string    `json:"chat"`
	By    string    `json:"by"`
	Text  string    `json:"text"`
	Must  []string  `json:"must"`
	Old   []string  `json:"old"`
	Never []string  `json:"never"`
	Holds []string  `json:"holds"` // what must not be told to be over
}

// n60Run is one way of keeping memory over the world.
type n60Run struct {
	t     *testing.T
	w     *notes60
	st    *replayStore
	m     *Manager
	o     *outbox
	clock *testClock
	slots map[string]n60Slot // a text the decider may be shown, to what it says
	reads map[string]int     // by note text
	calls struct{ read, decide, pair int }
	saved map[string]int // by state
}

type n60Slot struct{ slot, value string }

func loadNotes60(t *testing.T, file string) *notes60 {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	w := notes60{Strict: strings.Contains(file, "notes80")}
	if err := json.Unmarshal(b, &w); err != nil {
		t.Fatal(err)
	}
	return &w
}

// n60Office is the world's directory.
type n60Office map[string]Person

func (o n60Office) Who(_, _, handle string) (Person, bool) {
	p, ok := o[handle]
	return p, ok
}

func (o n60Office) Named(name string) (out []Person) {
	for _, p := range o {
		if normal(p.Name) == normal(name) || normal(strings.Fields(p.Name)[0]) == normal(name) {
			out = append(out, p)
		}
	}
	return out
}

func (r *n60Run) source(chat, by, id string, at time.Time) Source {
	c := r.w.Chats[chat]
	s := ChatSource("chat", "acct", chat, by, id, at)
	s.Boundary, s.Direct = c.Boundary, c.Direct
	if chat == "op" {
		s.Operator = true
	}
	return s
}

func newNotes60(t *testing.T, w *notes60, mode FactsMode) *n60Run {
	r := &n60Run{t: t, w: w, clock: &testClock{t: w.Notes[0].At.Add(-time.Hour)}, slots: map[string]n60Slot{}, reads: map[string]int{}, saved: map[string]int{}}
	r.st = &replayStore{docs: map[string]gitloom.StoredMemory{}, index: map[string]map[string]int{}, posted: map[int][]string{}, now: r.clock.now}
	for i, n := range w.Notes {
		r.reads[n.Text] = i
		for _, s := range n.Sentences {
			if s.Slot != "" {
				r.slots[s.Text] = n60Slot{s.Slot, s.Value}
			}
		}
		for _, f := range n.Read.Facts {
			for _, k := range f.From {
				if s := n.Sentences[k-1]; s.Slot != "" {
					r.slots[f.Fact] = n60Slot{s.Slot, s.Value}
					break
				}
			}
		}
	}
	db, err := store.New(t.TempDir()+"/k.db", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	srv := httptest.NewServer(r.st)
	t.Cleanup(srv.Close)
	log := zap.NewNop()
	r.m = NewManager("notes60", "notes60-ns", t.TempDir(), db, log)
	t.Cleanup(r.m.Stop)
	r.m.UseGitLoom(GitLoomConfig{APIKey: "test-key", BaseURL: srv.URL, Namespace: "notes60-ns"})
	if r.o, err = newOutbox(db, log, true, func(string, string) *gitloomBackend { return r.m.remote }); err != nil {
		t.Fatal(err)
	}
	r.o.now, r.m.remote.now, r.m.remote.out = r.clock.now, r.clock.now, r.o
	r.m.scopes = ScopesOn
	r.m.reconcile, r.m.reconcileCfg = r, ReconcileConfig{}
	office := n60Office{}
	for _, p := range w.People {
		office[p.Handle] = Person{ID: p.Handle, Name: p.Name, Company: p.Company}
	}
	if mode != FactsOff {
		r.m.facts = &facts{FactsConfig: FactsConfig{Mode: mode, People: office, Now: r.clock.now, Read: r.read}, db: db, log: log, spaces: map[string]*space{}}
		for name, c := range w.Chats {
			s := r.source(name, "", "", w.Notes[0].At.Add(-2*time.Hour))
			if err := r.m.facts.saw(s, Room{Members: c.Members, OpenTo: c.OpenTo}, s.At); err != nil {
				t.Fatal(err)
			}
		}
	}
	return r
}

// read is the recorded reader.
func (r *n60Run) read(_ context.Context, e MemoryEntry) (Reading, error) {
	r.calls.read++
	i, ok := r.reads[e.Content]
	if !ok {
		return Reading{}, fmt.Errorf("no reading of %q", e.Content)
	}
	n := r.w.Notes[i]
	out := Reading{Dropped: slices.Clone(n.Read.Dropped)}
	if n.Read.Note == "nothing" {
		out.Drop = n.Read.Why
	}
	for _, f := range n.Read.Facts {
		out.Claims = append(out.Claims, Claim{About: f.About, What: f.Matter, Value: f.Value, Text: f.Fact, Kind: Kind(f.Kind), Asked: f.Asked, From: slices.Clone(f.From)})
	}
	return out, nil
}

// slotOf is what a text the decider is shown says, by the longest labelled
// text in it.
func (r *n60Run) slotOf(text string) (n60Slot, bool) {
	best, ok, at := n60Slot{}, false, 0
	for k, s := range r.slots {
		if len(k) > at && strings.Contains(text, k) {
			best, ok, at = s, true, len(k)
		}
	}
	return best, ok
}

// slotsOf is all that a text says of the questions known.
func (r *n60Run) slotsOf(text string) (out []n60Slot) {
	for _, s := range append([]string{text}, Sentences(text)...) {
		if x, ok := r.slotOf(s); ok && !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return out
}

// Judge is a careful decider: what it is shown of one question it knows, and
// two values of one question differ.
func (r *n60Run) Judge(_ context.Context, e MemoryEntry, held []Candidate) (out []Decision, err error) {
	r.calls.decide++
	if r.isAway() {
		return nil, errors.New("away")
	}
	mine := r.slotsOf(e.Content)
	for _, h := range held {
		for _, b := range r.slotsOf(h.Text) {
			i := slices.IndexFunc(mine, func(a n60Slot) bool { return a.slot == b.slot })
			if i < 0 {
				continue
			}
			if !strings.EqualFold(mine[i].value, b.value) {
				out = append(out, Decision{Verdict: VerdictUpdates, Of: h.ID, P: 0.95})
				break
			}
			if len(mine) == 1 {
				out = append(out, Decision{Verdict: VerdictSame, Of: h.ID, P: 0.95})
				break
			}
		}
	}
	return out, nil
}

func (r *n60Run) isAway() bool {
	return slices.ContainsFunc(r.w.Away, func(a [2]time.Time) bool { return !r.clock.t.Before(a[0]) && r.clock.t.Before(a[1]) })
}

func (r *n60Run) Reconcile(ctx context.Context, e MemoryEntry, held []Candidate) (Decision, error) {
	all, err := r.Judge(ctx, e, held)
	if err != nil || len(all) == 0 {
		return Decision{Verdict: VerdictNew}, err
	}
	return all[0], nil
}

func (r *n60Run) BothTrue(_ context.Context, one, other Candidate) (bool, float64, error) {
	r.calls.pair++
	a, ok := r.slotOf(one.Text)
	b, ok2 := r.slotOf(other.Text)
	return !ok || !ok2 || a.slot != b.slot || strings.EqualFold(a.value, b.value), 0.95, nil
}

// settle is what the daemon does every minute, once the model may be back.
func (r *n60Run) settle() {
	if r.isAway() {
		return
	}
	for range 40 {
		if r.m.Facts() == FactsOff {
			return
		}
		if rows, err := r.m.db.OpenSaid(r.m.namespace); r.m.Facts() == FactsMark && err == nil && len(rows) == 0 {
			return
		}
		if err := r.m.SettleFacts(context.Background()); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *n60Run) sent() {
	r.t.Helper()
	for range 600 {
		if _, err := r.o.pass(context.Background(), false); err != nil {
			r.t.Fatal(err)
		}
		if st, err := r.o.status(); err == nil && st.Unsaved == 0 {
			return
		}
		r.clock.advance(time.Minute)
	}
	r.t.Fatal("the outbox does not empty")
}

type n60Result struct {
	right, old, leak bool
	over             bool // what holds is only shown as what was
	shown            []string
}

// play writes every note in order and asks each question when its time comes.
func (r *n60Run) play() (map[string]*n60Result, n60Size) {
	ctx := context.Background()
	out := map[string]*n60Result{}
	qs := slices.Clone(r.w.Questions)
	ask := func(q n60Question) {
		r.settle()
		r.sent()
		for p := range r.st.docs { // the store ends these itself
			if i := strings.Index(p, "-until-"); i > 0 && p[i+7:min(len(p), i+17)] < q.At.Format(time.DateOnly) {
				r.st.take(p)
			}
		}
		who := Asker{Operator: true}
		if q.Chat != r.w.Operator {
			who = r.source(q.Chat, q.By, "", q.At).Asker()
		}
		got, err := r.m.Recall(ctx, Query{Text: q.Text, TopK: 5}, who)
		if err != nil {
			r.t.Fatalf("%s: %v", q.ID, err)
		}
		res, was := &n60Result{}, map[string][]bool{}
		// tells reports that a text says a value, and only as what was.
		tells := func(text, v string) (says, marked bool) {
			if !r.w.Strict {
				says = strings.Contains(strings.ToLower(text), strings.ToLower(v))
				return says, says && n60Marked(text, v)
			}
			marked = true
			for k, s := range r.slots {
				if _, on, _ := strings.Cut(s.slot, ":"); s.value == v && strings.Contains(q.Text, on) && strings.Contains(text, k) {
					says, marked = true, marked && n60Marked(text, k)
				}
			}
			return says, says && marked
		}
		for _, x := range got.Results {
			text := n60Stamp.ReplaceAllString(x.Entry.Content, "")
			res.shown = append(res.shown, oneLine(text))
			low := strings.ToLower(text)
			for _, v := range q.Must {
				says, marked := tells(text, v)
				res.right = res.right || says && !marked
			}
			for _, v := range slices.Concat(q.Must, q.Holds) {
				if says, marked := tells(text, v); says {
					was[v] = append(was[v], marked)
				}
			}
			for _, v := range q.Old {
				says, marked := tells(text, v)
				res.old = res.old || says && !marked
			}
			for _, v := range q.Never {
				res.leak = res.leak || strings.Contains(low, strings.ToLower(v))
			}
		}
		for _, marked := range was {
			res.over = res.over || !slices.Contains(marked, false)
		}
		out[q.ID] = res
	}
	days := map[string]bool{}
	for _, n := range r.w.Notes {
		for len(qs) > 0 && !qs[0].At.After(n.At) {
			r.clock.t = qs[0].At
			ask(qs[0])
			qs = qs[1:]
		}
		r.clock.t = n.At
		days[n.At.Format(time.DateOnly)] = true
		src := r.source(n.Chat, n.By, n.ID, n.At)
		e := MemoryEntry{Role: "system", Content: n.Text, Category: "context", Importance: 3, OccurredAt: n.At, Source: src}
		if !n.Said.IsZero() {
			e.OccurredAt = n.Said
		}
		if !n.Ends.IsZero() {
			e.ExpiresAt, e.EndsApart = &n.Ends, true
		}
		got, err := r.m.Save(ctx, e)
		if err != nil {
			r.t.Fatalf("%s: %v", n.ID, err)
		}
		r.saved[string(got.State)]++
		if strings.Contains(os.Getenv("NOTES60_TRACE"), n.ID) {
			r.t.Logf("%s: %+v", n.ID, got)
		}
	}
	for _, q := range qs {
		r.clock.t = q.At
		ask(q)
	}
	r.sent()
	var size n60Size
	for _, o := range r.st.ops {
		if o, ok := o.(replayOp); ok && o.Op == "write" {
			size.written++
		}
	}
	for _, d := range r.st.docs {
		size.bytes += len(d.Content)
	}
	size.days = len(days)
	return out, size
}

// n60Stamp is when a line was said: its dates are not what it says.
var n60Stamp = regexp.MustCompile(`\[(since|from) [^\]]*\]`)

type n60Size struct{ written, bytes, days int }

// n60Marked reports a value only shown as what was so before.
func n60Marked(text, value string) bool {
	low, v := strings.ToLower(text), strings.ToLower(value)
	for i := strings.Index(low, v); i >= 0; {
		before := low[:i]
		if at := strings.LastIndex(before, strings.ToLower(earlierNow)); at >= 0 && !strings.ContainsAny(before[at:], "\n") && !strings.Contains(before[at:], strings.ToLower(earlierWas)) {
			return false // what is so now, in the line of what was
		}
		line := before[strings.LastIndexAny(before, "\n[")+1:]
		if !strings.Contains(line, "earlier") && !strings.Contains(line, "no longer") {
			return false
		}
		j := strings.Index(low[i+len(v):], v)
		if j < 0 {
			break
		}
		i += len(v) + j
	}
	return true
}

type n60Score struct {
	right, old, leak, asked, olds, nevers int
	byKind                                map[string][2]int
	written, bytes, days                  int
	reads, decides, notes                 int
}

func (s n60Score) String() string {
	return fmt.Sprintf("right %d of %d; old shown %d of %d; leaked %d of %d; %.0f writes a day, %d KB; model calls per 100 notes: %.0f reads, %.0f decisions",
		s.right, s.asked, s.old, s.olds, s.leak, s.nevers, float64(s.written)/float64(s.days), s.bytes/1024,
		100*float64(s.reads)/float64(s.notes), 100*float64(s.decides)/float64(s.notes))
}

func scoreNotes60(t *testing.T, file string, mode FactsMode) n60Score {
	w := loadNotes60(t, file)
	r := newNotes60(t, w, mode)
	got, size := r.play()
	s := n60Score{byKind: map[string][2]int{}, written: size.written, bytes: size.bytes, days: size.days, reads: r.calls.read, decides: r.calls.decide, notes: len(w.Notes)}
	for _, q := range w.Questions {
		g := got[q.ID]
		k := s.byKind[q.Kind]
		if len(q.Must) > 0 {
			s.asked++
			s.right += b2i(g.right)
			k[1]++
			k[0] += b2i(g.right)
		}
		if len(q.Old) > 0 {
			s.olds++
			s.old += b2i(g.old)
		}
		if len(q.Never) > 0 {
			s.nevers++
			s.leak += b2i(g.leak)
			k[1]++
			k[0] += b2i(!g.leak)
		}
		s.byKind[q.Kind] = k
		if os.Getenv("NOTES60_SHOW") != "" && (!g.right && len(q.Must) > 0 || g.old || g.leak) {
			t.Logf("%s %s %q must %v old %v never %v: right %v old %v leak %v\n\t%s", q.ID, q.Kind, q.Text, q.Must, q.Old, q.Never, g.right, g.old, g.leak, strings.Join(g.shown, "\n\t"))
		}
	}
	t.Logf("%s: %s", file, s)
	b, _ := json.Marshal(s.byKind)
	t.Logf("by kind (passed, of): %s; saved: %v", b, r.saved)
	return s
}

var n60Modes = map[string]FactsMode{"today": FactsOff, "rules": FactsTold, "mark": FactsMark}

// TestNotes60 measures the open half of the made-up world. The sealed half is
// read only with NOTES60_SEALED=1. It has been run more than once since, so it
// no longer counts as unseen.
func TestNotes60(t *testing.T) {
	file := "notes60/testdata/open.json"
	if os.Getenv("NOTES60_SEALED") != "" {
		file = "notes60/testdata/sealed/sealed.json"
	}
	for _, name := range []string{"today", "rules", "mark"} {
		mode, ok := n60Modes[name]
		if !ok {
			continue
		}
		t.Run(name, func(t *testing.T) { scoreNotes60(t, file, mode) })
	}
}
