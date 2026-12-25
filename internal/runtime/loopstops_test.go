package runtime

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// Stops: a process of its own runs loops on a database, is killed with SIGKILL
// at a named step or a random moment, and another is started on what it left.
// A fake sender writes down every send and every step that finished. Whatever
// the stop, no message is lost and no finished step is done again.
//
// KARMAX_STOPS_OLD names a test binary of an older release, built with this
// file and its own stops_shim_test.go: every stop is then made twice, and the
// second restart is by that release. It loses a woken run whose loop is still
// busy without any stop, so there the answers come once the loop is free.
// Nor does it get a retry in the second it starts.
// KARMAX_STOPS is how many random stops to make, KARMAX_STOPS_SHARD=i/n which
// part of all the stops to run.

// stopSteps are the steps a run goes through, in order.
var stopSteps = []string{"owned", "begun", "sending", "sent", "step-done", "parked", "resolved", "ran",
	"failed", "closed", "recorded", "cleared", "released", "busy", "queued", "retry"}

// stopMessages: a plain one, one whose first run fails, and one that waits for
// an answer between its two sends.
var stopMessages = []string{"plain-1", "fail-1", "wait-1", "plain-2", "wait-2"}

type stopLog struct {
	path string
	mu   sync.Mutex
}

func (l *stopLog) add(words ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	f, err := os.OpenFile(l.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		panic(err)
	}
	defer f.Close()
	if _, err := f.WriteString(strings.Join(words, " ") + "\n"); err != nil {
		panic(err)
	}
}

func (l *stopLog) count(line string) int {
	raw, _ := os.ReadFile(l.path)
	n := 0
	for _, got := range strings.Split(string(raw), "\n") {
		if got == line {
			n++
		}
	}
	return n
}

