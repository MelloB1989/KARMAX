package selfcare

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// What would make a checker that is switched on a nuisance: an alert for each
// symptom, faults nobody can close, and blame for what is nobody's fault.

func TestOneCauseIsOneAlertAndOneAllClear(t *testing.T) {
	r := newRig(t)
	loop := func(i int) string { return fmt.Sprintf("recipe:loop-%c", 'a'+i) }
	for i := 0; i < 10; i++ {
		r.fail(KindRun, loop(i), "model: 402 Payment Required: no credits")
	}
	r.step()
	if len(r.told) != 1 || !strings.Contains(r.told[0], "loop-a") || !strings.Contains(r.told[0], "9 more") {
		t.Fatalf("one unpaid bill, told %d times: %q", len(r.told), r.told)
	}
	// An eleventh meets the same cause later.
	r.fail(KindRun, loop(10), "model: 402 Payment Required: no credits")
	r.step()
	r.restart()
	r.step()
	if len(r.told) != 1 {
		t.Fatalf("told again: %q", r.told)
	}
	r.clock.Add(26 * time.Hour)
	for i := 0; i < 10; i++ {
		r.works(KindRun, loop(i), 4)
	}
	r.step()
	if len(r.over) != 0 {
		t.Fatal("all clear while one of them still fails")
	}
	r.works(KindRun, loop(10), 4)
	r.step()
	r.restart()
	r.step()
	if len(r.over) != 1 || len(r.told) != 1 {
		t.Errorf("over %+v, told %q", r.over, r.told)
	}
	// Back again, it is news again.
	r.fail(KindRun, loop(0), "model: 402 Payment Required: no credits")
	r.step()
	if len(r.told) != 2 {
		t.Errorf("told %q", r.told)
	}
}

// The service says it one way and every loop that uses it another.
func TestLoopsThatUseAnUnpaidServiceJoinItsAlert(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 5; i++ {
		r.fail(KindRun, fmt.Sprintf("recipe:loop-%c", 'a'+i), fmt.Sprintf("step %c: jev: 402 no credits", 'a'+i))
	}
	r.fail(KindCall, "decision model", "402 insufficient_credits")
	r.step()
	if len(r.told) != 1 || !strings.Contains(r.told[0], "decision model") {
		t.Errorf("told %q", r.told)
	}
}

func TestAnAllClearThatCannotBeSentIsSentLater(t *testing.T) {
	r := newRig(t)
	r.fail(KindCall, "decision model", "jev: 402 no credits")
	r.step()
	tell, broken := r.o.Tell, true
	r.o.Tell = func(ctx context.Context, n Notice) error {
		if broken {
			return errors.New("no channel")
		}
		return tell(ctx, n)
	}
	r.restart()
	r.clock.Add(26 * time.Hour)
	r.works(KindCall, "decision model", 4)
	r.step()
	r.want(work.Done)
	broken = false
	r.step()
	r.step()
	if len(r.over) != 1 {
		t.Errorf("%d all-clears", len(r.over))
	}
}

func TestOnlyAFaultJudgedToLoseWorkNowIsCritical(t *testing.T) {
	for urgency, want := range map[float64]bool{3: true, 2: false} {
		var got []Notice
		r := newRig(t, func(o *Options) {
			o.Tell = func(_ context.Context, n Notice) error { got = append(got, n); return nil }
			o.Decide = decides(decision(0.95, whoseOperator, urgency))
		})
		r.fail(KindLog, "internal/bus/bus.go", "signed out")
		r.step()
		if len(got) != 1 || got[0].Critical != want {
			t.Errorf("urgency %v: %+v", urgency, got)
		}
	}
	// The rule alone never wakes anybody up.
	var got []Notice
	r := newRig(t, func(o *Options) {
		o.Tell = func(_ context.Context, n Notice) error { got = append(got, n); return nil }
	})
	r.fail(KindCall, "decision model", "jev: 402 no credits")
	r.step()
	if len(got) != 1 || got[0].Critical {
		t.Errorf("told %+v", got)
	}
}

