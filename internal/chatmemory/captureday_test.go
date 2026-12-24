package chatmemory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/chatlog"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessionconsult"
	"github.com/MelloB1989/karmax/internal/store"
	wk "github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// eager is a model that finds something lasting in everything: n facts of
// size characters for each stretch, the last of them true until a date.
type eager struct {
	n, size       int
	asked, judged int
	of            map[string]int // times asked, by stretch
}

func (e *eager) Propose(_ context.Context, s Stretch) ([]Proposal, error) {
	e.asked++
	if e.of == nil {
		e.of = map[string]int{}
	}
	e.of[s.Key()]++
	var out []Proposal
	for i := range e.n {
		p := Proposal{Fact: fmt.Sprintf("%s says thing %d", s.Key(), i), Basis: BasisSaid}
		p.Fact += strings.Repeat(" x", max(0, e.size-len(p.Fact))/2)
		if i == e.n-1 && i > 0 {
			p.Ends = "2027-06-01"
		}
		out = append(out, p)
	}
	return out, nil
}

func (e *eager) Judge(_ context.Context, ps []Proposal) ([]Verdict, error) {
	e.judged++
	out := make([]Verdict, len(ps))
	for i, p := range ps {
		out[i] = Verdict{Outcome: Keep}
		if p.Ends != "" {
			out[i].Outcome = Until
		}
	}
	return out, nil
}

// onceMemory keeps the same words once, as memory and the record of work do.
type onceMemory struct{ capMemory }

func (o *onceMemory) AddNote(ctx context.Context, e memory.MemoryEntry) (wk.Note, error) {
	for _, n := range o.notes {
		if n.Content == e.Content {
			return wk.Note{Text: n.Content}, nil
		}
	}
	return o.capMemory.AddNote(ctx, e)
}

func (o *onceMemory) all() []string { return append(contents(o.saved), contents(o.notes)...) }

func dayStore(t *testing.T) *store.Store {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// dayRig is capture over a directory of sessions, with a clock.
type dayRig struct {
	t      *testing.T
	dir    string
	now    time.Time
	kv     KV
	cur    Cursors
	mem    *onceMemory
	model  *eager
	limit  DayLimit
	alarms []CaptureDay
	wrote  int
}

func newDayRig(t *testing.T) *dayRig {
	return &dayRig{t: t, dir: t.TempDir(), now: time.Date(2026, 12, 21, 0, 5, 0, 0, time.UTC), kv: &memKV{},
		cur: capCursors{}, mem: &onceMemory{}, model: &eager{n: 3}}
}

// session writes one that ended a minute ago.
func (r *dayRig) session(id string) {
	r.t.Helper()
	r.wrote++ // no two at one moment, or the same words would be a copy
	at := r.now.Add(-time.Minute - time.Duration(r.wrote)*time.Millisecond)
	writeFixtures(r.t, r.dir, []session{{id: id, cwd: dirAcme, ended: at, lines: []rec{userLine(id, id+"-u", dirAcme, at, "something lasting")}}})
}

func (r *dayRig) capturer(mem CaptureMemory) *Capturer {
	now := func() time.Time { return r.now }
	return NewCapturer(CaptureConfig{Boundary: boundaryOf, State: r.kv, Limit: r.limit, MaxCalls: 1e6, Now: now,
		Alarm: func(d CaptureDay) error { r.alarms = append(r.alarms, d); return nil }},
		&SessionSource{Config: sessionconsult.Config{ClaudeDir: r.dir, Now: now, Alive: func(int) bool { return false }}},
		r.model, mem, r.cur, nil)
}

// A day of a pass every 20 minutes, over sessions that never stop giving
// facts, ends at its limit, whether KARMAX is restarted in the middle or not.
// What did not fit is written on the next days, once.
func TestCaptureStaysInsideItsDay(t *testing.T) {
	for _, tc := range []struct {
		name        string
		size, facts int // characters of a fact; facts a day may come to
		limit       int
		restarts    bool
	}{{"facts", 0, 30, 0, false}, {"facts with restarts", 0, 30, 0, true}, {"a limit inside a session", 0, 10, 10, true},
		{"characters", 500, 16, 0, true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDayRig(t)
			r.kv = dayStore(t)
			r.model.size, r.limit.Facts = tc.size, tc.limit
			c := r.capturer(r.mem)
			for day := 1; day <= 2; day++ {
				for i := range 72 {
					r.session(fmt.Sprintf("d%d-%02d", day, i))
					if tc.restarts && i%7 == 3 {
						c = r.capturer(r.mem)
					}
					if _, err := c.Run(context.Background()); err != nil {
						t.Fatal(err)
					}
					r.now = r.now.Add(20 * time.Minute)
				}
				chars := 0
				for _, f := range r.mem.all() {
					chars += len([]rune(f))
				}
				if got := len(r.mem.all()); got != day*tc.facts || chars > day*8000 {
					t.Fatalf("after day %d: %d facts, %d characters", day, got, chars)
				}
				if len(r.alarms) != day {
					t.Fatalf("after day %d: %d alarms", day, len(r.alarms))
				}
				if r.model.asked > day*tc.facts/2+1 {
					t.Errorf("after day %d the model was asked %d times: a full day reads nothing", day, r.model.asked)
				}
			}
			seen := map[string]bool{}
			for _, f := range r.mem.all() {
				if seen[f] {
					t.Errorf("twice: %.60s", f)
				}
				seen[f] = true
			}
			if line := CaptureLine(r.kv, r.now.Add(-time.Hour)); line != "" {
				t.Errorf("no pass was noted, yet %q", line)
			}
			if err := NotePass(r.kv, r.now, nil); err != nil {
				t.Fatal(err)
			}
			if line := CaptureLine(r.kv, r.now.Add(-time.Hour)); !strings.HasPrefix(line, "ALARM") {
				t.Errorf("status says %q", line)
			}
		})
	}
}

