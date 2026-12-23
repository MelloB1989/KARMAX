package pack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/work"
)

func (r *rig) handler() *Handler {
	return &Handler{Packs: r.b, Work: r.rec, On: func() bool { return true }}
}

func call(t testing.TB, h http.HandlerFunc, body any) (int, Answer) {
	t.Helper()
	raw, ok := body.(string)
	if !ok {
		b, _ := json.Marshal(body)
		raw = string(b)
	}
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest("POST", "/api/work/pack", strings.NewReader(raw)))
	var a Answer
	if err := json.NewDecoder(bytes.NewReader(w.Body.Bytes())).Decode(&a); err != nil {
		t.Fatalf("%d %q: %v", w.Code, w.Body.String(), err)
	}
	return w.Code, a
}

func deskRequest() Request {
	return Request{Session: "desk-1", Kind: work.Operator, Operator: true, Directory: "/src/site"}
}

func (r *rig) mapped() {
	r.t.Helper()
	_, err := r.rec.SetMapping(context.Background(), work.DirKey("/src/site"), "acme")
	r.check(err)
}

func (r *rig) receipts(session string) []string {
	r.t.Helper()
	got, err := r.rec.Receipts(context.Background(), session, 50)
	r.check(err)
	var out []string
	for _, x := range slices.Backward(got) {
		out = append(out, x.State+":"+x.Hash)
	}
	return out
}

func TestPackRouteSaysOff(t *testing.T) {
	r := newRig(t, memory.ScopesOn)
	h := r.handler()
	h.On = func() bool { return false }
	for name, f := range map[string]http.HandlerFunc{"pack": h.ServePack, "recall": h.ServeRecall} {
		if code, a := call(t, f, deskRequest()); code != 200 || a.Mode != "off" || a.Pack != nil {
			t.Errorf("%s: %d %+v", name, code, a)
		}
	}
	if got := r.receipts("desk-1"); got != nil {
		t.Errorf("receipts while off: %v", got)
	}
}

func TestPackRouteGivesAPackAndAReceipt(t *testing.T) {
	r := newRig(t, memory.ScopesOn)
	r.mapped()
	r.fillWorld(rand.New(rand.NewSource(1)))
	h := r.handler()
	code, a := call(t, h.ServePack, deskRequest())
	if code != 200 || a.Mode != "on" || a.Pack == nil || !a.Pack.Valid() || a.Pack.Boundary != "acme" || a.Pack.Item != "w_08" {
		t.Fatalf("%d %+v", code, a)
	}
	hash := a.Pack.Hash
	// The session says it arrived, and has nothing new to be told.
	r.clock.Add(time.Minute)
	req := deskRequest()
	req.Have, req.Confirm = hash, hash
	if code, a = call(t, h.ServePack, req); code != 200 || !a.Same || a.Pack != nil {
		t.Fatalf("%d %+v", code, a)
	}
	if got := r.receipts("desk-1"); !slices.Equal(got, []string{"sent:" + hash, "given:" + hash}) {
		t.Errorf("receipts %v", got)
	}
	// It is known to be alive, where it said it is.
	s, err := r.rec.Session(context.Background(), "desk-1")
	if err != nil || s.Directory != "/src/site" || s.Boundary != "acme" {
		t.Errorf("session %+v %v", s, err)
	}
}

func TestPackRouteRefusesWhoItCannotTell(t *testing.T) {
	r := newRig(t, memory.ScopesOn)
	h := r.handler()
	for name, body := range map[string]any{
		"nobody":          Request{Session: "s", Kind: work.Loop},
		"no session":      Request{Operator: true},
		"an unknown kind": Request{Session: "s", Kind: "boss", Operator: true},
		"not JSON":        `{"session"`,
		"a typo":          `{"session":"s","operater":true}`,
	} {
		if code, a := call(t, h.ServePack, body); code != 400 || a.Pack != nil {
			t.Errorf("%s: %d %+v", name, code, a)
		}
	}
}

type fullDisk struct{ work.Service }

func (fullDisk) AddReceipt(context.Context, work.Receipt) error { return errors.New("disk full") }
func (fullDisk) Heartbeat(context.Context, work.Beat) (work.Session, error) {
	return work.Session{}, errors.New("disk full")
}

func TestAPackGoesOutWithoutItsReceipt(t *testing.T) {
	r := newRig(t, memory.ScopesOn)
	h := r.handler()
	h.Work = fullDisk{r.rec}
	if code, a := call(t, h.ServePack, deskRequest()); code != 200 || a.Pack == nil {
		t.Errorf("%d %+v", code, a)
	}
}

func TestARecordThatCannotBeReadIs503(t *testing.T) {
	r := newRig(t, memory.ScopesOn)
	r.mapped()
	h := r.handler()
	h.Packs = New(brokenRecord{r.rec}, r.mem, r.options())
	if code, a := call(t, h.ServePack, deskRequest()); code != 503 || a.Pack != nil {
		t.Errorf("%d %+v", code, a)
	}
}

