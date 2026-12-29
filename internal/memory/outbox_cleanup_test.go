package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// What the store shows right is not failing, however many tries it took.
func TestARowTheStoreShowsRightIsNotFailing(t *testing.T) {
	live(t)
	l := newTrue(t)
	r := l.r
	core, logs := observer.New(zap.ErrorLevel)
	r.o.log = zap.New(core)
	told := 0
	r.o.notify = func(string, string) { told++ }
	l.docs[kpath] = &tdoc{content: kestrel}

	drop := true
	l.lose = func() bool { return drop }
	id, err := r.o.queue("test-ns", "test", rowFact, kpath, MemoryEntry{ID: kpath}, []string{kestrel}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for range 60 {
		r.pass()
		if x := rowOf(t, r, id); x.Failing > 0 {
			drop = false
			break
		}
		r.clock.advance(time.Minute)
	}
	if rowOf(t, r, id).Failing == 0 {
		t.Fatal("a removal that is lost again and again was never failing")
	}
	l.mu.Lock()
	delete(l.docs, kpath) // the last one did arrive
	l.mu.Unlock()
	for range 100 {
		r.clock.advance(time.Minute)
		r.pass()
	}
	if x := rowOf(t, r, id); x.Status != store.OutboxSaved || x.Failing != 0 || x.Reason != "" {
		t.Errorf("the row is %+v", x)
	}
	if told != 0 || logs.Len() != 0 {
		t.Errorf("a false alarm: told %d times, logged %v", told, logs.All())
	}
}

// A store that takes writes and applies none is an outage, whatever arrived
// before it and is still being looked at.
func TestAStoreThatAppliesNothingIsToldOf(t *testing.T) {
	live(t)
	l := newTrue(t)
	r := l.r
	core, logs := observer.New(zap.ErrorLevel)
	r.o.log = zap.New(core)
	remove := func(i int) {
		p := fmt.Sprintf("facts/context/old-%d.md", i)
		l.mu.Lock()
		l.docs[p] = &tdoc{content: kestrel}
		l.mu.Unlock()
		if _, err := r.o.queue("test-ns", "test", rowFact, p, MemoryEntry{ID: p}, []string{kestrel}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 20 {
		remove(i)
		r.pass()
		r.clock.advance(3 * time.Minute)
	}
	if logs.Len() != 0 {
		t.Fatalf("told while all went well: %v", logs.All())
	}
	l.lose = func() bool { return true }
	remove(99)
	for i := range 120 {
		r.pass()
		r.clock.advance(time.Minute)
		if logs.Len() > 0 {
			t.Logf("told after %d minutes", i)
			return
		}
	}
	t.Error("nothing arrived for two hours, and nobody was told")
}

// A fact stays until what takes its place is in the store, however long that
// one is lost, and though removals are due: a cut in between leaves one of them.
func TestARemovalWaitsForItsReplacement(t *testing.T) {
	live(t)
	l := newTrue(t)
	r := l.r
	const old, now = "facts/context/old.md", "facts/context/new.md"
	l.docs[old] = &tdoc{content: kestrel}
	l.lose = func() bool { return true }
	id, err := r.o.queue("test-ns", "test", rowFact, now, MemoryEntry{ID: now, Role: "system", Content: "Kestrel is in Rust.", CreatedAt: r.clock.now()}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.o.queue("test-ns", "test", rowFact, old, MemoryEntry{ID: old, After: id}, []string{kestrel}, nil); err != nil {
		t.Fatal(err)
	}
	for i := range 90 {
		r.pass()
		r.clock.advance(time.Minute)
		if l.get(old) == nil && l.get(now) == nil {
			t.Fatalf("after %d minutes neither is in the store", i)
		}
		if i == 45 {
			if l.get(old) == nil {
				t.Fatal("removed while its replacement was lost")
			}
			l.mu.Lock()
			l.lose = nil
			l.mu.Unlock()
		}
	}
	for range 90 {
		r.pass()
		r.clock.advance(time.Minute)
	}
	if l.get(old) != nil || l.get(now) == nil {
		t.Errorf("the store has the old %v and the new %v", l.get(old), l.get(now))
	}
}

// bulkLoom is a GitLoom on a clock of its own: every call takes time, a write
// is applied later, one after the other, and a path that was removed is not
// removed again within 5 minutes.
type bulkLoom struct {
	mu        sync.Mutex
	rnd       *rand.Rand
	clock     *testClock
	docs      map[string]*tdoc
	jobs      []bulkJob
	free      time.Time
	removed   map[string]time.Time
	gets      int
	writes    int
	forgets   int
	lost      int
	dropped   int
	sunk      int // forgets refused whole over a path that is not there
	worstLag  time.Duration
	during    func()            // called while a request is under way
	onWrite   func(path string) // called for each document accepted
	cancelAt  int
	cancelNow func()
	looks     map[string]int // GETs by path
	beside    bool           // what asks does so while the outbox works, and takes none of its time
	trace     func(format string, args ...any)
}

type bulkJob struct {
	at time.Time
	do func()
}

func (l *bulkLoom) apply() {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.clock.now()
	for len(l.jobs) > 0 && !l.jobs[0].at.After(now) {
		l.jobs[0].do()
		l.jobs = l.jobs[1:]
	}
}

func (l *bulkLoom) later(do func()) {
	now := l.clock.now()
	took := time.Duration(1+l.rnd.Intn(15)) * time.Second
	switch l.rnd.Intn(12) {
	case 0:
		took = 48 * time.Second
	case 1:
		took = 60 * time.Second
	}
	if l.free.Before(now) {
		l.free = now
	}
	l.free = l.free.Add(took)
	l.worstLag = max(l.worstLag, l.free.Sub(now))
	if l.rnd.Intn(40) == 0 {
		l.lost++
		return
	}
	l.jobs = append(l.jobs, bulkJob{l.free, do})
}

func (l *bulkLoom) ServeHTTP(w http.ResponseWriter, q *http.Request) {
	took := 80 * time.Millisecond
	if q.Method != http.MethodGet {
		took = time.Second
	}
	l.mu.Lock()
	beside, during := l.beside, l.during
	l.mu.Unlock()
	if !beside {
		l.clock.advance(took)
	}
	if during != nil {
		during()
	}
	l.apply()
	l.mu.Lock()
	defer l.mu.Unlock()
	path := q.URL.Query().Get("path")
	switch {
	case q.URL.Path == "/v1/namespaces":
		writeJSON(w, map[string]any{"status": "ok"})
	case q.Method == http.MethodPost && q.URL.Path == "/v1/memories":
		var body struct {
			Memories []struct {
				Path, Content string
				Tags          []string
				Occurred      any `json:"occurred_at"`
			}
		}
		_ = decodeJSON(q, &body)
		l.writes++
		if l.trace != nil {
			l.trace("write %d docs, first %s", len(body.Memories), body.Memories[0].Path)
		}
		upd := l.clock.now().Unix()
		docs := map[string]*tdoc{}
		for _, m := range body.Memories {
			d := &tdoc{content: m.Content, tags: m.Tags, upd: upd}
			switch at := m.Occurred.(type) {
			case float64:
				d.occ = int64(at)
			case json.Number:
				d.occ, _ = at.Int64()
			}
			docs[m.Path] = d
			if l.onWrite != nil {
				l.onWrite(m.Path)
			}
		}
		l.later(func() {
			for p, d := range docs {
				if old := l.docs[p]; old != nil && d.occ == 0 {
					d.occ = old.occ
				}
				l.docs[p] = d
			}
		})
		if l.cancelNow != nil && l.writes+l.forgets == l.cancelAt {
			l.cancelNow() // KARMAX stops before it hears the answer
		}
		writeJSON(w, map[string]any{"written": len(docs)})
	case q.Method == http.MethodDelete:
		l.forgets++
		if l.trace != nil {
			l.trace("forget %d paths, first %.40s", strings.Count(path, ",")+1, path)
		}
		now := l.clock.now()
		var gone []string
		for _, p := range strings.Split(path, ",") {
			if at, ok := l.removed[p]; ok && now.Sub(at) < 5*time.Minute {
				l.dropped++
				continue
			}
			l.removed[p] = now
			gone = append(gone, p)
		}
		l.later(func() {
			// All or nothing, as GitLoom's engine.Forget.
			for _, p := range gone {
				if l.docs[p] == nil {
					l.sunk++
					return
				}
			}
			for _, p := range gone {
				delete(l.docs, p)
			}
		})
		if l.cancelNow != nil && l.writes+l.forgets == l.cancelAt {
			l.cancelNow()
		}
		writeJSON(w, map[string]any{"status": "accepted"})
	case strings.HasPrefix(q.URL.Path, "/v1/memories"):
		l.gets++
		if l.looks != nil {
			l.looks[path]++
		}
		file, slug, section := strings.Cut(path, "#")
		d, content := l.docs[file], ""
		if d != nil {
			content = d.content
		}
		if d != nil && section {
			content = ""
			for _, f := range splitFacts(d.content) {
				if f.header != "" && serverSlug(f.header) == slug {
					content = f.body
				}
			}
		}
		if content == "" {
			w.WriteHeader(http.StatusNotFound)
			writeJSON(w, map[string]any{"error": map[string]any{"code": "not_found", "message": "x"}})
			return
		}
		writeJSON(w, map[string]any{"path": path, "content": content, "updated_at": d.upd, "occurred_at": d.occ,
			"tags": append([]string{}, d.tags...), "user_tags": append([]string{}, d.tags...), "confidence": 0.85})
	default:
		http.NotFound(w, q)
	}
}

func cpu() time.Duration {
	var u syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &u)
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// A clean-up of the whole memory: with KARMAX_TRIAL=1 7,000 removals, 600
// corrections and 300 new facts over 6,500 documents, else a twentieth of it.
func TestACleanUpLeavesRoomForOrdinaryWrites(t *testing.T) {
	live(t)
	scale := 20
	if os.Getenv("KARMAX_TRIAL") != "" {
		scale = 1
	}
	limit := 24 * time.Hour
	if d, err := time.ParseDuration(os.Getenv("KARMAX_TRIAL_STOP")); err == nil {
		limit = d // for a profile of the busy part
	}
	feed, _ := strconv.Atoi(os.Getenv("KARMAX_TRIAL_FEED"))
	const sections = 50
	single, many := 6400/scale, 100/scale
	r := newOutRig(t)
	l := &bulkLoom{rnd: rand.New(rand.NewSource(1)), clock: r.clock, docs: map[string]*tdoc{}, removed: map[string]time.Time{}}
	srv := httptest.NewServer(l)
	defer srv.Close()
	r.url = srv.URL

	march := time.Date(2026, 3, 2, 12, 0, 0, 0, time.UTC)
	old := r.clock.now().Add(-24 * time.Hour).Unix()
	want := map[string]map[string]bool{} // the facts each document should have
	type op struct{ kind, path, handle, was, now string }
	var ops []op
	for i := range single {
		p, text := fmt.Sprintf("facts/projects/p%04d.md", i), fmt.Sprintf("Project %04d uses tool %d.", i, i%7)
		l.docs[p] = &tdoc{content: text, tags: []string{"project"}, occ: march.Unix(), upd: old}
		want[p] = map[string]bool{text: true}
		switch {
		case i < 4700/scale:
			ops = append(ops, op{"forget", p, p, text, ""})
		case i < 5000/scale:
			ops = append(ops, op{"correct", p, p, text, fmt.Sprintf("Project %04d uses nothing.", i)})
		}
	}
	for i := range many {
		p := fmt.Sprintf("facts/people/m%03d.md", i)
		want[p] = map[string]bool{}
		var facts []docFact
		for j := range sections {
			text := fmt.Sprintf("Person %03d did thing %02d.", i, j)
			h := sectionHeader(text, march, time.UTC)
			facts = append(facts, docFact{header: h, body: text})
			want[p][text] = true
			handle := p + "#" + serverSlug(h)
			switch {
			case j == 0: // stays
			case j <= 23:
				ops = append(ops, op{"forget", p, handle, text, ""})
			case j <= 26:
				ops = append(ops, op{"correct", p, handle, text, fmt.Sprintf("Person %03d never did %02d.", i, j)})
			}
		}
		l.docs[p] = &tdoc{content: joinFacts(facts), tags: []string{"person"}, occ: march.Unix(), upd: old}
	}
	for i := range 300 / scale {
		text := fmt.Sprintf("Added fact %03d is new.", i)
		ops = append(ops, op{"add", fmt.Sprintf("facts/context/added-%03d.md", i), "", "", text})
	}
	l.rnd.Shuffle(len(ops), func(i, j int) { ops[i], ops[j] = ops[j], ops[i] })

	core, logs := observer.New(zap.ErrorLevel)
	told := 0
	ready := func() {
		r.restart(true)
		r.o.log = zap.New(core)
		r.o.notify = func(a, b string) { told++; t.Logf("told: %s: %s", a, b) }
	}
	ready()
	if os.Getenv("KARMAX_TRIAL_TRACE") != "" {
		t0 := r.clock.now()
		l.looks = map[string]int{}
		l.trace = func(f string, a ...any) {
			fmt.Fprintf(os.Stderr, "%8.0fs %s\n", r.clock.now().Sub(t0).Seconds(), fmt.Sprintf(f, a...))
		}
		defer func() {
			n := map[int]int{}
			for _, c := range l.looks {
				n[c]++
			}
			fmt.Fprintln(os.Stderr, "documents by GETs:", n)
		}()
	}

	// KARMAX's ordinary writes go on, about one every two minutes.
	queuedAt, waited, slowest := map[string]time.Time{}, []time.Duration{}, ""
	start, n := r.clock.now(), 0
	nextOrdinary, busy := start.Add(30*time.Second), true
	l.onWrite = func(p string) {
		if at, ok := queuedAt[p]; ok {
			w := r.clock.now().Sub(at)
			if len(waited) == 0 || w > slowestOf(waited) {
				slowest = fmt.Sprintf("%s at %v", p, at.Sub(start).Round(time.Second))
			}
			waited = append(waited, w)
			delete(queuedAt, p)
		}
	}
	turn := WithSource(context.Background(), Internal("test"))
	l.during = func() {
		now := r.clock.now()
		if !busy || now.Before(nextOrdinary) {
			return
		}
		nextOrdinary = now.Add(time.Duration(60+rand.New(rand.NewSource(int64(n))).Intn(120)) * time.Second)
		text, p := fmt.Sprintf("Ordinary fact %04d was said.", n), fmt.Sprintf("facts/context/ordinary-%04d.md", n)
		n++
		if _, err := r.o.queue("test-ns", "test", rowFact, p, stamped(turn, fact(fmt.Sprint("ordinary ", n), text), now), nil, nil); err != nil {
			t.Error(err)
		}
		l.mu.Lock()
		queuedAt[p] = now
		l.mu.Unlock()
		want[p] = map[string]bool{text: true}
	}

	own := WithOwnToken(context.Background())
	hand := func(o op) {
		var err error
		switch o.kind {
		case "forget":
			_, err = r.m.ForgetFact(WithEveryMemory(own), o.handle)
			delete(want[o.path], o.was)
		case "correct":
			_, err = r.m.Correct(WithEveryMemory(own), o.handle, o.now)
			delete(want[o.path], o.was)
			want[o.path][o.now] = true
		case "add":
			e := stamped(own, MemoryEntry{Role: "system", Content: o.now, Tags: []string{"added"}, Category: "context", OccurredAt: march}, r.clock.now())
			_, err = r.o.queue("test-ns", "test", rowFact, o.path, e, nil, nil)
			want[o.path] = map[string]bool{o.now: true}
		}
		if err != nil {
			t.Fatalf("%+v: %v", o, err)
		}
	}
	count := func() int {
		n, refused, _, _, err := r.db.MemoryOutboxCounts()
		if err != nil {
			t.Fatal(err)
		}
		return n + refused
	}
	size := func() (rows int, bytes int64) {
		held, err := r.db.HeldMemory("test-ns")
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range held {
			bytes += int64(len(x.Entry) + len(x.Old) + len(x.Path) + 200)
		}
		return len(held), bytes
	}

	var handCPU, passCPU, handedFor, lastSaved time.Duration
	most, mostBytes, restarted, passes := 0, int64(0), false, 0
	wall := time.Now()
	last := r.clock.now()
	for r.clock.now().Sub(start) < limit {
		// As many as the two reads of each allow in that time. They are handed
		// over while the outbox works, so they take none of its own.
		share := max(1, int(r.clock.now().Sub(last)/(160*time.Millisecond)))
		last = r.clock.now()
		ahead := r.clock.now()
		l.mu.Lock()
		during := l.during
		l.during, l.beside = nil, true
		l.mu.Unlock()
		c := cpu()
		if feed > 0 { // no more than that wait to be sent
			waiting, err := r.db.WaitingMemory()
			if err != nil {
				t.Fatal(err)
			}
			share = min(share, max(0, feed-waiting))
		}
		for range min(share, len(ops)) {
			hand(ops[0])
			ops = ops[1:]
			if len(ops) == 0 {
				handedFor = ahead.Sub(start)
			}
		}
		handCPU += cpu() - c
		l.mu.Lock()
		l.during, l.beside = during, false
		l.mu.Unlock()
		if rows := count(); rows > most+most/20 {
			most, mostBytes = size()
		}
		if !restarted && l.writes+l.forgets > 40/scale {
			// It stops in the middle of a request.
			ctx, cancel := context.WithCancel(context.Background())
			l.cancelAt, l.cancelNow = l.writes+l.forgets+1, cancel
			for range 5 {
				if _, _ = r.o.pass(ctx, false); ctx.Err() != nil {
					break
				}
				r.clock.advance(30 * time.Second)
			}
			cancel()
			l.cancelNow = nil
			ready()
			restarted = true
		}
		c = cpu()
		next, _ := r.o.pass(context.Background(), false)
		passCPU += cpu() - c
		passes++
		r.clock.advance(min(max(next, time.Second), 5*time.Second))
		l.apply()
		if rows := count(); rows == 0 && len(ops) == 0 && len(l.jobs) == 0 {
			lastSaved = r.clock.now().Sub(start)
			break
		}
		if busy && len(ops) == 0 {
			if count() < most/20 {
				busy = false // the rest of it is only looks
			}
		}
	}

	rows := count()
	wrong := 0
	for p, facts := range want {
		d, have := l.docs[p], map[string]bool{}
		if d != nil {
			for _, f := range splitFacts(d.content) {
				have[strings.TrimSpace(f.body)] = true
			}
		}
		ok := len(have) == len(facts)
		for f := range facts {
			ok = ok && have[f]
		}
		if ok && d != nil && !strings.Contains(p, "ordinary") && d.occ != march.Unix() {
			ok = false
		}
		if !ok {
			if wrong++; wrong <= 5 {
				t.Errorf("%s: has %v (%+v), want %v", p, have, d, facts)
			}
		}
	}
	var sum time.Duration
	for _, w := range waited {
		sum += w
	}
	t.Logf("all saved after %v, handed over in %v; %d write and %d forget requests, %d GETs; %d passes, %v real",
		lastSaved.Round(time.Second), handedFor.Round(time.Second), l.writes, l.forgets, l.gets, passes, time.Since(wall).Round(time.Second))
	t.Logf("ordinary: %d, slowest %v (%s), mean %v; CPU handing over %v, sending %v (with the fake store's); at most %d rows, %d KB; lost %d, dropped %d, sunk %d, the store at most %v behind",
		len(waited), slowestOf(waited).Round(time.Second), slowest, (sum / time.Duration(max(1, len(waited)))).Round(time.Second),
		handCPU.Round(time.Millisecond), passCPU.Round(time.Millisecond), most, mostBytes>>10, l.lost, l.dropped, l.sunk, l.worstLag)
	if rows != 0 || len(queuedAt) != 0 || !restarted {
		t.Errorf("%d rows left, %d ordinary writes never sent, restarted %v", rows, len(queuedAt), restarted)
	}
	if wrong != 0 {
		t.Errorf("%d documents are wrong", wrong)
	}
	if told != 0 || logs.Len() != 0 {
		t.Errorf("false alarms: told %d, logged %d: %v", told, logs.Len(), logs.All())
	}
	if w := slowestOf(waited); w >= 3*time.Minute {
		t.Errorf("an ordinary write waited %v", w)
	}
}

func stamped(ctx context.Context, e MemoryEntry, now time.Time) MemoryEntry {
	e.CreatedAt = now
	if e.Source.Channel == "" {
		e.Source = SourceFrom(ctx)
	}
	return e
}

func slowestOf(ws []time.Duration) (out time.Duration) {
	for _, w := range ws {
		out = max(out, w)
	}
	return out
}
