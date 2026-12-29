package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agent"
	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/observe"
	"github.com/MelloB1989/karmax/fleet/internal/quotaprobe"
	"github.com/MelloB1989/karmax/fleet/internal/reconcile"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// answers is a reader that gives the next answer at each read; nil, and any after the last, is a good one.
type answers struct {
	mu   sync.Mutex
	errs []error
}

func (a *answers) Read(context.Context, string) (quotaprobe.Reading, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	var err error
	if len(a.errs) > 0 {
		err, a.errs = a.errs[0], a.errs[1:]
	}
	return quotaprobe.Reading{FiveHour: 5, SevenDay: 6}, err
}

var (
	loginDenied  = fmt.Errorf("%w (HTTP 401)", quotaprobe.ErrDenied)
	loginRefused = fmt.Errorf(`relay to x: not delivered: %w: API Error: 401 {"type":"error","error":{"type":"authentication_error"}}`, agent.ErrSignedOut)
)

// probes makes agent-01's account answer so, a minute apart from t0 on.
func probes(f *Fleet, errs ...error) {
	w := f.worker("agent-01")
	r := &answers{}
	if f.qprobe == nil {
		f.ProbeQuota(r, map[string]func() string{w.Account: func() string { return "tok" }}, time.Minute)
	} else {
		f.qprobe.read = r
	}
	for i, err := range errs {
		r.mu.Lock()
		r.errs = []error{err}
		r.mu.Unlock()
		f.probeAll(context.Background(), t0.Add(time.Duration(i)*time.Minute))
	}
}

func alertsOf(f *Fleet) []string {
	o := f.notify.(*outbox)
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.alerts)
}

func signedRow(t *testing.T, f *Fleet, name string) Row {
	t.Helper()
	for _, r := range f.Status(t0) {
		if r.Agent == name {
			return r
		}
	}
	t.Fatalf("no row of %s", name)
	return Row{}
}

func TestTwoRefusedProbesInARowHoldTheAccountUntilAGoodOne(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	if err := f.db.AddQuota(ledger.Quota{Account: f.worker("agent-01").Account, At: t0.Add(-24 * time.Hour), SevenDay: 3}); err != nil {
		t.Fatal(err)
	}
	down := errors.New("no rate limits in the answer (HTTP 503)")
	probes(f, loginDenied, down, loginDenied, loginDenied, errors.New("unreachable"), loginDenied, loginDenied, down)
	if r := signedRow(t, f, "agent-01"); !r.SignedOut.IsZero() || len(alertsOf(f)) != 0 {
		t.Fatalf("held without two refusals in a row: %+v, told %q", r, alertsOf(f))
	}
	probes(f, loginDenied, loginDenied, loginDenied, loginDenied, down)
	r := signedRow(t, f, "agent-01")
	if want := t0.Add(2 * time.Minute); !r.SignedOut.Equal(want) || !strings.Contains(strings.Join(r.Hold().Why, ""), "signed out, needs a login (since ") {
		t.Fatalf("row %+v, hold %+v", r, r.Hold())
	}
	if a := alertsOf(f); len(a) != 1 || !strings.Contains(a[0], "agent-01") {
		t.Fatalf("told %q, want once", a)
	}
	for range 3 {
		if p := f.Pick("", t0); p.Agent == "agent-01" || p.Agent == "" {
			t.Fatalf("picked %q", p.Agent)
		}
	}
	if _, err := f.Run(context.Background(), RunRequest{Brief: "x", Agent: "agent-01"}, t0); !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "signed out, needs a login") {
		t.Errorf("run --agent: %v", err)
	}
	f.recordQuota(t0.Add(3 * time.Minute))
	qs, err := f.Quota()
	if q := qs[r.Account]; err != nil || q.SignedOut.IsZero() || !q.At.Equal(t0.Add(-24*time.Hour)) {
		t.Errorf("quota %+v, %v: want the old sample, dated then", q, err)
	}
	for _, a := range f.accounts(t0) {
		if (a.Name == r.Account) == a.SignedOut.IsZero() {
			t.Errorf("account %+v", a)
		}
	}

	probes(f, nil, nil)
	if r := signedRow(t, f, "agent-01"); !r.SignedOut.IsZero() || f.ineligible(r) != "" {
		t.Errorf("still held: %+v", r)
	}
	if a := alertsOf(f); len(a) != 2 || !strings.Contains(a[1], "works again") {
		t.Errorf("told %q, want its end once", a)
	}
}

// asked is a box whose container's login is answered by the API with say.
type asked struct {
	*box
	mu   sync.Mutex
	say  string
	n    int
	hash string
}

const (
	sayRefused = `{"type":"error","error":{"type":"authentication_error"}}` + "\n401"
	sayGood    = `{"type":"message"}` + "\n200"
	sayProxy   = "<html>blocked by proxy</html>\n403"
)