// What the model reads in a day is bounded too: one whose judgement always
// fails would otherwise be paid for every 20 minutes.
func TestCaptureReadIsBounded(t *testing.T) {
	r := newDayRig(t)
	r.limit.Read = 100
	r.model.n = 0
	for i := range 20 {
		r.session(fmt.Sprintf("s%02d", i)) // 17 characters each
	}
	if _, err := r.capturer(r.mem).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.model.asked == 0 || r.model.asked*17 > 100 {
		t.Fatalf("asked %d times", r.model.asked)
	}
}

// fuse stops the process at the nth thing done to a store: before it, or
// after it was done and before anybody heard.
type fuse struct {
	left  int
	after bool
	blown bool
}

var errCrash = errors.New("crash")

func (f *fuse) do(op func() error) error {
	if f.blown {
		return errCrash // nothing runs after a crash
	}
	if f.left--; f.left == 0 {
		f.blown = true
		if f.after {
			_ = op()
		}
		return errCrash
	}
	return op()
}

type fusedKV struct {
	KV
	f *fuse
}

func (k fusedKV) KVSet(g, key, v string, ttl time.Duration) error {
	return k.f.do(func() error { return k.KV.KVSet(g, key, v, ttl) })
}
func (k fusedKV) KVDelete(g, key string) error {
	return k.f.do(func() error { return k.KV.KVDelete(g, key) })
}

type fusedCursors struct {
	Cursors
	f *fuse
}

func (c fusedCursors) Set(k string, v Cursor) error {
	return c.f.do(func() error { return c.Cursors.Set(k, v) })
}

type fusedMemory struct {
	CaptureMemory
	f *fuse
}

func (m fusedMemory) Save(ctx context.Context, e memory.MemoryEntry) (s memory.Saved, err error) {
	err = m.f.do(func() (err error) { s, err = m.CaptureMemory.Save(ctx, e); return })
	return s, err
}

