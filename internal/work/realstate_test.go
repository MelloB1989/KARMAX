package work_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// These tests run the copier against a real GitLoom /v1/state, not the fake.
// They are opt-in: set GITLOOM_STATE_URL and GITLOOM_STATE_KEY (an
// account-wide key); GITLOOM_STATE_SCOPED_KEY (a key confined to another
// namespace) and GITLOOM_STATE_RESTART (a shell command that kill -9s the
// server and starts it again) enable the tests that need them. Each test
// writes to a namespace of its own.

func realEnv(t testing.TB) (base, key string) {
	t.Helper()
	base, key = os.Getenv("GITLOOM_STATE_URL"), os.Getenv("GITLOOM_STATE_KEY")
	if base == "" || key == "" {
		t.Skip("GITLOOM_STATE_URL and GITLOOM_STATE_KEY not set")
	}
	return base, key
}

// proxy sits between the copier and the real server: it can be down, lose
// the answer to a write the server stored, and counts what passes.
type proxy struct {
	URL    string
	target string
	mu     sync.Mutex
	down   bool
	lose   func(key string) bool
	reqs   map[string]int // "PUT 200", "GET 200", ...
	keys   []string       // keys written, in order
	puts   int            // writes the server stored (answered 200 to the proxy)
	bytes  int64          // request and answer bodies
}

func newProxy(t testing.TB, target string) *proxy {
	p := &proxy{target: strings.TrimRight(target, "/"), reqs: map[string]int{}}
	srv := httptest.NewServer(p)
	t.Cleanup(srv.Close)
	p.URL = srv.URL
	return p
}

func (p *proxy) set(f func()) { p.mu.Lock(); defer p.mu.Unlock(); f() }

func (p *proxy) counts() (reqs map[string]int, puts int, bytes int64) {
	p.set(func() {
		reqs = map[string]int{}
		for k, v := range p.reqs {
			reqs[k] = v
		}
		puts, bytes = p.puts, p.bytes
	})
	return
}

var hc = &http.Client{Timeout: 30 * time.Second}

func (p *proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var down bool
	var lose func(string) bool
	p.set(func() { down, lose = p.down, p.lose })
	fail := func(status int, code string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		fmt.Fprintf(w, `{"error":{"code":%q,"message":%q}}`, code, code)
	}
	if down {
		p.set(func() { p.reqs[r.Method+" down"]++ })
		fail(http.StatusServiceUnavailable, "unavailable")
		return
	}
	body, _ := io.ReadAll(r.Body)
	req, _ := http.NewRequestWithContext(r.Context(), r.Method, p.target+r.URL.RequestURI(), bytes.NewReader(body))
	req.Header = r.Header.Clone()
	res, err := hc.Do(req)
	if err != nil {
		p.set(func() { p.reqs[r.Method+" error"]++ })
		fail(http.StatusBadGateway, "proxy")
		return
	}
	out, _ := io.ReadAll(res.Body)
	res.Body.Close()
	key, _ := url.PathUnescape(strings.TrimPrefix(r.URL.EscapedPath(), "/v1/state/"))
	lost := r.Method == http.MethodPut && res.StatusCode == 200 && lose != nil && lose(key)
	p.set(func() {
		p.reqs[fmt.Sprint(r.Method, " ", res.StatusCode)]++
		p.bytes += int64(len(body) + len(out))
		if r.Method == http.MethodPut && res.StatusCode == 200 {
			p.puts++
			p.keys = append(p.keys, key)
		}
	})
	if lost {
		fail(http.StatusServiceUnavailable, "unavailable")
		return
	}
	for k, v := range res.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(res.StatusCode)
	_, _ = w.Write(out)
}

type realRig struct {
	t        testing.TB
	st       *store.Store
	e        *work.Engine
	c        *worktest.Clock
	px       *proxy
	cp       *work.Copier
	base     string
	key, ns  string
	clientNS string // the namespace the copier is given; ns unless a test changes it
}

func newRealRig(t testing.TB) *realRig {
	base, key := realEnv(t)
	r := &realRig{t: t, st: worktest.Store(t, ":memory:"), c: worktest.NewClock(), base: base, key: key,
		ns: fmt.Sprintf("kx-%d", time.Now().UnixNano())}
	// The real server keeps wall time, so the engine's clock starts there.
	r.c.Add(time.Since(r.c.Now()))
	r.clientNS = r.ns
	r.px = newProxy(t, base)
	r.restart()
	return r
}