func TestAQuotaWindowIsNotAFault(t *testing.T) {
	r := newRig(t)
	msg := "claude-code: " + harness.ErrBreakerOpen{Reason: "five_hour window at 97% of its limit"}.Error()
	for i := 0; i < 12; i++ {
		r.fail(KindRun, fmt.Sprintf("loop-%c", 'a'+i), msg)
		r.fail(KindTurn, "turn:main", msg)
	}
	for i := 0; i < 6; i++ {
		r.step()
	}
	if n := len(r.items()); n != 0 {
		t.Errorf("one quota window: %d items, %d wakes, %d alerts", n, len(r.woken), len(r.told))
	}
}

func TestAQuotaWindowDoesNotUndoAnEdit(t *testing.T) {
	s := newShelf(t)
	s.write(recipe("one"))
	s.write(recipe("the operator's edit"))
	msg := harness.ErrBreakerOpen{Reason: "five_hour window at 97%"}.Error()
	for i := 0; i < 25; i++ { // deferred every quarter of an hour
		s.runWith("recipe:brief", "failed", msg)
	}
	s.trials()
	s.want(recipe("the operator's edit"), "deferred for quota, not failed")
	// It is still on trial.
	s.run("recipe:brief", "failed")
	s.trials()
	s.want(recipe("one"), "and then it did fail")
}

// Changes that say nothing of the fault are other people's work.
func TestShipsThatDoNotNameTheItemAreNoAttempts(t *testing.T) {
	var ships []Change
	r := newRig(t, func(o *Options) { o.Changes = func() ([]Change, error) { return ships, nil } })
	for i := 0; i < 4; i++ {
		r.fail(KindLog, "internal/runtime/runtime.go", "a source was slow")
		r.fail(KindLog, "internal/runtime/runtime.go", "a card was late")
		r.step()
		r.clock.Add(2 * time.Hour)
		ships = append(ships, Change{ID: fmt.Sprint("ship-", i), At: r.clock.Now().UnixMilli(), Kind: "code", Files: []string{"internal/runtime/runtime.go"}})
		r.clock.Add(time.Hour)
	}
	if len(r.told) != 0 {
		t.Errorf("nobody tried to fix it, yet %d alerts: %q", len(r.told), r.told)
	}
}

// A recipe names the item it is changed for in a comment.
func TestARecipeEditNamesItsItem(t *testing.T) {
	const item, other = "w_01JFZZZZZZZZZZZZZZZZZZZZZZ", "w_01JFAAAAAAAAAAAAAAAAAAAAAA"
	s := newShelf(t)
	s.write(recipe("one"))
	s.write("# for " + item + "\n" + recipe("two"))
	s.write("# for " + item + "\n" + recipe("three"))
	s.write("# for " + item + "\n# and " + other + "\n" + recipe("three"))
	changes, err := loadRows[Change](s.st, "change")
	if err != nil || len(changes) != 3 {
		t.Fatalf("changes %+v, %v", changes, err)
	}
	named := map[string]int{}
	for _, c := range changes {
		named[c.Item]++
	}
	if named[item] != 1 || named[""] != 1 || named[other] != 1 {
		t.Errorf("named %v", named)
	}
}

func TestALoopThatNoLongerRunsClosesItsFaults(t *testing.T) {
	runs := true
	r := newRig(t, func(o *Options) { o.Runs = func(path string) bool { return path != "recipe:gone" || runs } })
	r.fail(KindRun, "recipe:gone", "no such source")
	r.fail(KindRun, "recipe:gone", "402 payment required")
	r.fail(KindRun, "recipe:stays", "no such source")
	r.step()
	runs = false
	r.step()
	if n := r.live(); n != 3 {
		t.Fatalf("%d open: closed at once, though a file can be moved", n)
	}
	r.clock.Add(25 * time.Hour)
	r.step()
	if n := r.live(); n != 1 {
		t.Errorf("%d open after a day", n)
	}
	if len(r.over) != 1 {
		t.Errorf("told of %d, and %d all-clears", len(r.told), len(r.over))
	}
	// It is put back, and is no better.
	runs = true
	r.fail(KindRun, "recipe:gone", "no such source")
	r.step()
	if n := r.live(); n != 2 {
		t.Errorf("%d open after it came back", n)
	}
}