func (m fusedMemory) AddNote(ctx context.Context, e memory.MemoryEntry) (n wk.Note, err error) {
	err = m.f.do(func() (err error) { n, err = m.CaptureMemory.AddNote(ctx, e); return })
	return n, err
}

// A crash between any two steps loses no fact, writes none twice and stays
// inside the day.
func TestCaptureCrashBetweenAnyTwoSteps(t *testing.T) {
	steps := 0
	for _, after := range []bool{false, true} {
		for n := 1; ; n++ {
			r := newDayRig(t)
			r.session("a")
			r.session("b")
			f := &fuse{left: n, after: after}
			kv, cur := r.kv, r.cur
			r.kv, r.cur = fusedKV{kv, f}, fusedCursors{cur, f}
			_, _ = r.capturer(fusedMemory{r.mem, f}).Run(context.Background())
			r.kv, r.cur = kv, cur
			if !f.blown {
				break
			}
			steps++
			// A file is done with only once all it gave is in memory.
			places, _ := kv.KVList(placeGroup)
			for _, e := range places {
				var p place
				if err := json.Unmarshal([]byte(e.Value), &p); err != nil {
					t.Fatal(err)
				}
				had := 0
				for _, x := range r.mem.all() {
					if strings.HasPrefix(x, p.Chat+"/") {
						had++
					}
				}
				if had != 3 {
					t.Errorf("step %d, after %v: the place in %s is stored with %d of its 3 facts", n, after, p.Chat, had)
				}
			}
			// What was judged is not judged again once any of it was written.
			written := map[string]bool{}
			for _, x := range r.mem.all() {
				key, _, _ := strings.Cut(x, " ")
				written[key] = true
			}
			for range 2 {
				r.now = r.now.Add(20 * time.Minute)
				if _, err := r.capturer(r.mem).Run(context.Background()); err != nil {
					t.Fatalf("step %d, after %v: %v", n, after, err)
				}
			}
			d, err := readDay(kv, dayOf(r.now))
			if err != nil {
				t.Fatal(err)
			}
			if got := len(r.mem.all()); got != 6 || d.Facts < got || d.Facts > got+1 {
				t.Errorf("step %d, after %v: %d facts kept, %d counted, want 6 of each: %q", n, after, got, d.Facts, r.mem.all())
			}
			if r.model.asked > 3 {
				t.Errorf("step %d, after %v: the model was asked %d times for 2 sessions", n, after, r.model.asked)
			}
			for key := range written {
				if r.model.of[key] != 1 {
					t.Errorf("step %d, after %v: %s was judged %d times", n, after, key, r.model.of[key])
				}
			}
			if left, _ := kv.KVList(leftGroup); len(left) != 0 {
				t.Errorf("step %d, after %v: %d still to be written", n, after, len(left))
			}
		}
	}
	if steps < 30 {
		t.Errorf("only %d crashes tried", steps)
	}
}

// A transcript nobody wrote to is not opened again, and one that grew is read
// from where it was left. Told by changing what was read already without
// changing the file's size or time.
func TestAnUnchangedTranscriptIsNotRead(t *testing.T) {
	dir := t.TempDir()
	at := capT0
	pad := strings.Repeat("-", 2*markSize) // so that the change is not where a file is told by
	writeFixtures(t, dir, []session{{id: "s1", cwd: dirAcme, ended: at, lines: []rec{userLine("s1", "u1", dirAcme, at, pad+"the first words"+pad)}}})
	path := filepath.Join(dir, "projects", chatlog.Slug(dirAcme), "s1.jsonl")
	src := &SessionSource{Config: sessionconsult.Config{ClaudeDir: dir, Now: func() time.Time { return at.Add(time.Hour) }, Alive: func(int) bool { return false }}}
	read := func() string {
		t.Helper()
		chats, err := src.Chats(context.Background())
		if err != nil || len(chats) != 1 {
			t.Fatalf("%v %v", chats, err)
		}
		var out []string
		for _, x := range src.Turns(chats[0], Cursor{}) {
			out = append(out, strings.Trim(x.Text, "-"))
		}
		return strings.Join(out, "|")
	}
	if got := read(); got != "the first words" {
		t.Fatal(got)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b = []byte(strings.Replace(string(b), "the first words", "THE OTHER WORDS", 1))
	put := func(b []byte, at time.Time) {
		t.Helper()
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, at, at); err != nil {
			t.Fatal(err)
		}
	}
	put(b, at)
	if got := read(); got != "the first words" {
		t.Errorf("an unchanged file was read again: %q", got)
	}
	more := strings.Replace(string(b), "THE OTHER WORDS", "and more", 1)
	more = strings.Replace(more, `"u1"`, `"u2"`, 1)
	put(append(b, more...), at.Add(time.Minute))
	if got := read(); got != "the first words|and more" {
		t.Errorf("a file that grew: %q", got)
	}
	put(b, at.Add(2*time.Minute)) // written anew, and shorter
	if got := read(); got != "THE OTHER WORDS" {
		t.Errorf("a file written anew: %q", got)
	}
}