// restart is a new copier process on the same database.
func (r *realRig) restart() {
	r.e = worktest.Open(r.t, r.st, r.c)
	r.cp = work.NewCopier(r.e, work.NewStateClient(r.px.URL, r.clientNS, r.key))
}

// drain steps until nothing is left, moving the clock past every backoff,
// and returns the errors seen on the way.
func (r *realRig) drain() []error {
	r.t.Helper()
	var errs []error
	for i := 0; i < 10000; i++ {
		more, err := r.cp.Step(ctx)
		if err != nil {
			errs = append(errs, err)
			r.c.Add(6 * time.Minute)
			continue
		}
		if !more {
			if s := r.e.Status(); s.Pending == 0 {
				return errs
			}
			r.c.Add(6 * time.Minute)
		}
	}
	r.t.Fatalf("never drained: %+v, errors %v", r.e.Status(), errs)
	return errs
}

// remote lists every live row of the rig's namespace from the server itself.
func (r *realRig) remote() map[string]work.StateRemote {
	r.t.Helper()
	cl := work.NewStateClient(r.base, r.ns, r.key)
	out := map[string]work.StateRemote{}
	for after := ""; ; {
		var (
			rows []work.StateRemote
			next string
			err  error
		)
		// A busy host may miss the server's 900 ms store budget (503): retry.
		for try := 0; try < 10; try++ {
			if rows, next, err = cl.List(ctx, "", after, 1000); err == nil {
				break
			}
			time.Sleep(500 * time.Millisecond)
		}
		if err != nil {
			r.t.Fatal(err)
		}
		for _, x := range rows {
			if _, dup := out[x.Key]; dup {
				r.t.Fatalf("%s listed twice", x.Key)
			}
			out[x.Key] = x
		}
		if next == "" {
			return out
		}
		after = next
	}
}

func sameJSON(a, b []byte) bool {
	var x, y any
	dx, dy := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	dx.UseNumber()
	dy.UseNumber()
	return dx.Decode(&x) == nil && dy.Decode(&y) == nil && reflect.DeepEqual(x, y)
}

