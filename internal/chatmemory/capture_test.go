package chatmemory

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/sessionconsult"
	wk "github.com/MelloB1989/karmax/internal/work"
)

// capMemory records what capture writes. Facts in held are already in
// memory (or its outbox), so saving one again is SaveSame.
type capMemory struct {
	mu    sync.Mutex
	held  map[string]bool
	saved []memory.MemoryEntry
	notes []memory.MemoryEntry
	over  []memory.MemoryEntry
	fail  error
}

func (f *capMemory) Save(_ context.Context, e memory.MemoryEntry) (memory.Saved, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return memory.Saved{}, f.fail
	}
	if e.ExpiresAt != nil && !e.ExpiresAt.After(capNow) {
		f.over = append(f.over, e)
		return memory.Saved{State: memory.SaveOver}, nil
	}
	if f.held[e.Content] {
		return memory.Saved{State: memory.SaveSame, Was: e.Content}, nil
	}
	if f.held == nil {
		f.held = map[string]bool{}
	}
	f.held[e.Content] = true
	f.saved = append(f.saved, e)
	return memory.Saved{State: memory.SaveStored, ID: "m" + e.Content[:3]}, nil
}

func (f *capMemory) AddNote(_ context.Context, e memory.MemoryEntry) (wk.Note, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return wk.Note{}, f.fail
	}
	f.notes = append(f.notes, e)
	return wk.Note{ID: "n" + e.Content[:3], Text: e.Content, ExpiresAt: e.ExpiresAt.Unix()}, nil
}

type capCursors map[string]Cursor

func (m capCursors) Get(k string) (Cursor, bool, error) { c, ok := m[k]; return c, ok, nil }
func (m capCursors) Set(k string, c Cursor) error       { m[k] = c; return nil }

var capNow = capT0.Add(30 * time.Hour)

func boundaryOf(_ context.Context, dir string) (string, error) {
	switch {
	case strings.HasPrefix(dir, dirAcme):
		return "acme", nil
	case strings.HasPrefix(dir, dirPersonal):
		return "private", nil
	}
	return "", nil
}