func autoFiles(n int) map[string]string {
	out := map[string]string{}
	for i := range n {
		out[fmt.Sprintf("f%02d.md", i)] = autoFile(fmt.Sprintf("fact-%02d", i), "a fact", fmt.Sprintf("Fact number %02d holds.", i))
	}
	return out
}

// unsynced is an autoRig whose n files nothing has read yet.
func unsynced(t *testing.T, n int) (*AutoMemory, *autoStore) {
	a, mem, dir := autoRig(t, nil)
	for name, body := range autoFiles(n) {
		writeAuto(t, dir, name, body)
	}
	return a, mem
}

func TestAutoMemoryWaitsForAPersonAboveItsLimit(t *testing.T) {
	a, mem := unsynced(t, 51)
	kv := dayStore(t)
	a.State = &KVState{KV: kv}
	_, err := a.Sync(context.Background())
	var many *TooManyError
	if !errors.As(err, &many) || many.Files != 51 || many.Chars == 0 || mem.saves != 0 {
		t.Fatalf("%v, %d saves", err, mem.saves)
	}
	if rows, _ := kv.KVList(autoGroup); len(rows) != 0 {
		t.Errorf("%d rows of state", len(rows))
	}
	if err := NoteFiles(kv, capNow, err); err != nil {
		t.Fatal(err)
	}
	if line := CaptureLine(kv, capNow); !strings.Contains(line, AutoFilesMaxEnv+"=51") {
		t.Errorf("status says %q", line)
	}
	a.MaxNew = 51 // the person's yes
	if res, err := a.Sync(context.Background()); err != nil || res.Added != 51 {
		t.Fatalf("%+v %v", res, err)
	}
	a.MaxNew = 0 // what is held already counts no more
	if res, err := a.Sync(context.Background()); err != nil || res.Added != 0 || mem.saves != 51 {
		t.Fatalf("%+v %v", res, err)
	}
}

// A crash in the middle of a sync writes no file's memory twice, and the next
// sync goes on from there.
func TestAutoMemoryCrashBetweenAnyTwoSteps(t *testing.T) {
	for _, after := range []bool{false, true} {
		for n := 1; ; n++ {
			a, mem := unsynced(t, 5)
			kv := dayStore(t)
			f := &fuse{left: n, after: after}
			a.State = &KVState{KV: fusedKV{kv, f}}
			_, _ = a.Sync(context.Background())
			if !f.blown {
				break
			}
			a.State = &KVState{KV: kv}
			if _, err := a.Sync(context.Background()); err != nil {
				t.Fatal(err)
			}
			rows, _ := kv.KVList(autoGroup)
			// The one written just before the crash is found again by its words.
			if len(mem.byHandle) != 5 || len(rows) != 5 || mem.saves > 6 {
				t.Errorf("step %d, after %v: %d memories, %d files known, %d saves for 5 files", n, after, len(mem.byHandle), len(rows), mem.saves)
			}
		}
	}
}