func (a *asked) Rsh(_ context.Context, argv []string, _ io.Reader, w io.Writer) (target.Result, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if argv[2] != askScript {
		_, err := io.WriteString(w, a.hash+"  -\n")
		return target.Result{}, err
	}
	a.n++
	_, err := io.WriteString(w, a.say)
	return target.Result{}, err
}

func (a *asked) answer(say string) { a.mu.Lock(); a.say = say; a.mu.Unlock() }
func (a *asked) tries() int        { a.mu.Lock(); defer a.mu.Unlock(); return a.n }

// asking puts agent-01's container behind an asked box.
func asking(f *Fleet, boxes map[string]*box, say string) *asked {
	a, inner := &asked{box: boxes["agent-01"], say: say, hash: "aa"}, f.box
	f.box = func(n string) Box {
		if n == "agent-01" {
			return a
		}
		return inner(n)
	}
	return a
}

// tries is a tick's look at the logins, waited for.
func tries(f *Fleet, at time.Time) {
	f.checkLogins(at)
	f.loginWG.Wait()
}

// A session's authentication error is no refusal by itself: the login is
// tried in the container, and only the API's own word, twice, holds it.
func TestASessionsAuthErrorHoldsOnlyWhenTheAPISaysSoTwice(t *testing.T) {
	t.Parallel()
	for say, want := range map[string]bool{sayRefused: true, sayGood: false, sayProxy: false} {
		f, boxes, _ := newSlots(t)
		asking(f, boxes, say)
		boxes["agent-01"].obs.Events = []observe.Event{{T: t0.Unix(), Event: "StopFailure", Session: "s-agent-01", Raw: json.RawMessage(`{"error_type":"authentication_failed"}`)}}
		f.tickOne(context.Background(), "agent-01", t0)
		boxes["agent-01"].obs.Events = nil
		tries(f, t0.Add(30*time.Second))
		if r := signedRow(t, f, "agent-01"); !r.SignedOut.IsZero() || r.State == string(reconcile.Disabled) {
			t.Fatalf("%s: held at one refusal: %+v", say, r)
		}
		tries(f, t0.Add(3*time.Minute))
		for _, n := range []string{"agent-01", "agent-01:2"} {
			if r := signedRow(t, f, n); r.SignedOut.IsZero() == want {
				t.Errorf("%s: %s: %+v", say, n, r)
			}
		}
		if r := signedRow(t, f, "agent-02"); !r.SignedOut.IsZero() {
			t.Errorf("another account's agent is held: %+v", r)
		}
		if n := len(alertsOf(f)); n != map[bool]int{true: 1}[want] {
			t.Errorf("%s: told %q", say, alertsOf(f))
		}
		if !want {
			continue
		}
		boxes["agent-01"].obs.Events = []observe.Event{{T: t0.Add(4 * time.Minute).Unix(), Event: "Stop", Session: "s-agent-01"}}
		f.tickOne(context.Background(), "agent-01", t0.Add(4*time.Minute))
		if r := signedRow(t, f, "agent-01"); !r.SignedOut.IsZero() {
			t.Errorf("not let go after a good turn: %+v", r)
		}
	}
}

// One 401 at one relay, then a healthy day: never held (review, TestZOneRelay401ThenHealthy).
func TestOneRefusedRelayHoldsNobody(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	a, ctx := asking(f, boxes, sayGood), context.Background()
	f.relayLogin(ctx, "agent-01", loginRefused, t0)
	for i := range 288 {
		if r := signedRow(t, f, "agent-01"); !r.SignedOut.IsZero() {
			t.Fatalf("held at look %d: %+v", i, r)
		}
		tries(f, t0.Add(time.Duration(i)*5*time.Minute))
	}
	if n := a.tries(); n != 1 || len(alertsOf(f)) != 0 {
		t.Errorf("%d tries, told %q", n, alertsOf(f))
	}
}

// Two refusals minutes apart hold; the login is then tried every 5 minutes,
// also after a restart, and the hold ends when it works.
func TestAHoldEndsAtTheFirstTryThatWorks(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	a, ctx := asking(f, boxes, sayRefused), context.Background()
	f.relayLogin(ctx, "agent-01", loginRefused, t0)
	f.relayLogin(ctx, "agent-01", loginRefused, t0.Add(10*time.Second))
	if r := signedRow(t, f, "agent-01"); !r.SignedOut.IsZero() {
		t.Fatalf("held by two refusals in 10 seconds: %+v", r)
	}
	f.relayLogin(ctx, "agent-01", loginRefused, t0.Add(3*time.Minute))
	if r := signedRow(t, f, "agent-01"); r.SignedOut.IsZero() {
		t.Fatal("not held by two refusals 3 minutes apart")
	}
	for i := range 61 { // half an hour, a tick each 30s
		tries(f, t0.Add(4*time.Minute+time.Duration(i)*30*time.Second))
	}
	if n := a.tries(); n != 7 {
		t.Errorf("%d tries in half an hour, want one every 5 minutes", n)
	}
	a.answer(sayProxy)
	tries(f, t0.Add(40*time.Minute))
	if r := signedRow(t, f, "agent-01"); r.SignedOut.IsZero() {
		t.Error("a proxy's page ended the hold")
	}
	g, err := New(f.cfg, f.db, f.box, f.push, f.notify)
	if err != nil {
		t.Fatal(err)
	}
	a.answer(sayGood)
	tries(g, t0.Add(41*time.Minute))
	if r := signedRow(t, g, "agent-01"); !r.SignedOut.IsZero() || g.ineligible(r) != "" {
		t.Errorf("still held: %+v", r)
	}
	if al := alertsOf(g); len(al) != 2 || !strings.Contains(al[1], "works again") {
		t.Errorf("told %q", al)
	}
}

