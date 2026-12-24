package chatmemory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/chatlog"
	"github.com/MelloB1989/karmax/internal/sessionconsult"

	"go.uber.org/zap"
)

// each finds one fact in every turn and counts how often it is shown one.
type each struct {
	heard map[string]int
	order []string
	calls int
	fails string // a text it fails on
	then  func() // after it was asked for facts
}

func (e *each) Propose(_ context.Context, s Stretch) ([]Proposal, error) {
	e.calls++
	var out []Proposal
	for _, t := range s.Turns {
		if e.fails != "" && strings.HasPrefix(t.Text, e.fails) {
			return nil, errors.New("no answer")
		}
		e.heard[t.Text]++
		e.order = append(e.order, t.Text)
		out = append(out, Proposal{Fact: "fact of " + t.Text, Basis: BasisSaid})
	}
	if e.then != nil {
		e.then()
	}
	return out, nil
}

func (e *each) Judge(_ context.Context, ps []Proposal) ([]Verdict, error) {
	e.calls++
	out := make([]Verdict, len(ps))
	for i := range ps {
		out[i] = Verdict{Outcome: Keep}
	}
	return out, nil
}

// logRig is capture over transcripts written line by line, started anew for
// each pass. Nothing bounds it but what a test sets.
type logRig struct {
	t      *testing.T
	dir    string
	now    time.Time
	kv     KV
	cur    capCursors
	mem    *onceMemory
	model  *each
	limit  DayLimit
	calls  int
	read   int
	alive  bool // the sessions in busy are at work
	alarms []CaptureDay
	log    *zap.Logger
}

var logStart = time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)

func newLogRig(t *testing.T) *logRig {
	return &logRig{t: t, dir: t.TempDir(), now: logStart.Add(time.Hour), kv: dayStore(t), cur: capCursors{}, mem: &onceMemory{},
		model: &each{heard: map[string]int{}}, limit: DayLimit{Facts: 1e6, Chars: 1e9, Read: 1e9, Calls: 1e6}, calls: 1e6}
}

func (r *logRig) capturer(mem CaptureMemory, kv KV, cur Cursors) *Capturer {
	now := func() time.Time { return r.now }
	return NewCapturer(CaptureConfig{State: kv, Limit: r.limit, Now: now, MaxFacts: 100, MaxRead: r.read, MaxCalls: r.calls, Boundary: boundaryOf,
		Alarm: func(d CaptureDay) error { r.alarms = append(r.alarms, d); return nil }},
		&SessionSource{Config: sessionconsult.Config{ClaudeDir: r.dir, Now: now, Alive: func(int) bool { return r.alive }}}, r.model, mem, cur, r.log)
}

// pass restarts KARMAX and runs one pass, 20 minutes after the last.
func (r *logRig) pass() error {
	_, err := r.capturer(r.mem, r.kv, r.cur).Run(context.Background())
	r.now = r.now.Add(20 * time.Minute)
	return err
}

func (r *logRig) path(id string) string {
	return filepath.Join(r.dir, "projects", chatlog.Slug(dirAcme), id+".jsonl")
}

func (r *logRig) line(session, id string, minute int, text string) string {
	b, _ := json.Marshal(userLine(session, id, dirAcme, logStart.Add(time.Duration(minute)*time.Minute), text))
	return string(b) + "\n"
}

func (r *logRig) put(id, text string) { r.putAt(id, text, r.now) }

func (r *logRig) putAt(id, text string, at time.Time) {
	r.t.Helper()
	p := r.path(id)
	if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, []byte(text), 0o644), os.Chtimes(p, at, at)); err != nil {
		r.t.Fatal(err)
	}
}

// opened makes a session one that is still open.
func (r *logRig) opened(id, status string, at time.Time) {
	r.t.Helper()
	dir := filepath.Join(r.dir, "sessions")
	b, _ := json.Marshal(map[string]any{"pid": 77, "sessionId": id, "cwd": dirAcme, "status": status, "updatedAt": at.UnixMilli()})
	if err := errors.Join(os.MkdirAll(dir, 0o755), os.WriteFile(filepath.Join(dir, "77.json"), b, 0o644)); err != nil {
		r.t.Fatal(err)
	}
	r.alive = true
}

// once wants each text to have been shown once, and a fact of each kept.
func (r *logRig) once(what string, texts ...string) {
	r.t.Helper()
	slices.Sort(texts)
	var want []string
	for _, x := range texts {
		want = append(want, "fact of "+x)
	}
	if got := slices.Sorted(maps.Keys(r.model.heard)); !slices.Equal(got, texts) || len(r.model.order) != len(texts) {
		r.t.Errorf("%s: the model was shown %v, want each of %q once", what, r.model.heard, texts)
	}
	if got := r.mem.all(); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
		r.t.Errorf("%s: kept %q", what, got)
	}
}