// recording is the decisions a model made over the fixtures, written down.
func recording() *Recorded {
	keep := func(why string) Verdict { return Verdict{Outcome: Keep, Reason: why} }
	until := Verdict{Outcome: Until, Reason: "true until a date"}
	drop := Verdict{Outcome: Drop, Reason: "progress"}
	r := &Recorded{
		Proposals: map[string][]Proposal{
			"s01-long/l00u": {
				{Fact: "The acme-shop checkout stays on Postgres; moving it to Mongo was rejected.", Subject: "acme-shop"},
				{Fact: "Steps 0 to 29 of the refactor are done and tests pass.", Subject: "acme-shop"},
				{Fact: "The operator prefers small commits.", Subject: "operator"},
				{Fact: "Step 12 is done.", Subject: "acme-shop"},
				{Fact: "Step 13 is done.", Subject: "acme-shop"},
				{Fact: "Step 14 is done.", Subject: "acme-shop"},
			},
			"s03-first/r1u": {
				{Fact: "Asha Rao is acme-shop's release manager from 2027-01.", Subject: "Asha Rao"},
				{Fact: "The acme-shop staging database lives on host pc2.", Subject: "acme-shop"},
			},
			"s03-first/r2u": {
				{Fact: "The acme-shop staging database lives on host pc2.", Subject: "acme-shop"},
			},
			"s05-compacted/c1u": {
				{Fact: "Every acme-shop release needs a changelog entry.", Subject: "acme-shop"},
				// The prompt itself, word for word: never kept.
				{Fact: "From now on every release needs a changelog entry.", Subject: "acme-shop"},
			},
			"s06-cut/k1u": {{Fact: "The payments team owns the acme-shop invoice service.", Subject: "invoice service"}},
			"s07-two/t1u": {
				{Fact: "The acme-shop API is frozen until 2027-01-15 for an audit.", Subject: "acme-shop", Ends: "2027-01-15"},
				{Fact: "The audit firm may also review other projects.", Subject: "audit", Unclear: true},
			},
			"s07-two/t2u": {{Fact: "The operator prefers tomatoes planted in March.", Subject: "garden"}},
			"s08-key/y1a": {
				{Fact: "The acme-shop deploy pipeline runs from the ops repository.", Subject: "acme-shop", Basis: BasisChecked},
				// A model that copies the key: never kept.
				{Fact: "The deploy key is " + fakeKey, Subject: "acme-shop"},
			},
			"s13-idle/i1u": {
				{Fact: "3 of 7 acme-shop migrations are done.", Subject: "acme-shop"},
				{Fact: "The vendor demo for acme-shop is on 2027-01-08.", Subject: "acme-shop", Ends: "2027-01-08"},
			},
			"s15-dup/d1u": {{Fact: "acme-shop deploys only on weekdays.", Subject: "acme-shop"}},
			// Sessions that must never be read, in case they are.
			"s10-sdk/p1u":    {{Fact: "SDK FACT", Subject: "x"}},
			"s11-karmax/o1u": {{Fact: "KARMAX FACT", Subject: "x"}},
			"s12-fresh/f1u":  {{Fact: "FRESH FACT", Subject: "x"}},
			"s14-busy/b1u":   {{Fact: "BUSY FACT", Subject: "x"}},
		},
		Verdicts: map[string]Verdict{
			"The acme-shop checkout stays on Postgres; moving it to Mongo was rejected.": keep("a decision"),
			"Steps 0 to 29 of the refactor are done and tests pass.":                     drop,
			"The operator prefers small commits.":                                        keep("a preference"),
			"Step 12 is done.":                                                           drop,
			"Step 13 is done.":                                                           drop,
			"Step 14 is done.":                                                           drop,
			"Asha Rao is acme-shop's release manager from 2027-01.":                      keep("a fact about a person"),
			"The acme-shop staging database lives on host pc2.":                          keep("a fact about a system"),
			"Every acme-shop release needs a changelog entry.":                           keep("a rule"),
			"From now on every release needs a changelog entry.":                         keep("a rule"),
			"The payments team owns the acme-shop invoice service.":                      keep("a fact about a system"),
			"The acme-shop API is frozen until 2027-01-15 for an audit.":                 until,
			"The audit firm may also review other projects.":                             keep("a fact"),
			"The operator prefers tomatoes planted in March.":                            keep("a preference"),
			"The acme-shop deploy pipeline runs from the ops repository.":                keep("a fact about a system"),
			"The deploy key is " + fakeKey:                                               keep("a fact"),
			"3 of 7 acme-shop migrations are done.":                                      drop,
			"The vendor demo for acme-shop is on 2027-01-08.":                            until,
			"acme-shop deploys only on weekdays.":                                        keep("a rule"),
		},
	}
	said(r)
	return r
}

// said marks every proposal that names no basis as the person's own word.
func said(r *Recorded) {
	for _, ps := range r.Proposals {
		for i := range ps {
			if ps[i].Basis == "" {
				ps[i].Basis = BasisSaid
			}
		}
	}
}

type capRig struct {
	dir   string
	src   *SessionSource
	mem   *capMemory
	cur   capCursors
	kv    memKV
	model *Recorded
}

func newCapRig(t *testing.T, ss []session) *capRig {
	t.Helper()
	dir := t.TempDir()
	alive := writeFixtures(t, dir, ss)
	return &capRig{
		dir: dir,
		src: &SessionSource{Config: sessionconsult.Config{ClaudeDir: dir, Exclude: []string{dirKarmax},
			Now: func() time.Time { return capNow }, Alive: func(pid int) bool { return alive[pid] }}},
		mem:   &capMemory{held: map[string]bool{"acme-shop deploys only on weekdays.": true}},
		cur:   capCursors{},
		model: recording(),
	}
}

func (r *capRig) capturer(m CaptureModel) *Capturer {
	return NewCapturer(CaptureConfig{Boundary: boundaryOf, MaxCalls: 1000, State: &r.kv, Now: func() time.Time { return capNow }}, r.src, m, r.mem, r.cur, nil)
}

