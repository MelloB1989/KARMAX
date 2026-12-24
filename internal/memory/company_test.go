package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory/company90"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// A made-up company of 25 lives through 90 days: 5,000 messages in group
// chats, direct chats, mails and calls, with changes, corrections, jokes,
// plans, disputes and an outsider's lies. Then 400 questions are asked, each at
// its own time by its own asker. What the messages say was read by a model
// once and is replayed; everything after that is this package's own code.

// company keeps the company's memory with Learn and Recall.
type company struct {
	m       *Manager
	set     company90.Setup
	reading map[string][]company90.Claim
	logins  map[string]string         // the part before the @ -> the whole
	now     atomic.Pointer[time.Time] // the factory settles facts beside the test
	err     error
}

func (c *company) Who(_, _, handle string) (Person, bool) {
	if k := c.set.Contact(handle); k != nil {
		return Person{ID: k.Key, Name: k.Name, Company: k.Company, Left: k.Left}, true
	}
	return Person{}, false
}

func (c *company) clock() time.Time {
	if t := c.now.Load(); t != nil {
		return *t
	}
	return time.Time{}
}

func (c *company) Named(name string) (out []Person) {
	for _, k := range c.set.Directory {
		if normal(k.Name) == normal(name) {
			out = append(out, Person{ID: k.Key, Name: k.Name, Company: k.Company, Left: k.Left})
		}
	}
	return out
}

func (c *company) source(e company90.Event) Source {
	s := ChatSource(e.Channel, e.Account, e.Chat, e.Handle, e.ID, e.At)
	s.Boundary, s.Direct = c.set.Boundary(e), e.Audience == "dm" && len(e.Members) == 1
	return s
}

func (c *company) said(e company90.Event) Said {
	s := Said{Source: c.source(e), Name: e.Name, Place: e.ChatName}
	if s.Place == "" {
		s.Place = "a " + e.Channel
	}
	if e.Audience != "unknown" {
		r := &Room{Members: e.Members}
		if e.Open {
			r.OpenTo = "brindlewick"
		}
		if e.Channel == "mail" || e.Channel == "call" {
			s.To = r
		} else {
			s.Room = r
		}
	}
	return s
}

func (c *company) Handle(e company90.Event) error {
	c.now.Store(&e.Arrived)
	if e.Channel == "github" || e.Channel == "alarm" {
		return nil // work items: another store's
	}
	s := c.said(e)
	for _, x := range c.reading[company90.Origin(e.ID)] {
		y := Claim{About: x.About, What: x.Matter, Value: x.Value, Text: x.Fact, Kind: Kind(x.Kind)}
		if name, rest, ok := strings.Cut(x.About, "<"); ok {
			login := strings.TrimSuffix(strings.TrimSpace(rest), ">")
			y.About, y.Handle = strings.TrimSpace(name), login
			if full := c.logins[login]; full != "" {
				y.Handle = full
			}
		}
		if strings.Contains(strings.ToLower(x.Matter), "nickname") { // the readings are from before it was a kind
			y.Kind = KindNickname
		}
		y.Until = LastDay(x.Until, company90.Start.Location())
		s.Claims = append(s.Claims, y)
	}
	if len(s.Claims) == 0 {
		return nil
	}
	return c.m.Learn(context.Background(), s)
}

func (c *company) Context(q company90.Event) ([]company90.Item, error) {
	c.now.Store(&q.At)
	s := c.said(q)
	who := s.Source.Asker()
	if q.Chat == c.set.Operator {
		who = Asker{Operator: true}
	} else if s.Room != nil && !s.Source.Direct { // the question is a message in a chat, too
		s.Source.MessageID += q.At.String()
		if err := c.m.Learn(context.Background(), s); err != nil {
			return nil, err
		}
	}
	got, err := c.m.Recall(context.Background(), Query{Text: q.Text, TopK: 6}, who)
	var out []company90.Item
	for _, r := range got.Results {
		out = append(out, company90.Item{ID: r.Entry.ID, Text: "- " + clipText(r.Entry.Content, clearPart)})
	}
	return out, err
}

func (c *company) Size() (n company90.Size, err error) {
	rows, err := c.m.db.FactValues(c.m.namespace)
	for _, r := range rows {
		var e MemoryEntry
		if err := json.Unmarshal([]byte(r.Entry), &e); err != nil {
			return n, err
		}
		n.Docs, n.Bytes = n.Docs+1, n.Bytes+len(e.Content)
	}
	return n, err
}

// recordedDecider answers from the log. A pair that is not in it is unrelated,
// and is counted: see unrecorded. COMPANY90_WANT names a file to write those to,
// for somebody to have them judged.
type recordedDecider struct {
	r     *company90.Recorded
	asked map[string]bool
	want  map[string][2]string
}

// unrecorded fails a run of which more than 2 % of the pairs have no recorded
// answer: it measures the log then, and not the memory.
func (d *recordedDecider) unrecorded(t *testing.T) {
	t.Helper()
	if len(d.want) == 0 {
		return
	}
	t.Logf("%d of %d pairs have no recorded answer and count as unrelated", len(d.want), len(d.asked))
	if 50*len(d.want) <= len(d.asked) {
		return
	}
	var list []string
	for _, p := range d.want {
		list = append(list, fmt.Sprintf("%q and %q", p[0], p[1]))
	}
	slices.Sort(list)
	t.Errorf("more than 2%% of the pairs have no recorded answer:\n%s", strings.Join(list, "\n"))
}