func decides(d *loopkit.Decision) func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) {
	return func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) { return d, nil }
}

func (r *rig) live() (n int) {
	for _, it := range r.items() {
		if it.Status.Live() {
			n++
		}
	}
	return n
}

// Built from an archive, or with changes nobody committed: nothing can say
// whether the message is still there. Two weeks of it working can.
func TestANewBuildWithoutItsSourceStillCloses(t *testing.T) {
	r := newRig(t)
	r.fail(KindLog, "internal/bus/bus.go", "queue closed")
	r.step()
	r.o.Build = "build-2"
	r.restart()
	r.works(KindLog, "internal/bus/bus.go", 5)
	r.clock.Add(3 * day)
	r.step()
	r.want(work.Open)
	r.clock.Add(12 * day)
	r.step()
	r.want(work.Done)
}

func TestAProbeCanAnswerForADirectory(t *testing.T) {
	asked := 0
	r := newRig(t, func(o *Options) {
		o.Code = func(string) ([]byte, error) { return []byte("package bus"), nil }
		o.Probes = map[string]Probe{"internal/bus/": func(context.Context) error { asked++; return nil }}
	})
	r.fail(KindLog, "internal/bus/bus.go", "queue closed")
	r.step()
	r.o.Build = "build-2"
	r.restart()
	r.clock.Add(25 * time.Hour)
	for i := 0; i < 4; i++ {
		r.step()
	}
	r.want(work.Done)
	if asked != needSuccesses {
		t.Errorf("asked %d times", asked)
	}
}

// dismiss is the operator's word that a fault may be left, whichever way the
// record takes it: its own dismissal where it has one, else they take the item
// and drop it.
func (r *rig) dismiss(id string) {
	r.t.Helper()
	var err error
	if d, ok := any(r.w).(interface {
		Dismiss(ctx context.Context, item, reason string) (work.Item, error)
	}); ok {
		_, err = d.Dismiss(context.Background(), id, "I know")
	} else {
		me := work.Actor{Kind: work.Operator}
		if _, err = r.w.Claim(context.Background(), work.Claim{Item: id, By: me}); err == nil {
			_, err = r.w.Drop(context.Background(), id, me, "I know")
		}
	}
	if err != nil {
		r.t.Fatal(err)
	}
}

func TestADismissedFaultIsBackAfterAWeekAndNotBefore(t *testing.T) {
	r := newRig(t)
	r.fail(KindRun, "recipe:brief", "402 payment required")
	r.step()
	id := r.one().ID
	r.dismiss(id)
	r.step()
	for i := 0; i < 6; i++ {
		r.clock.Add(day)
		r.fail(KindRun, "recipe:brief", "402 payment required")
		r.step()
		r.restart()
		r.want(work.Dropped)
	}
	if len(r.told) != 1 || len(r.over) != 0 || len(r.woken) != 0 {
		t.Errorf("told %d, over %d, woken %d", len(r.told), len(r.over), len(r.woken))
	}
	r.clock.Add(day)
	r.fail(KindRun, "recipe:brief", "402 payment required")
	r.step()
	r.step()
	if it := r.one(); !it.Status.Live() || it.ID != id || len(r.told) != 2 {
		t.Errorf("item %s, was %s, is %s; told %d times", it.ID, id, it.Status, len(r.told))
	}
}