// TestStopsChild is the process that is killed, or started after it.
func TestStopsChild(t *testing.T) {
	dir := os.Getenv("KARMAX_STOPS_DIR")
	if dir == "" {
		t.Skip("run by TestStops")
	}
	log := &stopLog{path: filepath.Join(dir, "log")}
	die := func() { _ = syscall.Kill(os.Getpid(), syscall.SIGKILL); select {} }
	at, nth := os.Getenv("KARMAX_STOPS_AT"), int64(1)
	if name, n, ok := strings.Cut(at, ":"); ok {
		v, _ := strconv.Atoi(n)
		at, nth = name, int64(v)
	}
	if ms, err := strconv.Atoi(os.Getenv("KARMAX_STOPS_AFTER")); err == nil {
		time.AfterFunc(time.Duration(ms)*time.Millisecond, die)
	}
	var seen atomic.Int64
	step := func(name string) {
		if name == at && seen.Add(1) == nth {
			die()
		}
	}
	setStopHook(step)

	db, err := store.New(filepath.Join(dir, "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"KARMAX_LOOPS_DIR", "KARMAX_RECIPES_DIR", "KARMAX_DATA_DIR"} {
		t.Setenv(v, t.TempDir())
	}
	rt := &KarmaxRuntime{store: db, log: zap.NewNop(), cfg: &config.KarmaxConfig{}, startedAt: time.Now(),
		memory: memory.NewFactory(t.TempDir(), db, zap.NewNop()), pending: newPendingTriggers(), loopDefaultAgent: "agent-1"}

	send := func(k loopkit.Kit, id, n string) error {
		_, err := k.Step("send-"+n, func() (string, error) {
			step("sending")
			log.add("send", id, n)
			step("sent")
			return "ok", nil
		})
		if err == nil {
			log.add("done", id, n)
			step("step-done")
		}
		return err
	}
	run := func(ctx context.Context, k loopkit.Kit) error {
		// A run on its own steps knows its message from the first of them.
		id, err := k.Step("id", func() (string, error) {
			id, _ := k.Trigger().Payload["event_id"].(string)
			return id, nil
		})
		if err != nil {
			return err
		}
		if err := send(k, id, "1"); err != nil {
			return err
		}
		if strings.HasPrefix(id, "wait-") {
			if _, err := k.(*loopKit).Await(ctx, "answer", loopkit.AwaitSpec{Event: "answered." + id}); err != nil {
				return err
			}
		}
		if err := send(k, id, "2"); err != nil {
			return err
		}
		if strings.HasPrefix(id, "fail-") && log.count("failed "+id) == 0 {
			log.add("failed", id)
			return errors.New("no luck")
		}
		log.add("ran", id)
		return nil
	}
	// One loop for all, or one for each message.
	each := os.Getenv("KARMAX_STOPS_EACH") != ""
	loopOf := func(id string) string {
		if each {
			return "loop-" + id
		}
		return "loop"
	}
	rt.loopkitLoops = map[string]loopkit.Loop{}
	for _, id := range stopMessages {
		rt.loopkitLoops[loopOf(id)] = loopkit.Loop{Name: loopOf(id), Run: run}
	}

	ctx := context.Background()
	rt.resumeInterruptedRuns()
	rt.replayLoopTriggers(ctx)
	for _, id := range stopMessages { // the bus delivers what was not acknowledged
		if log.count("acked "+id) > 0 {
			continue
		}
		trig := loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{"event_id": id, "chat_id": "chat-" + id}}
		if err := rt.deliverToLoops(ctx, []string{loopOf(id)}, trig); err != nil {
			t.Fatal(err)
		}
		log.add("acked", id)
	}
	quiet := false
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(3 * time.Millisecond) {
		waits := 0
		for _, id := range stopMessages {
			w, err := db.PendingWaiters("answered." + id)
			if err != nil {
				t.Fatal(err)
			}
			if len(w) > 0 {
				waits++
				if os.Getenv("KARMAX_STOPS_PATIENT") != "" && stopBusy(t, db, loopOf(id)) {
					continue
				}
				stopAnswer(rt, ctx, "answered."+id, map[string]any{"text": "yes"})
			}
		}
		due, err := db.DueLoopRetries(time.Now().Add(time.Hour)) // no waiting for the backoff
		if err != nil {
			t.Fatal(err)
		}
		if os.Getenv("KARMAX_STOPS_PATIENT") != "" && time.Since(rt.startedAt) < time.Second {
			continue // its replay and its retry at one moment are two runs to it; the backoff keeps them apart
		}
		for _, st := range due {
			if err := db.ClearLoopRetry(st.Loop); err != nil {
				t.Fatal(err)
			}
			step("retry")
			rt.retryLoopTriggers(ctx, rt.loopkitLoops[st.Loop])
		}
		open, err := db.OpenLoopTriggers("")
		if err != nil {
			t.Fatal(err)
		}
		if waits+len(due)+len(open) > 0 || stopBusy(t, db, "") {
			quiet = false
			continue
		}
		// A run may have parked between the look at the waits and the one at
		// the open messages. Nothing runs now, so a second look sees it.
		if quiet {
			return
		}
		quiet = true
	}
	t.Fatal("work was still open after 20 s")
}

// stopBusy reports a lease held on a loop, or on any.
func stopBusy(t *testing.T, db *store.Store, loop string) bool {
	t.Helper()
	states, err := db.LoopStates()
	if err != nil {
		t.Fatal(err)
	}
	for _, st := range states {
		if st.LeaseOwner != "" && (loop == "" || loop == st.Loop) {
			return true
		}
	}
	return false
}

// stopFaults is what the sender saw go wrong.
func stopFaults(t *testing.T, dir string) (lost, repeated []string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	done, ran := map[string]bool{}, map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		what, step, _ := strings.Cut(line, " ")
		switch what {
		case "send":
			// A woken run that lost its steps does not know its message.
			if done[step] || strings.HasPrefix(step, "resume:") {
				repeated = append(repeated, step)
			}
		case "done":
			done[step] = true
		case "ran":
			ran[step] = true
		}
	}
	for _, id := range stopMessages {
		if !ran[id] {
			lost = append(lost, id)
		}
	}
	return lost, repeated
}