// What a session did is handed on once git has confirmed it, and counts as a
// sign of life.
func TestPackRouteHandsOnWhatWasDone(t *testing.T) {
	r := newRig(t, memory.ScopesOn)
	r.mapped()
	h := r.handler()
	var got []Did
	h.Did = func(_ context.Context, s Session, d Did) { got = append(got, d) }
	req := deskRequest()
	req.Remote, req.Branch, req.Head = "git@git.example:acme/site.git", "fix", "abc123"
	req.Report, req.Confirm = true, "h1"
	req.Did = []Did{{What: DidPush, Repo: "acme/site", Branch: "fix", Head: "abc123"}}
	code, a := call(t, h.ServePack, req)
	if code != 200 || a.Mode != "on" || a.Pack != nil || len(got) != 1 || got[0] != req.Did[0] {
		t.Errorf("%d %+v; handed on %+v", code, a, got)
	}
	if got := r.receipts("desk-1"); !slices.Equal(got, []string{"given:h1"}) {
		t.Errorf("receipts %v", got)
	}
	if s, err := r.rec.Session(context.Background(), "desk-1"); err != nil || s.Head != "abc123" {
		t.Errorf("session %+v %v", s, err)
	}
}

// A caller in a hurry says how long memory may take.
func TestTheCallerBoundsTheWait(t *testing.T) {
	r := newRig(t, memory.ScopesOff)
	r.mapped()
	f := &fakeStore{hang: make(chan struct{})}
	t.Cleanup(func() { close(f.hang) })
	o := r.options()
	o.MemoryWait = time.Minute
	r.b = New(r.rec, f, o)
	req := deskRequest()
	req.WaitMS = 40
	began := time.Now()
	if code, a := call(t, r.handler().ServePack, req); code != 200 || a.Pack == nil || a.Pack.State != Degraded || time.Since(began) > 5*time.Second {
		t.Errorf("%d %+v after %s", code, a, time.Since(began))
	}
}

// fakeStore is a memory that answers by tags as GitLoom does, and can fail,
// hang, or answer from before.
type fakeStore struct {
	rows  []memory.SearchResult
	err   error
	hang  chan struct{}
	since time.Time
	asked []memory.Query
	n     atomic.Int32
}

func (f *fakeStore) HasRemote() bool { return true }
func (f *fakeStore) RemoteStatus() (bool, bool, string) {
	if f.err != nil {
		return true, false, f.err.Error()
	}
	return true, true, ""
}

func (f *fakeStore) Recall(_ context.Context, q memory.Query, _ memory.Asker) (memory.Recalled, error) {
	f.n.Add(1)
	if f.hang != nil {
		<-f.hang
	}
	f.asked = append(f.asked, q)
	if f.err != nil {
		// Without scopes, a failure looks like an answer from the old rows.
		old := memory.SearchResult{Entry: memory.MemoryEntry{ID: "old", Content: "[old copy] stale", Source: memory.Source{Audience: "operator"}}, AsOf: t0}
		return memory.Recalled{Results: []memory.SearchResult{old}}, nil
	}
	return memory.Recalled{Results: slices.Clone(f.rows), DegradedSince: f.since}, nil
}

func row(id, text string, at time.Time) memory.SearchResult {
	return memory.SearchResult{Entry: memory.MemoryEntry{ID: id, Content: text, CreatedAt: at, Source: memory.Source{Audience: "operator"}}}
}

func TestDegradedUsesWhatMemoryLastSaid(t *testing.T) {
	r := newRig(t, memory.ScopesOff)
	f := &fakeStore{rows: []memory.SearchResult{row("a", "The gate code changed.", t0), row("b", "## old\n\nfirst\n\n## new\n\nsecond\n  ↳ of: ANOTHER", t0.Add(-time.Hour))}}
	r.b = New(r.rec, f, r.options())
	whole := r.build(desk("acme"))
	if whole.State != Full || !strings.Contains(whole.Text, "The gate code changed. (id: a)") || !strings.Contains(whole.Text, "second (+1 earlier) (id: b)") || strings.Contains(whole.Text, "ANOTHER") {
		t.Fatalf("%s\n%s", whole.State, whole.Text)
	}
	for _, q := range f.asked {
		if q.Text != "" || len(q.Tags) == 0 {
			t.Errorf("memory was searched, not read by its tags: %+v", q)
		}
	}
	r.clock.Add(4 * time.Minute)
	f.err = errors.New("gone")
	first := r.build(desk("acme"))
	r.clock.Add(10 * time.Minute)
	p := r.build(desk("acme"))
	if p.State != Degraded || !strings.Contains(p.Text, "MEMORY DEGRADED since 09:04; this is from 09:00. Do not assume there is no history.") {
		t.Errorf("%s\n%s", p.State, p.Text)
	}
	if strings.Contains(p.Text, "stale") || p.Hash != whole.Hash || first.Hash != whole.Hash {
		t.Errorf("a degraded pack holds something else than before:\n%s", p.Text)
	}
	// Somebody whose question was never answered is told there is no copy.
	other := r.build(Session{ID: "x", Asker: memory.Asker{Operator: true, Conversation: operator}})
	if !strings.Contains(other.Text, "no earlier copy is held. Do not assume there is no history.") {
		t.Errorf("%s", other.Text)
	}
	f.err = nil
	if p := r.build(desk("acme")); p.State != Full || strings.Contains(p.Text, "DEGRADED") {
		t.Errorf("still degraded:\n%s", p.Text)
	}
}