// byToken answers the probe of each account by its token.
type byToken struct {
	mu  sync.Mutex
	err map[string]error
}

func (b *byToken) Read(_ context.Context, tok string) (quotaprobe.Reading, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return quotaprobe.Reading{FiveHour: 5}, b.err[tok]
}

// All logins refused at once, or most of them within minutes, is the
// provider's trouble (review, TestZOutageForAll, TestZOutageByRelayHoldsAllForGood).
func TestWhenTheProviderRefusesAllNobodyIsHeld(t *testing.T) {
	t.Parallel()
	setup := func() (*Fleet, *byToken) {
		f, _ := newPool(t)
		b, tokens := &byToken{err: map[string]error{}}, map[string]func() string{}
		for _, n := range []string{"agent-01", "agent-02", "agent-03"} {
			tokens[f.worker(n).Account] = func() string { return n }
		}
		f.ProbeQuota(b, tokens, time.Minute)
		return f, b
	}
	none := func(f *Fleet, when string, want ...string) {
		t.Helper()
		for _, n := range []string{"agent-01", "agent-02", "agent-03"} {
			if r := signedRow(t, f, n); !r.SignedOut.IsZero() {
				t.Errorf("%s: %s is held", when, n)
			}
		}
		a := alertsOf(f)
		if len(a) != len(want) {
			t.Fatalf("%s: told %q", when, a)
		}
		for i := range want {
			if !strings.Contains(a[i], want[i]) {
				t.Errorf("%s: told %q, want %q", when, a[i], want[i])
			}
		}
	}
	ctx, all := context.Background(), "the provider refuses all logins"

	f, b := setup()
	for _, n := range []string{"agent-01", "agent-02", "agent-03"} {
		b.err[n] = loginDenied
	}
	for i := range 60 {
		f.probeAll(ctx, t0.Add(time.Duration(i)*time.Minute))
	}
	none(f, "all refused for an hour", all)
	delete(b.err, "agent-01")
	f.probeAll(ctx, t0.Add(60*time.Minute))
	none(f, "one works again", all)

	f, b = setup()
	f.probeAll(ctx, t0)
	b.err["agent-01"], b.err["agent-02"] = loginDenied, nil
	f.probeAll(ctx, t0.Add(time.Minute))
	b.err["agent-02"] = loginDenied
	for i := 2; i < 8; i++ {
		f.probeAll(ctx, t0.Add(time.Duration(i)*time.Minute))
	}
	none(f, "most within minutes", "agent-01: log its account in again, then fleetctl enable agent-01; agent-02: log its account in again, then fleetctl enable agent-02")

	f, _ = setup()
	for i := range 6 {
		at := t0.Add(time.Duration(i) * time.Minute)
		f.probeAll(ctx, at)
		for _, n := range []string{"agent-01", "agent-02", "agent-03"} {
			f.relayLogin(ctx, n, loginRefused, at)
		}
	}
	f.probeAll(ctx, t0.Add(6*time.Minute))
	none(f, "at every relay, with good probes", all)

	// One dead login among good ones is held, and so is another one a day later.
	f, b = setup()
	b.err["agent-01"] = loginDenied
	for i := range 24 * 6 {
		f.probeAll(ctx, t0.Add(time.Duration(i)*10*time.Minute))
	}
	b.err["agent-02"] = loginDenied
	for i := range 3 {
		f.probeAll(ctx, t0.Add(24*time.Hour+time.Duration(i)*2*time.Minute))
	}
	for n, want := range map[string]bool{"agent-01": true, "agent-02": true, "agent-03": false} {
		if r := signedRow(t, f, n); r.SignedOut.IsZero() == want {
			t.Errorf("dead logins on two days: %s held %v, want %v", n, !want, want)
		}
	}
}