func contents(es []memory.MemoryEntry) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Content)
	}
	return out
}

func TestCaptureFixtures(t *testing.T) {
	r := newCapRig(t, fixtures(capNow))
	res, err := r.capturer(r.model).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantSaved := []string{
		"The acme-shop checkout stays on Postgres; moving it to Mongo was rejected.",
		"The operator prefers small commits.",
		"Asha Rao is acme-shop's release manager from 2027-01.",
		"The acme-shop staging database lives on host pc2.",
		"Every acme-shop release needs a changelog entry.",
		"The payments team owns the acme-shop invoice service.",
		"The audit firm may also review other projects.",
		"The operator prefers tomatoes planted in March.",
		"The acme-shop deploy pipeline runs from the ops repository.",
	}
	got := map[string]memory.MemoryEntry{}
	for _, e := range r.mem.saved {
		got[e.Content] = e
	}
	for _, w := range wantSaved {
		if _, ok := got[w]; !ok {
			t.Errorf("not saved: %q", w)
		}
	}
	if len(r.mem.saved) != len(wantSaved) {
		t.Errorf("saved %d, want %d: %q", len(r.mem.saved), len(wantSaved), contents(r.mem.saved))
	}
	wantNotes := map[string]string{
		"The acme-shop API is frozen until 2027-01-15 for an audit.": "2027-01-15",
		"The vendor demo for acme-shop is on 2027-01-08.":            "2027-01-08",
	}
	if len(r.mem.notes) != len(wantNotes) {
		t.Errorf("notes %q, want %d", contents(r.mem.notes), len(wantNotes))
	}
	for _, n := range r.mem.notes {
		day, ok := wantNotes[n.Content]
		if !ok || n.ExpiresAt == nil || n.ExpiresAt.UTC().Format("2006-01-02") != day {
			t.Errorf("note %q ends %v, want %s", n.Content, n.ExpiresAt, day)
		}
	}

	// Where each fact came from: its session, its stretch's boundary, or
	// unknown when unclear.
	if b := got["The operator prefers tomatoes planted in March."].Source.Boundary; b != "private" {
		t.Errorf("second stretch boundary = %q, want private", b)
	}
	if b := got["The audit firm may also review other projects."].Source.Boundary; b != "" {
		t.Errorf("unclear fact boundary = %q, want unknown", b)
	}
	if s := got["The operator prefers small commits."].Source; s.Boundary != "acme" || s.Chat != "s01-long" || s.Channel != CaptureChannel || !s.Known() {
		t.Errorf("source = %+v", s)
	}
	for _, e := range append(append([]memory.MemoryEntry{}, r.mem.saved...), r.mem.notes...) {
		if safety.Mask(e.Content) != e.Content || strings.Contains(e.Content, fakeKey) {
			t.Errorf("a secret reached memory: %q", e.Content)
		}
	}

	want := CaptureCounts{Keep: 10, Until: 2, Drop: 5, Same: 1, Refused: 2}
	if res.Counts != want {
		t.Errorf("counts = %+v, want %+v", res.Counts, want)
	}
	// The fixture sessions that must not be read at all.
	for _, k := range []string{"s10-sdk", "s11-karmax", "s12-fresh", "s14-busy", "s02-empty", "s09-commands"} {
		for _, f := range res.Facts {
			if f.Session == k {
				t.Errorf("read %s: %+v", k, f)
			}
		}
	}

	// A second run, and a restart with the same cursors, write nothing and ask nothing.
	asked, judged := r.model.Asked, r.model.Judged
	for range 2 {
		res, err = r.capturer(r.model).Run(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Facts) != 0 || r.model.Asked != asked || r.model.Judged != judged {
			t.Fatalf("second run: %+v, asked %d→%d", res.Facts, asked, r.model.Asked)
		}
	}
	if len(r.mem.saved) != len(wantSaved) || len(r.mem.notes) != len(wantNotes) {
		t.Errorf("second run wrote: %d saved, %d notes", len(r.mem.saved), len(r.mem.notes))
	}
}