// A first start over many old sessions asks the model a few times a pass and
// a bounded number of times a day, the newest sessions first, and says once
// that the rest waits. What waited longer than capture looks back is not read.
func TestABacklogIsWorkedOffSlowly(t *testing.T) {
	r := newLogRig(t)
	r.limit, r.calls = DayLimit{Facts: 1e6, Chars: 1e9}, 0
	r.now = time.Date(2026, 12, 22, 0, 1, 0, 0, time.UTC)
	const sessions = 600
	for i := range sessions { // s000 is the newest, each 5 minutes older
		at := r.now.Add(-time.Duration(1+5*i) * time.Minute)
		b, _ := json.Marshal(userLine(fmt.Sprintf("s%03d", i), "u", dirAcme, at, fmt.Sprintf("t%03d", i)))
		r.putAt(fmt.Sprintf("s%03d", i), string(b)+"\n", at)
	}
	most := 0
	pass := func() {
		t.Helper()
		was := r.model.calls
		if err := r.pass(); err != nil {
			t.Fatal(err)
		}
		most = max(most, r.model.calls-was)
	}
	pass()
	if got := strings.Join(r.model.order, " "); got != "t000 t001" || r.model.calls != 4 {
		t.Fatalf("the first pass read %q with %d calls", got, r.model.calls)
	}
	if len(r.alarms) != 1 || !r.alarms[0].Behind || r.alarms[0].Waits != sessions-2 {
		t.Errorf("told %+v", r.alarms)
	}
	if err := NotePass(r.kv, r.now, nil); err != nil {
		t.Fatal(err)
	}
	if line := CaptureLine(r.kv, r.now); !strings.Contains(line, "598 sessions wait") || !strings.Contains(line, "4 of 200 times") {
		t.Errorf("status says %q", line)
	}
	// What is new is read before what is old.
	b, _ := json.Marshal(userLine("new", "u", dirAcme, r.now.Add(-time.Minute), "tnew"))
	r.putAt("new", string(b)+"\n", r.now.Add(-time.Minute))
	pass()
	if got := strings.Join(r.model.order[2:], " "); got != "tnew t002" {
		t.Errorf("the second pass read %q", got)
	}
	for dayOf(r.now) == "2026-12-22" {
		pass()
	}
	if most > 5 || r.model.calls > 200 || r.model.calls < 190 || len(r.alarms) != 1 {
		t.Errorf("a day: %d calls, %d at most in a pass, told %d times", r.model.calls, most, len(r.alarms))
	}
	for range 6 * 72 {
		pass()
	}
	if slices.ContainsFunc(slices.Collect(maps.Values(r.model.heard)), func(n int) bool { return n != 1 }) || !slices.IsSorted(r.model.order[3:]) {
		t.Errorf("not each once, the newest first: %v", r.model.order)
	}
	if n := len(r.model.heard); n < 200 || n > 400 {
		t.Errorf("%d of %d sessions were read", n, sessions+1)
	}
	if d, err := readDay(r.kv, dayOf(r.now)); err != nil || d.Waits != 0 || d.Calls != 0 || most > 5 {
		t.Errorf("in the end %+v, %v, %d calls in a pass", d, err, most)
	}
}

// The day bounds the calls of any number of passes.
func TestTheDaysCallsAreBounded(t *testing.T) {
	r := newLogRig(t)
	r.limit.Calls = 7
	for i := range 20 {
		r.put(fmt.Sprintf("s%02d", i), r.line(fmt.Sprintf("s%02d", i), "u", i, fmt.Sprintf("t%02d", i)))
	}
	for range 3 {
		if err := r.pass(); err != nil {
			t.Fatal(err)
		}
	}
	if r.model.calls != 6 || len(r.alarms) != 1 || !r.alarms[0].Full || r.alarms[0].Waits != 17 {
		t.Errorf("%d calls, told %+v", r.model.calls, r.alarms)
	}
}

// A session that takes more calls than a pass has is read a part a pass.
func TestASessionLongerThanAPass(t *testing.T) {
	r := newLogRig(t)
	r.calls = 4
	var text string
	var all []string
	for i := range 10 { // each in another boundary than the one before
		dir := []string{dirAcme, dirPersonal}[i%2]
		b, _ := json.Marshal(userLine("s1", fmt.Sprintf("u%d", i), dir, logStart.Add(time.Duration(i)*time.Minute), fmt.Sprintf("t%d", i)))
		text += string(b) + "\n"
		all = append(all, fmt.Sprintf("t%d", i))
	}
	r.put("s1", text)
	for i := range 5 {
		was := r.model.calls
		if err := r.pass(); err != nil {
			t.Fatal(err)
		}
		if n := r.model.calls - was; n > 4 || i < 4 && n == 0 {
			t.Errorf("pass %d: %d calls", i, n)
		}
	}
	r.once("in parts", all...)
}