// A refresh right after a probe is not a second refusal, and enable forgets those before it.
func TestARefreshAndEnableDoNotMakeASecondRefusal(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	at := func(d time.Duration) {
		r := &answers{errs: []error{loginDenied}}
		if f.qprobe == nil {
			f.ProbeQuota(r, map[string]func() string{f.worker("agent-01").Account: func() string { return "tok" }}, time.Minute)
		}
		f.qprobe.read = r
		f.probeAll(context.Background(), t0.Add(d))
	}
	at(0)
	at(time.Second)
	if r := signedRow(t, f, "agent-01"); !r.SignedOut.IsZero() {
		t.Fatalf("held by a probe and a refresh: %+v", r)
	}
	at(3 * time.Minute)
	if err := f.Enable("agent-01"); err != nil {
		t.Fatal(err)
	}
	at(4 * time.Minute)
	if r := signedRow(t, f, "agent-01"); !r.SignedOut.IsZero() {
		t.Errorf("held by one refusal after enable: %+v", r)
	}
}

// The probe's token is refused, but the container's login works: tasks go there.
func TestAWorkingContainerLoginOutweighsTheProbes(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	asking(f, boxes, sayGood)
	probes(f, loginDenied, loginDenied, loginDenied)
	if r := signedRow(t, f, "agent-01"); r.SignedOut.IsZero() {
		t.Fatal("not held")
	}
	tries(f, t0.Add(3*time.Minute))
	f.qprobe.read = &answers{errs: []error{loginDenied}}
	f.probeAll(context.Background(), t0.Add(4*time.Minute))
	if r := signedRow(t, f, "agent-01"); !r.SignedOut.IsZero() || len(alertsOf(f)) != 2 {
		t.Errorf("%+v, told %q", r, alertsOf(f))
	}
}

// The script asks with the container's own login and shows it nowhere.
func TestTheTryKeepsTheLoginToItself(t *testing.T) {
	t.Parallel()
	bin, seen := t.TempDir(), filepath.Join(t.TempDir(), "seen")
	curl := "#!/bin/sh\necho \"$@\" > " + seen + ".args\ncat > " + seen + "\nprintf '%s\\n401' '" + `{"type":"error","error":{"type":"authentication_error"}}` + "'\n"
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte(curl), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(env ...string) (string, error) {
		c := exec.Command("sh", "-c", askScript, "sh", quotaprobe.Body(), "https://example.com/v1/messages")
		c.Env = append([]string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + bin}, env...)
		out, err := c.CombinedOutput()
		return string(out), err
	}
	out, err := run("CLAUDE_CODE_OAUTH_TOKEN=tok-fake")
	if err != nil || out != sayRefused {
		t.Fatalf("%q, %v", out, err)
	}
	args, _ := os.ReadFile(seen + ".args")
	in, _ := os.ReadFile(seen)
	if strings.Contains(string(args), "tok-fake") || string(in) != "header = \"Authorization: Bearer tok-fake\"\n" {
		t.Errorf("args %q, stdin %q", args, in)
	}
	creds := filepath.Join(bin, ".claude", ".credentials.json")
	if err := os.MkdirAll(filepath.Dir(creds), 0o755); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]int{ // no login at all is an answer; one that has expired says nothing
		"": noLogin, `{}`: noLogin, `{"claudeAiOauth":{"accessToken":"","expiresAt":99999999999999}}`: noLogin,
		`{"claudeAiOauth":{"accessToken":"tok-old","expiresAt":1}}`: 4, `not json`: 4,
		`{"claudeAiOauth":{"accessToken":"tok-new","expiresAt":99999999999999}}`: 0,
	} {
		if file != "" {
			if err := os.WriteFile(creds, []byte(file), 0o600); err != nil {
				t.Fatal(err)
			}
		} else if err := os.RemoveAll(creds); err != nil {
			t.Fatal(err)
		}
		out, err := run()
		got := 0
		if x := (*exec.ExitError)(nil); errors.As(err, &x) {
			got = x.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		if got != want || want != 0 && out != "" {
			t.Errorf("%q: exit %d, want %d, said %q", file, got, want, out)
		}
	}
}

func TestTheHoldOutlivesFleetdAndEnableEndsIt(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	f.signOut(context.Background(), f.worker("agent-01").Account, "agent-01", t0)
	f.setState(f.State("agent-01"))
	g, err := New(f.cfg, f.db, f.box, f.push, f.notify)
	if err != nil {
		t.Fatal(err)
	}
	if r := signedRow(t, g, "agent-01"); !r.SignedOut.Equal(t0) {
		t.Fatalf("after a restart: %+v", r)
	}
	if err := g.Enable("agent-01"); err != nil || g.ineligible(signedRow(t, g, "agent-01")) != "" {
		t.Errorf("after enable: %v, %+v", err, signedRow(t, g, "agent-01"))
	}
}