// What the model is shown never holds a line a secret filter would touch,
// nor tool output.
func TestCaptureShowsNoSecretOrToolOutput(t *testing.T) {
	r := newCapRig(t, fixtures(capNow))
	spy := &spyModel{inner: r.model}
	if _, err := r.capturer(spy).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, s := range spy.shown {
		for _, tn := range s.Turns {
			if safety.Mask(tn.Text) != tn.Text || strings.Contains(tn.Text, "secret.txt") || strings.Contains(tn.Text, "launch is Friday") {
				t.Errorf("shown to the model: %q", tn.Text)
			}
		}
	}
}

type spyModel struct {
	inner CaptureModel
	shown []Stretch
}

func (s *spyModel) Propose(ctx context.Context, st Stretch) ([]Proposal, error) {
	s.shown = append(s.shown, st)
	return s.inner.Propose(ctx, st)
}
func (s *spyModel) Judge(ctx context.Context, ps []Proposal) ([]Verdict, error) {
	return s.inner.Judge(ctx, ps)
}

func TestCaptureWithoutModelMovesNothing(t *testing.T) {
	r := newCapRig(t, fixtures(capNow))
	if _, err := r.capturer(nil).Run(context.Background()); !errors.Is(err, ErrNoModel) {
		t.Fatalf("err = %v, want ErrNoModel", err)
	}
	if len(r.cur) != 0 || len(r.mem.saved)+len(r.mem.notes) != 0 {
		t.Fatalf("without a model: cursors %v, saved %d", r.cur, len(r.mem.saved))
	}
}

func TestCaptureFailedJudgementMovesNothing(t *testing.T) {
	ss := fixtures(capNow)
	r := newCapRig(t, ss)
	delete(r.model.Verdicts, "The operator prefers small commits.")
	if _, err := r.capturer(r.model).Run(context.Background()); err == nil {
		t.Fatal("want the failed session reported")
	}
	if _, ok := r.cur["s01-long"]; ok {
		t.Error("the cursor moved past a session whose facts were not judged")
	}
	if _, ok := r.cur["s06-cut"]; !ok {
		t.Error("one session's failure stopped the others")
	}
	for _, e := range r.mem.saved {
		if strings.Contains(e.Content, "Postgres") {
			t.Error("wrote part of a pause whose judgement failed")
		}
	}
}

func TestCaptureFailedWriteMovesNothing(t *testing.T) {
	r := newCapRig(t, fixtures(capNow))
	r.mem.fail = errors.New("disk full")
	r.capturer(r.model).Run(context.Background())
	if len(r.cur) != 0 {
		t.Errorf("cursors moved past facts never written: %v", r.cur)
	}
}

// A resumed session continues where the first one stopped; the cut line is
// read once it is whole.
func TestCaptureResumedAndCut(t *testing.T) {
	ss := fixtures(capNow)
	var first, resumed, cut session
	for _, s := range ss {
		switch s.id {
		case "s03-first":
			first = s
		case "s04-resumed":
			resumed = s
		case "s06-cut":
			cut = s
		}
	}
	r := newCapRig(t, []session{first, cut})
	if _, err := r.capturer(r.model).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(r.mem.saved); n != 3 {
		t.Fatalf("first run saved %q", contents(r.mem.saved))
	}
	// The session is resumed, and the cut line is finished.
	cut.raw = ""
	cut.lines = append(cut.lines, userLine("s06-cut", "k2u", dirAcme, capT0.Add(410*time.Minute), "half a thought, now whole: nothing lasting"))
	alive := writeFixtures(t, r.dir, []session{resumed, cut})
	_ = alive
	r.model.Proposals["s06-cut/k2u"] = nil
	res, err := r.capturer(r.model).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var stretches []string
	for _, f := range res.Facts {
		stretches = append(stretches, f.Stretch)
	}
	if len(res.Facts) != 1 || res.Facts[0].Stretch != "s03-first/r2u" || res.Facts[0].State != string(memory.SaveSame) {
		t.Errorf("resumed: %+v", res.Facts)
	}
	if c := r.cur["s06-cut"]; c.ID != "k2u" {
		t.Errorf("cut cursor = %+v, want k2u", c)
	}
}