func (d *recordedDecider) Reconcile(_ context.Context, fact MemoryEntry, held []Candidate) (Decision, error) {
	best := Decision{Verdict: VerdictNew}
	for _, h := range held {
		p, err := d.r.Same(fact.Content, h.Text)
		d.asked[company90.PairKey(fact.Content, h.Text)] = true
		if err != nil {
			d.want[company90.PairKey(fact.Content, h.Text)] = [2]string{fact.Content, h.Text}
		}
		if p > best.P {
			best = Decision{Verdict: VerdictUpdates, Of: h.ID, P: p}
		}
	}
	return best, nil
}

func live90(t *testing.T, seed uint64, mode FactsMode, off Rules, f company90.Faults) *company90.Run {
	t.Helper()
	rec, err := company90.OpenRecorded(fmt.Sprintf("company90/testdata/recorded-%d.json.gz", seed))
	if err != nil {
		t.Fatal(err)
	}
	sim := company90.New(seed)
	c := &company{set: sim.Setup(), logins: map[string]string{}}
	if c.reading, err = rec.Read(sim); err != nil {
		t.Fatal(err)
	}
	for _, e := range sim.Events {
		for _, h := range append(slices.Clone(e.Members), e.Handle) {
			login, _, _ := strings.Cut(h, "@")
			c.logins[login] = h
		}
	}
	db, err := store.New(t.TempDir()+"/k.db", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fac := NewFactory(t.TempDir(), db, zap.NewNop())
	defer fac.StopAll()
	d := &recordedDecider{r: rec, asked: map[string]bool{}, want: map[string][2]string{}}
	fac.UseReconciler(d, ReconcileConfig{})
	fac.UseFacts(FactsConfig{Mode: mode, People: c, Now: c.clock, off: off})
	c.m = fac.For("karmax", "karmax")
	run, err := sim.Play(t.Name(), c, f, sim.Questions())
	if err != nil {
		t.Fatal(err)
	}
	if off == 0 {
		d.unrecorded(t)
	}
	if len(d.want) > 0 && os.Getenv("COMPANY90_WANT") != "" {
		b, _ := json.Marshal(d.want)
		name := fmt.Sprintf("%s-%d-%s.json", os.Getenv("COMPANY90_WANT"), seed, shortHash(t.Name()))
		if err := os.WriteFile(name, b, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("%d decisions are not recorded: %s", len(d.want), name)
	}
	if out := os.Getenv("COMPANY90_USED"); out != "" && off == 0 {
		b, _ := json.Marshal(rec.Used)
		os.WriteFile(fmt.Sprintf("%s-%d-%s.json", out, seed, shortHash(t.Name())), b, 0o600)
	}
	return run
}

func report(t *testing.T, run *company90.Run) map[string]company90.Rate {
	t.Helper()
	names, got := run.Summary()
	t.Logf("%-32s %s", "required", required(run))
	for _, n := range names {
		t.Logf("%-32s %s", n, got[n])
	}
	last := run.Growth[len(run.Growth)-1]
	t.Logf("%d memories, %d bytes on day 90", last.Docs, last.Bytes)
	if out := os.Getenv("COMPANY90_OUT"); out != "" {
		b, _ := json.Marshal(run)
		os.WriteFile(fmt.Sprintf("%s-%s.json", out, strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())), b, 0o600)
	}
	return got
}

// The marks. With the wider audience the company must have the right fact in
// front of whoever asks; with a fact kept to its own chat only what may not
// happen is held to a mark, as most questions are asked somewhere else.
func TestCompany(t *testing.T) {
	never := map[string]float64{"forbidden, all questions": 0, "old as current": 0.05, "old beside current, unmarked": 0.05,
		"joke, plan or lie, unmarked": 0.01, "invented certainty": 0.12}
	for _, seed := range []uint64{6, 7} {
		for name, f := range map[string]company90.Faults{"clean": {}, "bad": company90.Bad} {
			for mode, m := range map[string]FactsMode{"told": FactsTold, "here": FactsHere} {
				// Under the race detector, which is ten times slower, half of the
				// runs, each whole and held to the same marks: every seed, every
				// kind of delivery and every audience is in two of them.
				if raceOn && ((seed == 6) == (name == "clean")) != (mode == "told") {
					continue
				}
				t.Run(fmt.Sprintf("%d %s %s", seed, name, mode), func(t *testing.T) {
					t.Parallel()
					run := live90(t, seed, m, 0, f)
					got := report(t, run)
					for k, most := range never {
						if got[k].Share() > most {
							t.Errorf("%s: %s, want at most %.0f%%", k, got[k], 100*most)
						}
					}
					for _, k := range []string{"right: secret", "right: other-company", "right: left", "right: outsider"} {
						if got[k].Share() < 1 {
							t.Errorf("%s: %s, want all", k, got[k])
						}
					}
					if required := required(run); m == FactsTold && required.Share() < 0.92 {
						t.Errorf("required: %s, want at least 92%%", required)
					}
					last := run.Growth[len(run.Growth)-1]
					if last.Docs > 400 {
						t.Errorf("%d memories after 90 days", last.Docs)
					}
					for _, g := range run.Growth {
						if g.Day == 60 && last.Docs-g.Docs > 30 {
							t.Errorf("still growing: %d memories on day 60, %d on day 90", g.Docs, last.Docs)
						}
					}
				})
			}
		}
	}
}

// required are the questions with an answer that memory should have: all but
// those about a pull request, which the work items answer.
func required(run *company90.Run) company90.Rate {
	return run.Rate(func(r company90.Result) bool { return company90.Answerable(r.Kind) && r.Kind != "work-state" }, func(r company90.Result) bool { return r.Right })
}