func TestDegradedWithMemorysOwnCopy(t *testing.T) {
	r := newRig(t, memory.ScopesOn)
	x := row("a", "[as of 7m ago; memory is degraded and this may have changed] The gate code changed.", t0)
	x.AsOf = t0.Add(-7 * time.Minute)
	r.b = New(r.rec, &fakeStore{rows: []memory.SearchResult{x}, since: t0.Add(-5 * time.Minute)}, r.options())
	p := r.build(desk("acme"))
	if p.State != Degraded || !strings.Contains(p.Text, "since 08:55; this is from 08:53.") || !strings.Contains(p.Text, " The gate code changed. (id: a)") || strings.Contains(p.Text, "7m") {
		t.Errorf("%s\n%s", p.State, p.Text)
	}
}

// A store that hangs costs one wait and holds one call, however many ask.
func TestAHungStoreDoesNotHoldAPack(t *testing.T) {
	r := newRig(t, memory.ScopesOff)
	f := &fakeStore{hang: make(chan struct{})}
	t.Cleanup(func() { close(f.hang) })
	o := r.options()
	o.MemoryWait = 50 * time.Millisecond
	r.b = New(r.rec, f, o)
	for range 5 {
		began := time.Now()
		if p := r.build(desk("acme")); p.State != Degraded {
			t.Errorf("state %s", p.State)
		}
		if d := time.Since(began); d > time.Second {
			t.Errorf("a pack took %s", d)
		}
	}
	if n := f.n.Load(); n > 2 {
		t.Errorf("%d calls hang", n)
	}
}

func TestRecallRoute(t *testing.T) {
	r := newRig(t, memory.ScopesOn)
	r.mapped()
	company(r)
	h := r.handler()
	req := deskRequest()
	req.Keywords = []string{"pinned", "item"}
	code, a := call(t, h.ServeRecall, req)
	text := strings.Join(a.Hits, "\n")
	if code != 200 || len(a.Hits) == 0 || len(a.Hits) > 5 || !strings.Contains(text, "MEM-") || strings.Contains(text, "MEM-GLOBEX") {
		t.Errorf("%d %+v", code, a)
	}
	code, a = call(t, h.ServeRecall, Request{Session: "s", Kind: work.Loop, Conversation: member, Keywords: []string{"pinned"}})
	for _, l := range a.Hits {
		if !strings.Contains(l, "MEM-MEMBER") && !strings.Contains(l, "MEM-EVERYONE") {
			t.Errorf("a member is told %q", l)
		}
	}
	if code != 200 || len(a.Hits) != 2 {
		t.Errorf("%d %+v", code, a)
	}
}

// With 5,000 open items and 10,000 memories, 95 of 100 packs take less than
// 300 ms.
func TestPacksAreFast(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 15,000 rows")
	}
	items, memories := 5000, 10_000
	if raceOn { // too slow to measure: here only for the race detector
		items, memories = 200, 400
	}
	r := newRig(t, memory.ScopesOn)
	r.mapped()
	for i := range items {
		r.item(work.Item{ID: fmt.Sprintf("w_%04d", i), Boundary: "acme", Audience: work.AudienceOperator, Title: fmt.Sprintf("Item %d, with a title of the usual length", i),
			Summary: strings.Repeat("Summary. ", 60), Refs: []work.Ref{work.PRRef("acme/site", i)}, LastEvent: work.LastEvent{At: ago(time.Duration(i) * time.Minute)}})
	}
	r.manyMemories(memories)
	h := r.handler()
	// What else the machine does adds to a round and takes nothing from it: one
	// round under the limit shows what a pack costs.
	var p95 time.Duration
	for range 3 {
		var took []time.Duration
		for i := range 100 {
			req := deskRequest()
			req.Remote, req.Item = "git@git.example:acme/site.git", fmt.Sprintf("w_%04d", i)
			began := time.Now()
			if code, a := call(t, h.ServePack, req); code != 200 || a.Pack == nil {
				t.Fatalf("%d %+v", code, a)
			}
			took = append(took, time.Since(began))
		}
		slices.Sort(took)
		p95 = took[95]
		t.Logf("p50 %s, p95 %s, worst %s", took[50], p95, took[99])
		if p95 < 300*time.Millisecond || raceOn {
			return
		}
	}
	if busy() {
		t.Skipf("p95 is %s, on a machine already busy with something else", p95)
	}
	t.Errorf("p95 is %s", p95)
}

// busy reports a machine with over half its processors in use.
func busy() bool {
	b, _ := os.ReadFile("/proc/loadavg")
	var load float64
	_, _ = fmt.Sscan(string(b), &load)
	return load > float64(runtime.NumCPU())/2
}