// Sessions the model always fails on do not use up every pass.
func TestSessionsThatFailComeLast(t *testing.T) {
	r := newLogRig(t)
	r.calls, r.model.fails = 4, "bad"
	for i := range 5 {
		r.put(fmt.Sprintf("b%d", i), r.line(fmt.Sprintf("b%d", i), "u", 50+i, fmt.Sprintf("bad%d", i)))
	}
	r.putAt("good", r.line("good", "u", 1, "good"), logStart.Add(time.Minute))
	c := r.capturer(r.mem, r.kv, r.cur)
	for range 3 {
		if _, err := c.Run(context.Background()); err == nil {
			t.Error("no failure")
		}
	}
	if r.model.heard["good"] != 1 {
		t.Error("the one that can be read was not reached")
	}
}

// A turn dated in the future counts as now: it holds up nothing that comes
// after it and is read once.
func TestATurnFromTheFuture(t *testing.T) {
	for _, forgets := range []bool{false, true} {
		t.Run(fmt.Sprintf("read from the start again %v", forgets), func(t *testing.T) {
			r := newLogRig(t)
			text := r.line("s1", "u1", 0, "one") + r.line("s1", "u2", 60*24*30, "ahead")
			for i, want := range [][]string{{"one", "ahead"}, {"one", "ahead", "later"}, {"one", "ahead", "later", "last"}} {
				switch i {
				case 1:
					text += r.line("s1", "u3", 70, "later")
				case 2:
					text += r.line("s1", "u4", 90, "last")
				}
				r.put("s1", text)
				for range 2 {
					if forgets {
						rows, _ := r.kv.KVList(placeGroup)
						for _, p := range rows {
							_ = r.kv.KVDelete(placeGroup, p.Key)
						}
					}
					if err := r.pass(); err != nil {
						t.Fatal(err)
					}
					if got := r.cur["s1"].At; got.After(r.now) {
						t.Fatalf("the cursor is at %v", got)
					}
				}
				r.once(fmt.Sprint("step ", i), want...)
			}
			for _, e := range r.mem.saved {
				if e.OccurredAt.After(r.now) {
					t.Errorf("%q is dated %v", e.Content, e.OccurredAt)
				}
			}
		})
	}
	// A cursor that is ahead already.
	r := newLogRig(t)
	r.cur["s1"] = Cursor{At: r.now.AddDate(0, 1, 0), ID: "u0"}
	r.put("s1", r.line("s1", "u1", 58, "one"))
	_ = r.pass()
	r.put("s1", r.line("s1", "u1", 58, "one")+r.line("s1", "u2", 70, "two"))
	_ = r.pass()
	r.once("a cursor ahead", "one", "two")
	// Nor does a cursor go ahead for a turn that is so by less than counts.
	r = newLogRig(t)
	r.cur["s2"] = Cursor{At: r.now.AddDate(0, 1, 0), ID: "u0"}
	r.put("s1", r.line("s1", "u1", 62, "soon"))
	c := r.capturer(r.mem, r.kv, r.cur)
	if _, err := c.Run(context.Background()); err != nil || r.cur["s1"].At.After(r.now) || len(r.model.order) != 1 {
		t.Errorf("read %q, the cursor is at %v, %v", r.model.order, r.cur["s1"].At, err)
	}
	if got, err := c.after("s2"); err != nil || got.At.After(r.now) {
		t.Errorf("a cursor ahead is taken as it is: %v, %v", got.At, err)
	}
	// An open session whose last turn is one.
	r = newLogRig(t)
	r.put("s1", r.line("s1", "u1", 0, "one")+r.line("s1", "u2", 60*24*30, "ahead"))
	r.opened("s1", "idle", logStart)
	_ = r.pass()
	r.once("still open", "one", "ahead")
}

// A clock that was set back loses nothing.
func TestATurnFromBeforeTheCursor(t *testing.T) {
	r := newLogRig(t)
	text := r.line("s1", "u1", 30, "one")
	r.put("s1", text)
	_ = r.pass()
	r.put("s1", text+r.line("s1", "u2", 20, "back"))
	_, _ = r.pass(), r.pass()
	r.once("set back", "one", "back")
	if got := r.cur["s1"].ID; got != "u1" {
		t.Errorf("the cursor went back to %s", got)
	}
}

