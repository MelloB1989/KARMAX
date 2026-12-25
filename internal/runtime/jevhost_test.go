package runtime

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/jevgate"
	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/work/worktest"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// jevRuntime is a runtime whose decision model is srv.
func jevRuntime(t *testing.T, h http.HandlerFunc) (*KarmaxRuntime, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	rt := workRuntime(t)
	rt.cfg.Reflex = reflex.Config{Enabled: true, APIKey: "not-a-key", BaseURL: srv.URL}
	if err := rt.openReflex(); err != nil {
		t.Fatal(err)
	}
	return rt, srv
}

func (rt *KarmaxRuntime) jevCalls(t *testing.T) map[string]int64 {
	t.Helper()
	st, err := rt.jev.Status(1)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]int64{}
	for _, s := range st.Spend {
		out[s.Use] = s.Calls
	}
	return out
}

// A brief failure costs a second request, not an unscreened event.
func TestABriefFailureStillScreensTheEvent(t *testing.T) {
	const answer = `{"model":"m","usage":{"input_tokens":50},"answers":{"disposition":{"type":"choice","choice":"drop","confidence":0.99,"probabilities":{"drop":0.99}},"floor":{"type":"noul","noul":0.01}}}`
	for _, first := range []int{500, 429, 529, 401, 402} {
		for _, use := range []string{"screening", "approvals", "routing", "capture"} {
			var n atomic.Int64
			rt, _ := jevRuntime(t, func(w http.ResponseWriter, _ *http.Request) {
				if n.Add(1) == 1 {
					w.WriteHeader(first)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, answer)
			})
			var ok bool
			switch use {
			case "screening":
				ok = !rt.reflex.Screen(t.Context(), bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"content": "hello"}), reflex.Hint{}).FailedOpen
			case "approvals":
				_, ok = (&operatorMirror{decide: rt.decide}).classifyFloor(t.Context(), builtin.MirrorEvent{Title: "send it", Action: "send"})
			default:
				_, err := rt.decide(jevgate.For(t.Context(), jevgate.Use(use), 0), "x", loopkit.Questions{"floor": loopkit.Noul("?").When("yes", "no")})
				ok = err == nil
			}
			again := first >= 429 && (use == "screening" || use == "approvals")
			want := int64(1)
			if again {
				want = 2
			}
			if ok != again || n.Load() != want || rt.jevCalls(t)[use] != want {
				t.Errorf("%d, %s: answered %v, %d requests, counted %v", first, use, ok, n.Load(), rt.jevCalls(t))
			}
		}
	}
}

// Three tries are all, and only within the time one try has today.
func TestRetriesEnd(t *testing.T) {
	var n atomic.Int64
	after := ""
	rt, _ := jevRuntime(t, func(w http.ResponseWriter, _ *http.Request) {
		n.Add(1)
		if after != "" {
			w.Header().Set("Retry-After", after)
		}
		w.WriteHeader(500)
	})
	screen := func() reflex.Verdict {
		return rt.reflex.Screen(t.Context(), bus.NewEvent(bus.EventCommsMessage, "a", nil), reflex.Hint{})
	}
	if v := screen(); !v.FailedOpen || n.Load() != 3 || v.Elapsed < 1000*time.Millisecond || v.Elapsed > 4*time.Second {
		t.Errorf("%d requests in %v", n.Load(), v.Elapsed)
	}
	after = "30"
	if v := screen(); n.Load() != 4 || v.Elapsed > time.Second {
		t.Errorf("a pause longer than the time left: %d requests in %v", n.Load(), v.Elapsed)
	}
	after = ""
	screen() // the third event in a row
	was := n.Load()
	screen()
	if was != 7 || n.Load() != was {
		t.Errorf("%d requests, then %d with the breaker open", was, n.Load())
	}
}

// What is counted is what is paid for: a failing call is one request, whoever
// makes it.
func TestEveryRequestIsCounted(t *testing.T) {
	for _, status := range []int{402, 401, 429, 500, 529} {
		var n atomic.Int64
		rt, _ := jevRuntime(t, func(w http.ResponseWriter, _ *http.Request) { n.Add(1); w.WriteHeader(status) })
		qs := loopkit.Questions{"item": loopkit.Choice("which", map[string]string{"new": "none", "A": "one"})}
		if _, err := rt.workDecider(zap.NewNop())(jevgate.For(t.Context(), jevgate.Routing, 0), map[string]any{"a": 1}, qs); err == nil {
			t.Fatal("no error")
		}
		if n.Load() != 1 || rt.jevCalls(t)["routing"] != 1 {
			t.Errorf("%d: %d requests, counted %v", status, n.Load(), rt.jevCalls(t))
		}
	}
}