func TestABriefADeadLoginRefusesGoesToAnotherAgent(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	set(f, "agent-02", func(s *reconcile.State) { s.Quota.FiveHour = 10 })
	set(f, "agent-03", func(s *reconcile.State) { s.Quota.FiveHour = 20 })
	boxes["agent-01"].relayErr = loginRefused
	rep, err := f.Run(context.Background(), RunRequest{Brief: "x", Task: "T1"}, t0)
	if err != nil || rep.Agent != "agent-02" || rep.Task != "T1" {
		t.Fatalf("%+v, %v", rep, err)
	}
	if tk, err := f.db.Task("T1"); err != nil || !tk.Closed.IsZero() || tk.Agent != "agent-02" {
		t.Errorf("task %+v, %v", tk, err)
	}
	if st := f.State("agent-01"); st.Task != "" || !st.SignedOut.IsZero() {
		t.Errorf("agent-01 %+v", st)
	}
	if n := len(boxes["agent-01"].calls); n != 1 {
		t.Errorf("%d tries at a dead login: %q", n, boxes["agent-01"].calls)
	}

	g, boxes := newPool(t)
	set(g, "agent-02", func(s *reconcile.State) { s.Quota.FiveHour = 10 })
	set(g, "agent-03", func(s *reconcile.State) { s.Quota.FiveHour = 20 })
	for _, b := range boxes {
		b.relayErr = loginRefused
	}
	_, err = g.Run(context.Background(), RunRequest{Brief: "x", Task: "T2"}, t0)
	if !errors.Is(err, agent.ErrSignedOut) || !strings.Contains(err.Error(), "agent-01 was passed over") || !strings.Contains(err.Error(), "agent-02 was passed over") {
		t.Errorf("err %v", err)
	}
	if tk, _ := g.db.Task("T2"); tk.Outcome != "undelivered" || tk.Agent != "agent-03" {
		t.Errorf("task %+v", tk)
	}
}

// With no other agent free, a queued run waits for one.
func TestAReroutedRunWaitsInTheQueue(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	for _, n := range []string{"agent-02", "agent-03"} {
		set(f, n, func(s *reconcile.State) { s.Phase = reconcile.Working })
	}
	boxes["agent-01"].relayErr = loginRefused
	go func() {
		time.Sleep(50 * time.Millisecond)
		set(f, "agent-03", func(s *reconcile.State) { s.Phase = reconcile.Standby })
	}()
	if rep, err := f.Run(context.Background(), RunRequest{Brief: "x", Task: "T1", Queue: 10 * time.Second}, t0); err != nil || rep.Agent != "agent-03" {
		t.Errorf("%+v, %v", rep, err)
	}
}

// A follow-up to an agent that is signed out is kept, and goes out when its login works.
func TestAMessageToASignedOutAgentWaits(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	f.signOut(context.Background(), f.worker("agent-01").Account, "agent-01", t0)
	var held *Held
	if err := f.Tell(context.Background(), "operator", "agent-01", "hello", t0); !errors.As(err, &held) {
		t.Fatalf("err %v, want held", err)
	}
	f.resend(context.Background(), "agent-01", boxes["agent-01"], t0.Add(time.Hour))
	if c := boxes["agent-01"].calls; len(c) != 0 {
		t.Fatalf("tried while signed out: %q", c)
	}
	if err := f.Enable("agent-01"); err != nil {
		t.Fatal(err)
	}
	f.resend(context.Background(), "agent-01", boxes["agent-01"], t0.Add(2*time.Hour))
	if c := boxes["agent-01"].calls; len(c) != 1 || !strings.Contains(c[0], "hello") {
		t.Errorf("calls %q", c)
	}
}

// Whatever ends and starts the hold of one dead login, you are told once, and
// again only once it has worked.
func TestOneDeadLoginIsToldOnceUntilItWorked(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	a := asking(f, boxes, sayRefused)
	ctx, account := context.Background(), f.worker("agent-01").Account
	held := func(want bool, when string) {
		t.Helper()
		if got := !signedRow(t, f, "agent-01").SignedOut.IsZero(); got != want {
			t.Fatalf("%s: held %v, want %v", when, got, want)
		}
	}
	refuse := func() {
		for _, d := range []time.Duration{0, 3 * time.Minute} {
			f.relayLogin(ctx, "agent-01", loginRefused, t0.Add(d))
		}
	}
	refuse()
	f.tickOne(ctx, "agent-01", t0)
	f.tickOne(ctx, "agent-01", t0.Add(time.Minute))
	probes(f, nil)
	held(true, "the same login, and a good probe")
	a.mu.Lock()
	a.hash = "bb"
	a.mu.Unlock()
	f.tickOne(ctx, "agent-01", t0.Add(2*time.Minute))
	held(false, "another login")
	refuse()
	held(true, "refused again")
	if err := f.Enable("agent-01"); err != nil {
		t.Fatal(err)
	}
	held(false, "enabled")
	refuse()
	probes(f, loginDenied, loginDenied, loginDenied, nil)
	held(true, "the probe's own trouble came and went")
	if a := alertsOf(f); len(a) != 1 {
		t.Fatalf("told %q, want once", a)
	}
	f.relayLogin(ctx, "agent-02", nil, t0)
	held(true, "another agent's relay got through")
	f.relayLogin(ctx, "agent-01", nil, t0)
	held(false, "a relay got through")
	refuse()
	if a := alertsOf(f); len(a) != 3 || !strings.Contains(a[1], "works again") || !strings.Contains(a[2], "is signed out") {
		t.Errorf("told %q", a)
	}
	if d := f.deadLogin(account); d.On != "agent-01" {
		t.Errorf("%+v", d)
	}
}