func TestStops(t *testing.T) {
	if testing.Short() {
		t.Skip("starts many processes")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	type stop struct {
		at, after, next string
		each            bool
	}
	var stops []stop
	add := func(at, after string) {
		stops = append(stops, stop{at: at, after: after, next: self})
		if old := os.Getenv("KARMAX_STOPS_OLD"); old != "" {
			// The older release loses its place among several messages of one
			// loop whoever ran before it, so each has its own loop here.
			stops = append(stops, stop{at: at, after: after, next: old, each: true})
		}
	}
	times := 1
	if n, err := strconv.Atoi(os.Getenv("KARMAX_STOPS")); err == nil {
		times = 6
		for range n {
			add("", strconv.Itoa(rand.Intn(400)))
		}
	}
	for _, s := range stopSteps {
		for i := range times {
			add(fmt.Sprintf("%s:%d", s, i+1), "")
		}
	}
	i, n := 0, 1
	if shard := os.Getenv("KARMAX_STOPS_SHARD"); shard != "" {
		if _, err := fmt.Sscanf(shard, "%d/%d", &i, &n); err != nil || n < 1 {
			t.Fatalf("KARMAX_STOPS_SHARD=%q", shard)
		}
	}
	all := stops
	stops = nil
	for j, s := range all {
		if j/2%n == i {
			stops = append(stops, s)
		}
	}
	var killed, lostAll, repeatedAll atomic.Int64
	var reached sync.Map
	t.Run("all", func(t *testing.T) {
		slots := make(chan struct{}, 4)
		for i, s := range stops {
			t.Run(fmt.Sprintf("%s%s by %s %d", s.at, s.after, filepath.Base(s.next), i), func(t *testing.T) {
				t.Parallel()
				slots <- struct{}{}
				defer func() { <-slots }()
				dir := t.TempDir()
				child := func(bin string, env ...string) ([]byte, error) {
					c := exec.Command(bin, "-test.run", "^TestStopsChild$", "-test.timeout", "60s")
					c.Env = append(append(os.Environ(), "KARMAX_STOPS_DIR="+dir), env...)
					if s.each {
						c.Env = append(c.Env, "KARMAX_STOPS_EACH=1")
					}
					return c.CombinedOutput()
				}
				out, err := child(self, "KARMAX_STOPS_AT="+s.at, "KARMAX_STOPS_AFTER="+s.after)
				var exit *exec.ExitError
				if errors.As(err, &exit) && exit.Sys().(syscall.WaitStatus).Signal() == syscall.SIGKILL {
					killed.Add(1)
					name, _, _ := strings.Cut(s.at, ":")
					reached.Store(name, true)
				} else if err != nil {
					t.Fatalf("the first process: %v\n%s", err, out)
				}
				patient := ""
				if s.next != self {
					patient = "1"
				}
				if out, err := child(s.next, "KARMAX_STOPS_PATIENT="+patient); err != nil {
					t.Errorf("the process after the stop: %v\n%s", err, out)
				}
				lost, repeated := stopFaults(t, dir)
				lostAll.Add(int64(len(lost)))
				repeatedAll.Add(int64(len(repeated)))
				if len(lost)+len(repeated) > 0 {
					raw, _ := os.ReadFile(filepath.Join(dir, "log"))
					t.Errorf("restart by %s: lost %v, repeated %v\n%s", filepath.Base(s.next), lost, repeated, raw)
				}
			})
		}
	})
	t.Logf("%d histories, %d killed: %d messages lost, %d finished steps repeated",
		len(stops), killed.Load(), lostAll.Load(), repeatedAll.Load())
	for _, s := range stopSteps {
		if n > 1 {
			break // a shard has only some of them
		}
		if _, ok := reached.Load(s); !ok {
			t.Errorf("no process was stopped at %q", s)
		}
	}
}