func TestEveryUseIsCountedAsItself(t *testing.T) {
	rt, _ := jevRuntime(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"m","usage":{"input_tokens":50},"answers":{"floor":{"type":"noul","noul":0.01}}}`)
	})
	rt.reflex.Screen(t.Context(), bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"content": "hello"}), reflex.Hint{})
	qs := loopkit.Questions{"floor": loopkit.Noul("?").When("yes", "no")}
	if _, err := rt.decide(t.Context(), "x", qs); err != nil {
		t.Fatal(err)
	}
	(&operatorMirror{decide: rt.decide}).classifyFloor(t.Context(), builtin.MirrorEvent{Title: "send it", Action: "send"})
	if got := rt.jevCalls(t); got["screening"] != 1 || got["decisions"] != 1 || got["approvals"] != 1 {
		t.Errorf("%v", got)
	}
}

// A client made elsewhere would spend without being counted.
func TestOnlyReflexMakesAClientOfTheDecisionModel(t *testing.T) {
	makes := regexp.MustCompile(`\bjev\.(New|NewClient|Evaluate)\(`)
	for _, dir := range []string{"../../internal", "../../cmd", "../../pkg", "../../loops"} {
		err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				if os.IsNotExist(err) {
					return nil
				}
				return err
			}
			b, err := os.ReadFile(p)
			if err == nil && makes.Match(b) && filepath.ToSlash(filepath.Dir(p)) != "../../internal/reflex" {
				t.Errorf("%s makes a client of its own", p)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestNoSecretIsSentToTheDecisionModel(t *testing.T) {
	const secret = "ghp_AbCdEf0123456789AbCdEf0123456789abcd"
	bodies := make(chan string, 10)
	t.Setenv("KARMAX_WORK", "shadow")
	rt, _ := jevRuntime(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies <- string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"jev-1.14.0","answers":{"item":{"type":"choice","choice":"A","confidence":0.9},"A":{"type":"noul","noul":0.95}}}`)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt.startWork(ctx)
	eventually(t, "no place", func() bool { _, f, _ := rt.store.KVGet(workGroup, workPlace); return f })
	logChat(t, rt.store, "m1", "the lift is broken, token "+secret, time.Now())
	logChat(t, rt.store, "m2", "still broken, token "+secret, time.Now())
	eventually(t, "not placed", func() bool { i := itemsOf(t, rt.store); return len(i) > 0 && i[0].Count == 2 })
	if b := <-bodies; strings.Contains(b, secret) || !strings.Contains(b, "the lift is broken") {
		t.Errorf("the request: %s", b)
	}
}

func appended(t *testing.T, st *store.Store, id string) time.Duration {
	t.Helper()
	at := time.Now()
	if _, err := st.AppendLogEvent(store.LogEvent{ID: id, Workspace: store.DefaultWorkspace, Kind: "x", CreatedAt: at}); err != nil {
		t.Log(err) // the wait for the lock ran out
	}
	return time.Since(at)
}

func TestAHangingModelDelaysNobody(t *testing.T) {
	stop := make(chan struct{})
	defer close(stop)
	t.Setenv("KARMAX_WORK", "shadow")
	rt, _ := jevRuntime(t, func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt.startWork(ctx)
	eventually(t, "no place", func() bool { _, f, _ := rt.store.KVGet(workGroup, workPlace); return f })
	for i := range 4 {
		logChat(t, rt.store, fmt.Sprintf("m%d", i), "the lift is broken", time.Now())
	}
	var worst time.Duration
	for i := range 40 {
		worst = max(worst, appended(t, rt.store, fmt.Sprintf("live%d", i)))
		time.Sleep(100 * time.Millisecond)
	}
	if worst > time.Second {
		t.Errorf("a live append took %v", worst)
	}
}

// While another process holds the database, a live write waits as long as it
// did without the record of work, and not once more for the reader's.
func TestALockedDatabaseDelaysNobodyFurther(t *testing.T) {
	t.Setenv("KARMAX_WORK", "shadow")
	path := filepath.Join(t.TempDir(), "k.db")
	rt := workRuntime(t)
	rt.store = worktest.Store(t, path)
	plain := worktest.Store(t, path) // of a KARMAX without the record
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt.startWork(ctx)
	eventually(t, "no place", func() bool { _, f, _ := rt.store.KVGet(workGroup, workPlace); return f })
	logChat(t, rt.store, "m1", "the lift is broken", time.Now())
	other, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	c, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3700 * time.Millisecond) // past the reader's tries, into its cursor write
	for i := range 3 {
		without := make(chan time.Duration)
		go func() { without <- appended(t, plain, fmt.Sprintf("plain%d", i)) }()
		with := appended(t, rt.store, fmt.Sprintf("live%d", i))
		if w := <-without; with > w+time.Second {
			t.Errorf("a live append took %v, and %v without the record", with, w)
		}
		time.Sleep(700 * time.Millisecond)
	}
	if _, err := c.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
}