// A dismissed fault nobody sees again brings no news, not even that it is over.
func TestADismissedFaultThatEndsIsNotToldOf(t *testing.T) {
	r := newRig(t)
	r.fail(KindRun, "recipe:brief", "402 payment required")
	r.step()
	r.dismiss(r.one().ID)
	for i := 0; i < 20; i++ {
		r.clock.Add(day)
		r.works(KindRun, "recipe:brief", 1)
		r.step()
	}
	r.want(work.Dropped)
	if len(r.told) != 1 || len(r.over) != 0 {
		t.Errorf("told %d, over %d", len(r.told), len(r.over))
	}
}

func TestADismissedFaultThatGetsWorseIsBackAtOnce(t *testing.T) {
	r := newRig(t)
	fails := func(status int) {
		r.clock.Add(2 * time.Hour)
		r.fail(KindRun, "recipe:brief", fmt.Sprintf("the service answered with status %d", status))
		r.step()
	}
	for i := 0; i < 4; i++ {
		fails(500)
	}
	id := r.one().ID
	r.dismiss(id)
	fails(500)
	fails(503)
	r.want(work.Dropped)
	fails(402) // the same message, but now somebody has to pay
	if it := r.one(); !it.Status.Live() || it.ID != id || it.Severity != "high" || len(r.told) != 1 {
		t.Errorf("%s, was %s, severity %s, told %d times", it.ID, id, it.Severity, len(r.told))
	}
}

func TestAWakeIsAboutOneFault(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 5; i++ {
		r.fail(KindLog, fmt.Sprintf("internal/x/%c.go", 'a'+i), fmt.Sprintf("it broke in way %c", 'a'+i))
	}
	r.step()
	if len(r.woken) != 1 || len(r.woken[0]) != 1 {
		t.Fatalf("woken %+v", r.woken)
	}
	for i := 0; i < 8; i++ {
		r.step()
	}
	seen := map[string]bool{}
	for _, w := range r.woken {
		seen[w[0].ID] = true
	}
	if len(r.woken) != 5 || len(seen) != 5 {
		t.Errorf("%d wakes for %d of 5 faults", len(r.woken), len(seen))
	}
}

// Nobody took it: it is asked again, but less and less often.
func TestAFaultNobodyTakesIsNotForgotten(t *testing.T) {
	r := newRig(t)
	for d := 0; d < 30; d++ {
		for i := 0; i < 5; i++ {
			r.fail(KindLog, fmt.Sprintf("internal/x/%c.go", 'a'+i), "it broke")
		}
		for i := 0; i < 10; i++ {
			r.step()
		}
		r.clock.Add(day - 100*time.Minute)
	}
	each := map[string]int{}
	for _, w := range r.woken {
		each[w[0].ID]++
	}
	if len(each) != 5 {
		t.Errorf("only %d of 5 were ever given to anyone", len(each))
	}
	for id, n := range each {
		if n < 2 || n > 8 {
			t.Errorf("%s: %d wakes in 30 days", id, n)
		}
	}
}

func TestFaultsOfOneCauseDoNotEachWakeASession(t *testing.T) {
	r := newRig(t)
	for i := 0; i < 10; i++ {
		r.fail(KindRun, fmt.Sprintf("recipe:loop-%c", 'a'+i), "the source moved")
	}
	for i := 0; i < 12; i++ {
		r.step()
	}
	if len(r.woken) != 1 || len(r.woken[0]) != 10 {
		t.Errorf("%d wakes", len(r.woken))
	}
}

func TestWhatIsNoLongerNeededIsForgotten(t *testing.T) {
	r := newRig(t)
	r.fail(KindCall, "decision model", "jev: 402 no credits")
	r.step()
	r.change("a.go")
	r.clock.Add(26 * time.Hour)
	r.works(KindCall, "decision model", 4)
	r.step()
	r.want(work.Done)
	r.clock.Add(100 * day)
	r.step()
	for _, kind := range []string{"fault", "change", "alert"} {
		if rows, err := r.st.SelfcareRows(kind); err != nil || len(rows) != 0 {
			t.Errorf("%s: %d rows, %v", kind, len(rows), err)
		}
	}
}