// A session gone on with in two transcripts is read for all that either has,
// and for what both have once, whichever is read first and whatever ids the
// copy gave.
func TestAForkedSession(t *testing.T) {
	for name, same := range map[string][2]string{ // session and turn of the copy
		"the same ids": {"s1", "u1"}, "new turn ids": {"s1", "x1"}, "new ids": {"s2", "x1"},
	} {
		for _, first := range []string{"parent", "child", "both"} {
			t.Run(name+", first "+first, func(t *testing.T) {
				r := newLogRig(t)
				parent := func() { r.put("s1", r.line("s1", "u1", 0, "one")+r.line("s1", "u3", 50, "parent")) }
				child := func() {
					r.put("s2", r.line(same[0], same[1], 0, "one")+r.line("s2", "c2", 10, "child"))
				}
				parent()
				child()
				switch first {
				case "parent":
					r.opened("s2", "busy", r.now)
				case "child":
					r.opened("s1", "busy", r.now)
				}
				_ = r.pass()
				if n := len(r.model.heard); first != "both" && n != 2 {
					t.Fatalf("one is at work, and %d turns were read", n)
				}
				r.alive = false
				_, _ = r.pass(), r.pass()
				r.once(name, "one", "parent", "child")
				r.put("s1", r.line("s1", "u1", 0, "one")+r.line("s1", "u3", 50, "parent")+r.line("s1", "u4", 100, "more"))
				r.put("s2", r.line(same[0], same[1], 0, "one")+r.line("s2", "c2", 10, "child")+r.line("s2", "c3", 90, "else"))
				_, _ = r.pass(), r.pass()
				r.once(name+", gone on with", "one", "parent", "child", "more", "else")
			})
		}
	}
}

// What waits to be written was read: a copy does not have it read again.
func TestACopyOfWhatIsStillToBeWritten(t *testing.T) {
	r := newLogRig(t)
	r.put("s1", r.line("s1", "u1", 0, "one"))
	r.mem.fail = errors.New("memory is down")
	if err := r.pass(); err == nil {
		t.Fatal("no failure")
	}
	r.put("s2", r.line("s2", "x1", 0, "one")+r.line("s2", "x2", 65, "two"))
	_ = r.pass()
	r.mem.fail = nil
	_, _ = r.pass(), r.pass()
	r.once("after the outage", "one", "two")
}

// A crash at any step, with two transcripts that grow and a few turns read at
// once: each turn's fact is kept once.
func TestACrashWhileTranscriptsGrow(t *testing.T) {
	for _, after := range []bool{false, true} {
		for n := 1; ; n++ {
			r := newLogRig(t)
			r.kv, r.read = &memKV{}, 12
			var a, b string
			for i := range 4 {
				a += r.line("s1", fmt.Sprintf("a%d", i), i, fmt.Sprintf("alpha%d", i))
				b += r.line("s1", fmt.Sprintf("b%d", i), i, fmt.Sprintf("alpha%d", i)) // a copy
			}
			r.put("s1", a)
			r.put("s2", b+r.line("s2", "b9", 2, "beta"))
			f := &fuse{left: n, after: after}
			c := r.capturer(fusedMemory{r.mem, f}, fusedKV{r.kv, f}, fusedCursors{r.cur, f})
			for range 3 {
				_, _ = c.Run(context.Background())
			}
			r.put("s1", a+r.line("s1", "a9", 30, "alpha9"))
			for range 8 {
				_ = r.pass()
			}
			got := r.mem.all()
			slices.Sort(got)
			if len(got) != 6 || len(slices.Compact(got)) != 6 {
				t.Errorf("after=%v step %d: %q", after, n, got)
			}
			if !f.blown {
				break
			}
		}
	}
}

// A fact that is over when it is read is not kept, but memory hears of it: it
// may end something held.
func TestAFactThatIsOverIsToldToMemory(t *testing.T) {
	r := newCapRig(t, []session{{id: "p1", cwd: dirAcme, ended: capT0, lines: []rec{userLine("p1", "u1", dirAcme, capT0, "the freeze ended")}}})
	m := &Recorded{Proposals: map[string][]Proposal{"p1/u1": {
		{Fact: "The freeze lasted until the day before.", Basis: BasisSaid, Ends: capNow.AddDate(0, 0, -2).Format(time.DateOnly)},
		{Fact: "The demo was the day before.", Basis: BasisSaid, Ends: capNow.AddDate(0, 0, -2).Format(time.DateOnly)}}},
		Verdicts: map[string]Verdict{"The freeze lasted until the day before.": {Outcome: Until}, "The demo was the day before.": {Outcome: Keep}}}
	res, err := r.capturer(m).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(r.mem.saved)+len(r.mem.notes) != 0 || len(r.mem.over) != 2 || !r.mem.over[0].EndsApart {
		t.Errorf("saved %q, notes %q, told %q", contents(r.mem.saved), contents(r.mem.notes), contents(r.mem.over))
	}
	if res.Counts != (CaptureCounts{Drop: 2}) || res.Facts[0].Reason != "already over" {
		t.Errorf("%+v", res)
	}
}