// same fails unless the server has exactly KARMAX's live rows, row by row,
// with no row doubled; quarantined rows are allowed only under want.
func (r *realRig) same(quarantined ...string) {
	r.t.Helper()
	rows := r.remote()
	allowed := map[string]bool{}
	for _, k := range quarantined {
		allowed[k] = true
	}
	now := time.Now().UnixMilli()
	ids := map[string]string{}
	for k, x := range rows {
		var v struct {
			WriteID string `json:"write_id"`
		}
		_ = json.Unmarshal(x.Value, &v)
		if other, ok := ids[v.WriteID]; ok && v.WriteID != "" {
			r.t.Fatalf("write %s is at %s and %s", v.WriteID, k, other)
		}
		ids[v.WriteID] = k
	}
	seen := 0
	if err := r.st.WorkRead(func(t *store.WorkTx) error {
		ours, err := t.StateRows("", 100000)
		for _, o := range ours {
			got, ok := rows[o.Key]
			hidden := o.ExpiresAt > 0 && o.ExpiresAt <= now || o.PurgeAfter > 0 && o.PurgeAfter <= now
			switch {
			case o.Status == store.StateQuarantined:
				if !allowed[o.Key] {
					return fmt.Errorf("%s quarantined: %s", o.Key, o.Reason)
				}
				if ok {
					seen++
				}
				continue
			case allowed[o.Key]:
				return fmt.Errorf("%s should be quarantined, is %s", o.Key, o.Status)
			case hidden:
				if ok {
					return fmt.Errorf("%s is hidden here, live there", o.Key)
				}
				continue
			case !ok:
				return fmt.Errorf("%s is not in GitLoom (%s v%d)", o.Key, o.Status, o.Version)
			}
			seen++
			if o.Status != store.StateSent || got.Version != o.Version || !sameJSON(got.Value, []byte(o.Value)) {
				return fmt.Errorf("%s differs: %s v%d here, v%d there\n%s\n%s", o.Key, o.Status, o.Version, got.Version, o.Value, got.Value)
			}
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	if seen != len(rows) || seen == 0 {
		r.t.Fatalf("%d live rows here, %d there", seen, len(rows))
	}
}

// busy makes a change of every kind that is copied.
func (r *realRig) busy(n string) work.Item {
	r.t.Helper()
	must(r.e.SetMapping(ctx, work.OwnerKey("github.com", "some-org"), "alpha"))(r.t)
	it := attachOrCreate(r.t, r.e, prNotice("n"+n, "l1", "some-org/app", len(n)+1)).Item
	must(r.e.AddNote(ctx, work.Note{Item: it.ID, Text: "a note", ExpiresAt: r.c.Now().Add(48 * time.Hour).Unix()}))(r.t)
	must(r.e.Heartbeat(ctx, work.Beat{Session: "desk" + n, Kind: work.Operator, Directory: "/home/op/x"}))(r.t)
	return must(r.e.Claim(ctx, work.Claim{Item: it.ID, By: operator}))(r.t).Item
}

func TestRealFirstCopyAndUpdates(t *testing.T) {
	r := newRealRig(t)
	it := r.busy("1")
	r.drain()
	r.same()
	_, before, _ := r.px.counts()
	for i := range 20 {
		s := fmt.Sprint("step ", i)
		must(r.e.Update(ctx, it.ID, operator, work.Change{NextStep: &s}))(t)
	}
	r.drain()
	if _, after, _ := r.px.counts(); after-before != 1 {
		t.Fatalf("%d writes for one row", after-before)
	}
	r.same()
	must(r.e.Finish(ctx, work.Finish{Item: it.ID, By: operator, Outcome: "shipped"}))(t)
	must(r.e.StartFold(ctx, it.ID))(t)
	must(r.e.FinishFold(ctx, it.ID))(t)
	r.drain()
	r.same()
	_, before, _ = r.px.counts()
	r.drain()
	if _, after, _ := r.px.counts(); after != before {
		t.Fatal("sent again with nothing changed")
	}
}

// A row changed in GitLoom by someone else: an older copy is overwritten, a
// later one is taken.
func TestRealConflict(t *testing.T) {
	r := newRealRig(t)
	it := r.busy("1")
	r.drain()
	key := "alpha/item/" + it.ID
	cl := work.NewStateClient(r.base, r.ns, r.key)
	got := r.remote()[key]

	// An older copy written there: the copier's write meets a 409 and wins.
	var older map[string]any
	_ = json.Unmarshal(got.Value, &older)
	older["write_id"] = "0-older"
	b, _ := json.Marshal(older)
	if _, err := cl.Put(ctx, key, got.Version, work.StatePut{Boundary: "alpha", Value: b}); err != nil {
		t.Fatal(err)
	}
	s := "after the older copy"
	must(r.e.Update(ctx, it.ID, operator, work.Change{NextStep: &s}))(t)
	before, _, _ := r.px.counts()
	r.drain()
	if after, _, _ := r.px.counts(); after["PUT 409"]-before["PUT 409"] != 1 {
		t.Fatalf("no conflict met: %v", after)
	}
	r.same()

	// A later copy written there: the copier takes it.
	got = r.remote()[key]
	var later map[string]any
	_ = json.Unmarshal(got.Value, &later)
	later["rev"] = json.Number(fmt.Sprint(it.Rev + 100))
	later["write_id"] = "9999999999999-later"
	later["next_step"] = "from elsewhere"
	b, _ = json.Marshal(later)
	if _, err := cl.Put(ctx, key, got.Version, work.StatePut{Boundary: "alpha", Value: b}); err != nil {
		t.Fatal(err)
	}
	s = "mine, older"
	must(r.e.Update(ctx, it.ID, operator, work.Change{NextStep: &s}))(t)
	r.drain()
	r.same()
	if mine := must(r.e.Get(ctx, it.ID))(t); mine.NextStep != "from elsewhere" {
		t.Fatalf("kept %q", mine.NextStep)
	}
}

// Rows that expire are hidden there and not sent again.
func TestRealExpiry(t *testing.T) {
	r := newRealRig(t)
	it := r.busy("1")
	note := must(r.e.AddNote(ctx, work.Note{Item: it.ID, Text: "soon gone", ExpiresAt: time.Now().Add(20 * time.Second).Unix()}))(t)
	r.drain()
	if _, ok := r.remote()["alpha/note/"+note.ID]; !ok {
		t.Fatal("the note never arrived")
	}
	time.Sleep(21 * time.Second)
	r.c.Add(21 * time.Second)
	if _, ok := r.remote()["alpha/note/"+note.ID]; ok {
		t.Fatal("an expired note is listed")
	}
	_, before, _ := r.px.counts()
	r.restart() // compares first
	r.drain()
	var again []string // each start writes the install's own row, once
	r.px.set(func() {
		for _, k := range r.px.keys[before:] {
			if k != "shared/install/current" {
				again = append(again, k)
			}
		}
	})
	if len(again) > 0 {
		for k, x := range r.remote() {
			t.Logf("there: %s v%d expires %d purge %d", k, x.Version, x.ExpiresAt, x.PurgeAfter)
		}
		_ = r.st.WorkRead(func(tx *store.WorkTx) error {
			ours, _ := tx.StateRows("", 100)
			for _, o := range ours {
				t.Logf("here: %s v%d %s expires %d purge %d now %d", o.Key, o.Version, o.Status, o.ExpiresAt, o.PurgeAfter, r.c.Now().UnixMilli())
			}
			return nil
		})
		t.Fatalf("%d rows sent again after an expiry: %v", len(again), again)
	}
	r.same()
}

// The server stores a write and its answer is lost: no row is doubled, and
// none is sent as a conflict for good.
func TestRealLostAnswer(t *testing.T) {
	r := newRealRig(t)
	seen := map[string]bool{}
	var mu sync.Mutex
	r.px.set(func() {
		r.px.lose = func(key string) bool {
			mu.Lock()
			defer mu.Unlock()
			first := !seen[key]
			seen[key] = true
			return first
		}
	})
	r.busy("1")
	r.drain()
	r.same()
	for k, x := range r.remote() {
		if x.Version != 1 {
			t.Errorf("%s at v%d: written more than once", k, x.Version)
		}
	}
}

func TestRealOutage(t *testing.T) {
	r := newRealRig(t)
	r.busy("1")
	r.drain()
	r.px.set(func() { r.px.down = true })
	r.busy("2")
	for started := r.c.Now(); r.c.Now().Sub(started) < 3*time.Minute; r.c.Add(time.Second) {
		_, _ = r.cp.Step(ctx)
	}
	if s := r.e.Status(); s.Pending == 0 || s.StuckSince == 0 {
		t.Fatalf("%+v", s)
	}
	r.px.set(func() { r.px.down = false })
	r.drain()
	r.same()
}

// The copier stops after the server stored some writes and before it
// recorded them; a new copier on the same database finishes.
func TestRealCopierRestart(t *testing.T) {
	r := newRealRig(t)
	n := 0
	r.px.set(func() { r.px.lose = func(string) bool { n++; return n > 3 } })
	r.busy("1")
	_, _ = r.cp.Step(ctx)
	r.px.set(func() { r.px.lose = nil })
	r.restart()
	r.drain()
	r.same()
}

func TestRealServerKilled(t *testing.T) {
	r := newRealRig(t)
	cmd := os.Getenv("GITLOOM_STATE_RESTART")
	if cmd == "" {
		t.Skip("GITLOOM_STATE_RESTART not set")
	}
	for i := range 200 {
		newItem(t, r.e, fmt.Sprint("k", i))
	}
	done := make(chan error, 1)
	go func() {
		time.Sleep(300 * time.Millisecond)
		done <- exec.Command("sh", "-c", cmd).Run()
	}()
	errs := r.drain()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r.drain()
	r.same()
	t.Logf("errors during the kill: %d", len(errs))
}

// GitLoom lost its rows (a new or restored database): the copier sends
// everything again once it compares.
func TestRealRemoteLost(t *testing.T) {
	r := newRealRig(t)
	r.busy("1")
	r.drain()
	r.ns = fmt.Sprintf("kx-%d", time.Now().UnixNano()) // an empty GitLoom
	r.clientNS = r.ns
	r.restart()
	r.drain()
	r.same()
}

// A key confined to another namespace: every write is refused. That is a
// setting to fix, and no row should be set aside for good over it.
func TestRealWrongNamespace(t *testing.T) {
	// See TestCopierWrongNamespaceSetsNothingAside for the fake.
	r := newRealRig(t)
	scoped := os.Getenv("GITLOOM_STATE_SCOPED_KEY")
	if scoped == "" {
		t.Skip("GITLOOM_STATE_SCOPED_KEY not set")
	}
	r.key = scoped
	r.restart()
	r.busy("1")
	for range 20 {
		_, _ = r.cp.Step(ctx)
		r.c.Add(6 * time.Minute)
	}
	if s := r.e.Status(); s.Quarantined != 0 {
		t.Fatalf("a wrong namespace set %d rows aside for good: %v", s.Quarantined, s.Quarantine)
	}
}

// A bad token is an outage, not a refusal of the rows.
func TestRealBadToken(t *testing.T) {
	r := newRealRig(t)
	good := r.key
	r.key = "gl_live_bad_" + strings.Repeat("x", 30)
	r.restart()
	r.busy("1")
	for range 5 {
		_, _ = r.cp.Step(ctx)
		r.c.Add(6 * time.Minute)
	}
	if s := r.e.Status(); s.Quarantined != 0 || s.Pending == 0 {
		t.Fatalf("%+v", s)
	}
	r.key = good
	r.restart()
	r.drain()
	r.same()
}

// A row over 32 KB is set aside, and nothing else waits for it.
func TestRealOversizedRow(t *testing.T) {
	r := newRealRig(t)
	r.busy("1")
	big := `{"rev":1,"write_id":"1-big","text":"` + strings.Repeat("a", 40<<10) + `"}`
	if err := r.st.WorkTx(func(t *store.WorkTx) error {
		return t.PutState(store.StateRow{Key: "alpha/note/big", Boundary: "alpha", Rev: 1, Value: big, WriteID: "1-big",
			WrittenAt: r.c.Now().UnixMilli(), Status: store.StatePending})
	}); err != nil {
		t.Fatal(err)
	}
	r.drain()
	r.same("alpha/note/big")
}

// Volume: 5,000 items and 20,000 updates made during an outage, then the
// time, requests and bytes to catch up.
func TestRealVolume(t *testing.T) {
	if os.Getenv("GITLOOM_STATE_VOLUME") == "" {
		t.Skip("GITLOOM_STATE_VOLUME not set")
	}
	r := newRealRig(t)
	r.drain()
	r.px.set(func() { r.px.down = true })
	made := time.Now()
	items := make([]work.Item, 5000)
	for i := range items {
		items[i] = newItem(t, r.e, fmt.Sprint("v", i))
	}
	for i := range 20000 {
		s := fmt.Sprint("step ", i)
		must(r.e.Update(ctx, items[i%len(items)].ID, operator, work.Change{NextStep: &s}))(t)
	}
	t.Logf("made 5,000 items and 20,000 updates in %v", time.Since(made).Round(time.Millisecond))
	for range 5 { // an outage the copier noticed, over a minute long
		_, _ = r.cp.Step(ctx)
		r.c.Add(30 * time.Second)
	}
	r.px.set(func() { r.px.down = false })
	r.c.Add(6 * time.Minute)
	reqs0, puts0, bytes0 := r.px.counts()
	start := time.Now()
	r.drain()
	took := time.Since(start)
	reqs1, puts1, bytes1 := r.px.counts()
	delta := map[string]int{}
	for k, v := range reqs1 {
		if d := v - reqs0[k]; d != 0 {
			delta[k] = d
		}
	}
	rows := r.remote()
	var size int64
	for k, x := range rows {
		size += int64(len(k) + len(x.Value))
	}
	t.Logf("caught up in %v: requests %v, writes stored %d, bodies %d bytes; %d rows there, %d value+key bytes",
		took.Round(time.Millisecond), delta, puts1-puts0, bytes1-bytes0, len(rows), size)
	r.same()
	start = time.Now()
	r.restart() // a full comparison of 5,000 items' rows
	r.drain()
	t.Logf("a full comparison took %v", time.Since(start).Round(time.Millisecond))
}