func TestANamedAgentsBriefWaitsForItsLoginAndTheGiverIsTold(t *testing.T) {
	t.Parallel()
	f, boxes := newPool(t)
	boxes["agent-01"].relayErr = loginRefused
	rep, err := f.Run(context.Background(), RunRequest{Brief: "do it", Agent: "agent-01", Task: "T1"}, t0)
	if err != nil || rep.Agent != "agent-01" || !strings.Contains(rep.Why, "login was refused") {
		t.Fatalf("%+v, %v", rep, err)
	}
	if tk, err := f.db.Task("T1"); err != nil || !tk.Closed.IsZero() || f.State("agent-01").Task != "T1" {
		t.Fatalf("task %+v, %v", tk, err)
	}
	boxes["agent-01"].relayErr = nil
	if err := f.Enable("agent-01"); err != nil {
		t.Fatal(err)
	}
	f.resend(context.Background(), "agent-01", boxes["agent-01"], t0.Add(time.Hour))
	if c := boxes["agent-01"].calls; len(c) != 3 || !strings.Contains(c[2], "Task T1 from operator. do it") {
		t.Errorf("calls %q", c)
	}
}

func TestATaskWithFilesGoesOnWithThem(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		agent     string // the run's --agent
		dead      []string
		wantAgent string
		wantOpen  bool
	}{
		"to another agent": {dead: []string{"agent-01"}, wantAgent: "agent-02", wantOpen: true},
		"to the next one":  {dead: []string{"agent-01", "agent-02"}, wantAgent: "agent-03", wantOpen: true},
		"all are dead":     {dead: []string{"agent-01", "agent-02", "agent-03"}, wantAgent: "agent-03"},
		"named, it stays":  {agent: "agent-01", dead: []string{"agent-01"}, wantAgent: "agent-01", wantOpen: true},
	} {
		t.Run(name, func(t *testing.T) {
			f, boxes := newPool(t)
			set(f, "agent-02", func(s *reconcile.State) { s.Quota.FiveHour = 10 })
			set(f, "agent-03", func(s *reconcile.State) { s.Quota.FiveHour = 20 })
			roots, inner := map[string]*fakeExec{}, f.box
			for _, n := range []string{"agent-01", "agent-02", "agent-03"} {
				roots[n] = &fakeExec{root: t.TempDir()}
				if err := os.Mkdir(filepath.Join(roots[n].root, "work"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			f.box = func(n string) Box {
				if x := roots[n]; x != nil {
					return &fileBox{box: boxes[n], a: &agent.Agent{Name: n, C: target.Container{Exec: []string{"docker"}, Name: n, Runner: x}}}
				}
				return inner(n)
			}
			for _, n := range tc.dead {
				boxes[n].relayErr = loginRefused
			}
			ctx := context.Background()
			rep, err := f.Run(ctx, RunRequest{Brief: "read them", Agent: tc.agent, Task: "T-f", Attach: true}, t0)
			if err != nil || rep.Agent != "agent-01" {
				t.Fatalf("%+v, %v", rep, err)
			}
			if _, err := f.PutFiles(ctx, "agent-01", "/work/inbox/T-f", packTar(t, tree(t, t.TempDir()))); err != nil {
				t.Fatal(err)
			}
			rep, err = f.Brief(ctx, "T-f", "", "", "read them", t0)
			switch {
			case tc.agent != "" && (err != nil || !strings.Contains(rep.Why, "login was refused")),
				!tc.wantOpen && !errors.Is(err, agent.ErrSignedOut),
				tc.agent == "" && tc.wantOpen && (err != nil || rep.Agent != tc.wantAgent || !strings.Contains(rep.Why, "agent-01 was passed over")):
				t.Fatalf("brief: %+v, %v", rep, err)
			}
			tk, err := f.db.Task("T-f")
			if err != nil || tk.Agent != tc.wantAgent || tk.Closed.IsZero() != tc.wantOpen {
				t.Fatalf("task %+v, %v", tk, err)
			}
			if b, err := os.ReadFile(filepath.Join(roots[tc.wantAgent].root, "work/inbox/T-f/proj/keep.txt")); err != nil || string(b) != "body keep.txt" {
				t.Errorf("its files: %q, %v", b, err)
			}
		})
	}
}

// fourOnSonnet is a fleet of four that a run for opus tries in the order
// agent-03, agent-05, agent-01, agent-02, each with a filesystem of its own;
// agent-03 has a switch dialog that nothing gets past.
func fourOnSonnet(t *testing.T) (*Fleet, map[string]*box, map[string]*fakeExec) {
	t.Helper()
	cfg, err := config.Parse([]byte(poolYAML + "  agent-05: {host: pc2, token_env: T5}\n"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.StateDir = t.TempDir()
	boxes := map[string]*box{}
	for _, n := range append(cfg.AgentNames(), "karmax") {
		boxes[n] = &box{transcript: map[string]string{}, obs: healthy(n)}
	}
	f, err := New(cfg, openLedger(t, filepath.Join(cfg.StateDir, "fleet.db")), func(name string) Box { return boxes[name] }, &outbox{}, &outbox{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
	f.waitEvery, f.relayBackoff, f.soonEvery = 5*time.Millisecond, nil, 0
	f.modelPoll, f.modelWait = time.Millisecond, 100*time.Millisecond
	roots := map[string]*fakeExec{}
	order := []string{"agent-03", "agent-05", "agent-01", "agent-02"}
	for _, n := range order {
		a := f.cfg.Agents[n]
		a.Models, a.Model = []string{"sonnet", "opus"}, "sonnet"
		f.cfg.Agents[n] = a
		live(boxes[n], n, "claude-sonnet-5-6", "Sonnet 5.6")
		boxes[n].model = "Sonnet 5.6"
		roots[n] = &fakeExec{root: t.TempDir()}
		if err := os.Mkdir(filepath.Join(roots[n].root, "work"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	f.Tick(context.Background(), t0)
	f.Tick(context.Background(), t0)
	for i, n := range order {
		set(f, n, func(s *reconcile.State) { s.Quota.FiveHour = float64(10 * i) })
	}
	inner, stuck := f.box, &dialogOn{box: boxes["agent-03"], screen: live2356}
	f.box = func(n string) Box {
		switch x := roots[n]; {
		case n == "agent-03":
			return stuck
		case x != nil:
			return &fileBox{box: boxes[n], a: &agent.Agent{Name: n, C: target.Container{Exec: []string{"docker"}, Name: n, Runner: x}}}
		}
		return inner(n)
	}
	return f, boxes, roots
}

// A dialog that stays, then a dead login: one count for both, at most two
// other agents, no agent twice, and the giver hears of each.
func TestBothCausesOneAfterTheOtherAreCountedTogether(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		files bool
		dead  []string
		want  string
		open  bool
	}{
		"to the third":             {dead: []string{"agent-05"}, want: "agent-01", open: true},
		"with files, to the third": {files: true, dead: []string{"agent-05"}, want: "agent-01", open: true},
		"no fourth":                {dead: []string{"agent-05", "agent-01"}, want: "agent-01"},
		"with files, no fourth":    {files: true, dead: []string{"agent-05", "agent-01"}, want: "agent-01"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, boxes, roots := fourOnSonnet(t)
			for _, n := range tc.dead {
				boxes[n].relayErr = loginRefused
			}
			ctx := context.Background()
			rep, err := f.Run(ctx, RunRequest{Brief: "do a thing", Model: "opus", Task: "T-b", Attach: tc.files}, t0)
			if tc.files {
				if err != nil || rep.Agent != "agent-05" {
					t.Fatalf("placed: %+v, %v", rep, err)
				}
				if _, err := f.PutFiles(ctx, rep.Agent, "/work/inbox/T-b", packTar(t, tree(t, t.TempDir()))); err != nil {
					t.Fatal(err)
				}
				rep, err = f.Brief(ctx, "T-b", "", "", "do a thing", t0)
			}
			said := rep.Why
			if err != nil {
				said = err.Error()
			}
			if (err == nil) != tc.open || strings.Count(said, "agent-03 was passed over") != 1 || strings.Count(said, "agent-05 was passed over") != 1 {
				t.Fatalf("%+v, %v", rep, err)
			}
			if tk, err := f.db.Task("T-b"); err != nil || tk.Agent != tc.want || tk.Closed.IsZero() != tc.open {
				t.Errorf("task %+v, %v", tk, err)
			}
			for n, want := range map[string]int{"agent-03": 0, "agent-05": 1, "agent-01": 1, "agent-02": 0} {
				if got := calls(boxes[n], "relay"); len(got) != want {
					t.Errorf("%s got %q, want %d", n, got, want)
				}
			}
			if tc.files {
				if b, err := os.ReadFile(filepath.Join(roots["agent-01"].root, "work/inbox/T-b/proj/keep.txt")); err != nil || string(b) != "body keep.txt" {
					t.Errorf("its files: %q, %v", b, err)
				}
			}
		})
	}
}

// A person's own switch dialog gets no key, though it is for the run's model.
func TestNoKeyGoesIntoAPersonsDialog(t *testing.T) {
	t.Parallel()
	f, boxes, _ := fourOnSonnet(t)
	b := boxes["agent-05"]
	b.mu.Lock()
	b.screen, b.taken = live2356, "someone is typing in it"
	b.mu.Unlock()
	d := &dialogOn{box: b, screen: live2356, yes: true}
	for _, patient := range []bool{false, true} {
		if err := f.switchModel(context.Background(), d, "opus", patient); !errors.As(err, new(*paneTaken)) {
			t.Errorf("patient %v: %v", patient, err)
		}
	}
	f.answerSwitch(context.Background(), "agent-05", d, "opus")
	if got := calls(b, "keys", "prompt"); len(got) != 0 {
		t.Errorf("pressed %q", got)
	}
}

// What makes a slot without a task needed: a question to or from it that nobody answered yet.
func TestAnOpenQuestionIsSeenFromBothSides(t *testing.T) {
	t.Parallel()
	f, _ := newPool(t)
	open := func(want bool, when string, names ...string) {
		t.Helper()
		for _, n := range names {
			if got, err := f.db.OpenQuestion(n, t0.Add(-time.Hour)); err != nil || got != want {
				t.Errorf("%s: %s: %v, %v", when, n, got, err)
			}
		}
	}
	say := func(from, to, kind string, at time.Time) {
		t.Helper()
		if err := f.db.AddRelay(ledger.Relay{From: from, To: to, Text: "x", Kind: kind, At: at, Delivered: true}); err != nil {
			t.Fatal(err)
		}
	}
	say("agent-01", "agent-02", ledger.KindQuestion, t0.Add(-2*time.Hour))
	open(false, "an old one", "agent-01", "agent-02")
	say("agent-01", "agent-02", ledger.KindQuestion, t0)
	say("agent-02", "agent-03", ledger.KindProgress, t0)
	open(true, "asked", "agent-01", "agent-02")
	open(false, "not in it", "agent-03")
	say("agent-02", "agent-01", ledger.KindAnswer, t0)
	open(false, "answered", "agent-01", "agent-02")
}

// Two of three logins die together: named at once, held after 2 hours. After
// an outage of all, the one that is still refused is held 5 minutes later.
func TestAnOutageEnds(t *testing.T) {
	t.Parallel()
	names := []string{"agent-01", "agent-02", "agent-03"}
	setup := func() (*Fleet, *byToken, func(from, to int), func(string) bool) {
		f, _ := newPool(t)
		b, tokens := &byToken{err: map[string]error{}}, map[string]func() string{}
		for _, n := range names {
			tokens[f.worker(n).Account] = func() string { return n }
		}
		f.ProbeQuota(b, tokens, time.Minute)
		return f, b, func(from, to int) {
			for i := from; i < to; i++ {
				f.probeAll(context.Background(), t0.Add(time.Duration(i)*time.Minute))
			}
		}, func(n string) bool { return !signedRow(t, f, n).SignedOut.IsZero() }
	}

	f, b, probe, held := setup()
	probe(0, 1)
	b.err["agent-01"], b.err["agent-02"] = loginDenied, loginDenied
	probe(1, 120)
	if held("agent-01") || held("agent-02") {
		t.Fatal("held within 2 hours")
	}
	if a := alertsOf(f); len(a) != 1 || !strings.Contains(a[0], "agent-01") || !strings.Contains(a[0], "agent-02") || strings.Contains(a[0], "agent-03") {
		t.Fatalf("told %q", a)
	}
	probe(120, 124)
	if !held("agent-01") || !held("agent-02") || held("agent-03") {
		t.Fatal("not held after 2 hours, or the healthy one is")
	}
	probe(124, 140)
	if a := alertsOf(f); len(a) != 3 || !held("agent-01") || !held("agent-02") {
		t.Fatalf("the holds do not stay: told %q", a)
	}
	// The holds outlive a restart: they do not pass for a new outage.
	g, err := New(f.cfg, f.db, f.box, f.push, f.notify)
	if err != nil {
		t.Fatal(err)
	}
	g.ProbeQuota(b, f.qprobe.tokens, time.Minute)
	for i := 140; i < 150; i++ {
		g.probeAll(context.Background(), t0.Add(time.Duration(i)*time.Minute))
	}
	for _, n := range names[:2] {
		if signedRow(t, g, n).SignedOut.IsZero() {
			t.Errorf("%s was let go by a restart", n)
		}
	}
	if a := alertsOf(g); len(a) != 3 {
		t.Errorf("told %q", a)
	}

	f, b, probe, held = setup()
	for _, n := range names {
		b.err[n] = loginDenied
	}
	probe(0, 180) // all are refused for 3 hours
	delete(b.err, "agent-02")
	delete(b.err, "agent-03")
	probe(180, 184)
	if held("agent-01") {
		t.Fatal("held within 5 minutes of the outage")
	}
	probe(184, 190)
	if !held("agent-01") || held("agent-02") || held("agent-03") {
		t.Fatal("the dead login is not held after the outage, or a healthy one is")
	}
	if a := alertsOf(f); len(a) != 2 {
		t.Errorf("told %q", a)
	}
}