func TestAnOutageIsToldInTheApp(t *testing.T) {
	for reason, selfcheck := range map[string]string{jevgate.NoAnswers: "1", jevgate.BadKey: "1", jevgate.NoCredits: ""} {
		rt := workRuntime(t)
		rt.loopDefaultAgent = "agent"
		if selfcheck != "" {
			t.Setenv("KARMAX_SELFCHECK", selfcheck)
		}
		if err := rt.tellOutage(t.Context(), jevgate.Outage{Since: time.Now(), Reason: reason}); err != nil {
			t.Fatal(err)
		}
		notes, err := rt.store.ListNotifications(10)
		if err != nil || len(notes) != 1 || !strings.Contains(notes[0].Body, reason) {
			t.Errorf("%s: %+v %v", reason, notes, err)
		}
	}
}

// A caller whose own time ran out waited for the model in vain; one that went
// away did not.
func TestAnAnswerThatDoesNotComeInTimeIsAFailure(t *testing.T) {
	stop := make(chan struct{})
	defer close(stop)
	rt, _ := jevRuntime(t, func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	})
	ask := func(ctx context.Context, cancel context.CancelFunc) {
		defer cancel()
		_, _ = rt.decide(jevgate.For(ctx, jevgate.Routing, 0), "x", loopkit.Questions{"q": loopkit.Noul("?").When("yes", "no")})
	}
	for range 5 {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(50*time.Millisecond, cancel)
		ask(ctx, cancel)
	}
	if !rt.jev.Open() {
		t.Fatal("callers that went away count as an outage")
	}
	for range 3 {
		ask(context.WithTimeout(t.Context(), 50*time.Millisecond))
	}
	if rt.jev.Open() {
		t.Error("three questions in a row ran out of time, and it is asked on")
	}
}

// A typing mistake must not keep KARMAX down, nor lift the limit it was meant to be.
func TestALimitThatCannotBeReadIsASafeOneAndSaid(t *testing.T) {
	t.Setenv("KARMAX_JEV_DAILY", "5k")
	rt := workRuntime(t)
	rt.loopDefaultAgent = "agent"
	logged, seen := observer.New(zap.ErrorLevel)
	rt.log = zap.New(logged)
	rt.cfg.Reflex = reflex.Config{Enabled: true, APIKey: "not-a-key", BaseURL: "http://127.0.0.1:1"}
	if err := rt.openReflex(); err != nil {
		t.Fatal(err)
	}
	st, err := rt.jev.Status(1)
	if want, _ := jevgate.LimitsFromEnv(); err != nil || st.Limits != want || want != (jevgate.Limits{}) { // switches-same: unread is no limit
		t.Errorf("%+v %v", st.Limits, err)
	}
	if seen.FilterMessageSnippet("KARMAX_JEV_DAILY").Len() != 1 {
		t.Error("the log does not say so")
	}
	rt.sayJevLimit()
	if there, _ := rt.store.NotifiedRecently("agent", "alert", jevLimitTitle, time.Hour); !there {
		t.Error("the operator is not told")
	}
}

// The model is given its whole time however long the count had to wait, and a
// count that could not be kept says nothing about the model.
func TestALockedDatabaseIsNoFailureOfTheModel(t *testing.T) {
	t.Setenv("KARMAX_JEV_DAILY", "1000") // so that a call is counted first
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"model":"m","usage":{"input_tokens":50},"answers":{"disposition":{"type":"choice","choice":"drop","confidence":0.99,"probabilities":{"drop":0.99}},"floor":{"type":"noul","noul":0.01}}}`))
	}))
	defer srv.Close()
	path := filepath.Join(t.TempDir(), "k.db")
	rt := workRuntime(t)
	rt.store = worktest.Store(t, path)
	rt.cfg.Reflex = reflex.Config{Enabled: true, APIKey: "not-a-key", BaseURL: srv.URL, Timeout: 700 * time.Millisecond}
	if err := rt.openReflex(); err != nil {
		t.Fatal(err)
	}
	other, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	c, err := other.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	do := func(q string) {
		if _, err := c.ExecContext(context.Background(), q); err != nil {
			t.Error(err)
		}
	}
	screen := func() reflex.Verdict {
		return rt.reflex.Screen(t.Context(), bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"content": "hello"}), reflex.Hint{})
	}
	do("BEGIN IMMEDIATE")
	for range 3 {
		if v := screen(); v.FailedOpen {
			t.Errorf("the model answers and was not heard: %s", v.Reason)
		}
	}
	if !rt.jev.Open() {
		t.Error("the model is paused for what the database did")
	}
	do("ROLLBACK")
}
