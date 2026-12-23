package daemon

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// notifier is a Notify that fails while fail is set, or waits for hold to
// close.
type notifier struct {
	mu     sync.Mutex
	fail   bool
	hold   chan struct{}
	alerts []string
}

func (n *notifier) Notify(ctx context.Context, text string) error {
	if n.hold != nil {
		select {
		case <-n.hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.fail {
		return errors.New("the phone is off")
	}
	n.alerts = append(n.alerts, text)
	return nil
}

func (n *notifier) with(s string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := 0
	for _, a := range n.alerts {
		if strings.Contains(a, s) {
			c++
		}
	}
	return c
}

// secretsClock stops the alert sender's clock at at.
func secretsClock(f *Fleet, at time.Time) { f.secretsState().now = func() time.Time { return at } }

func grantedFleet(t *testing.T, secrets ...string) *Fleet {
	t.Helper()
	f, _, _ := newFleet(t)
	secretsClock(f, t0)
	assignAs(t, f, "agent-03", "T1", "operator")
	for _, s := range secrets {
		putSecret(t, f, s, apiKey)
		_ = f.SecretGrant(s, "T1", "", "operator", 0, t0)
	}
	return f
}

func TestASlowNotifierNeverHoldsUpARead(t *testing.T) {
	t.Parallel()
	f := grantedFleet(t, "openai")
	n := &notifier{hold: make(chan struct{})}
	f.notify = n
	f.SetSecretsPolicy(config.SecretsPolicy{BurstReads: 1, QuietHours: "00:00-23:59", TZ: "UTC"})
	done := make(chan error)
	go func() {
		for i := range 5 {
			if _, err := f.SecretRead("agent-03", "openai", t0.Add(time.Duration(i)*time.Second)); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("reads waited on the notifier")
	}
	close(n.hold)
	if err := f.sendSecretAlerts(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The burst is told at 2 reads, and again when it doubles, at 4.
	if n.with("for the first time") != 1 || n.with("reads in the last") != 2 || n.with("quiet hours") != 1 {
		t.Fatalf("alerts = %q", n.alerts)
	}
}

// A failed Notify leaves its episode untold: the next pass sends it, once.
func TestAFailedAlertIsSentAgainAndThenOnlyOnce(t *testing.T) {
	t.Parallel()
	f := grantedFleet(t, "openai")
	n := &notifier{fail: true}
	f.notify = n
	f.SetSecretsPolicy(config.SecretsPolicy{BurstReads: 2, QuietHours: "22:00-07:00", TZ: "UTC"})
	night := time.Date(2026, 10, 8, 23, 0, 0, 0, time.UTC)
	for i := range 4 {
		if _, err := f.SecretRead("agent-03", "openai", night.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if err := f.sendSecretAlerts(context.Background()); err == nil {
			t.Fatal("a failed Notify is no error")
		}
	}
	n.mu.Lock()
	n.fail = false
	n.mu.Unlock()
	for range 2 {
		if err := f.sendSecretAlerts(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if n.with("for the first time") != 1 || n.with("3 reads in the last") != 1 || n.with("quiet hours") != 1 || len(n.alerts) != 3 {
		t.Fatalf("alerts = %q", n.alerts)
	}
}

// A job's batch of releases, the first reads after a lull, is a burst of its
// own though the last burst was never seen to end.
func TestTheFirstBurstAfterALullAlerts(t *testing.T) {
	t.Parallel()
	names := []string{"S1", "S2", "S3", "S4", "S5"}
	f := grantedFleet(t, names...)
	n := &notifier{}
	f.notify = n
	f.SetSecretsPolicy(config.SecretsPolicy{BurstReads: 3, BurstWindow: 10 * time.Minute})
	for i := range 5 {
		if _, err := f.SecretRead("agent-03", "S1", t0.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.sendSecretAlerts(context.Background()); err != nil || n.with("reads in the last") != 1 {
		t.Fatalf("the first burst: %q %v", n.alerts, err)
	}
	// Read 9 minutes on, the window still holds the burst: the same one.
	if _, err := f.SecretRead("agent-03", "S1", t0.Add(9*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.JobSecretEnv(context.Background(), JobRef{Task: "T1", Agent: "agent-03", Job: "job-1"}, names); err != nil {
		t.Fatal(err)
	}
	if err := f.sendSecretAlerts(context.Background()); err != nil || n.with("reads in the last") != 2 || n.with("4 reads in the last") != 2 {
		t.Fatalf("the burst after a lull: %q %v", n.alerts, err)
	}
}

func TestReadsAtOnceAlertAFirstReadOnce(t *testing.T) {
	t.Parallel()
	f := grantedFleet(t, "openai")
	n := &notifier{}
	f.notify = n
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			if _, err := f.SecretRead("agent-03", "openai", t0); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if err := f.sendSecretAlerts(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c := n.with("for the first time"); c != 1 {
		t.Fatalf("%d first-read alerts: %q", c, n.alerts)
	}
}

// No log, no value: a read the audit cannot record is refused.
func TestAReadTheAuditCannotRecordIsRefused(t *testing.T) {
	t.Parallel()
	f := grantedFleet(t, "openai")
	raw, err := sql.Open("sqlite", filepath.Join(f.cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TRIGGER audit_down BEFORE INSERT ON secret_releases BEGIN SELECT RAISE(FAIL, 'audit down'); END`); err != nil {
		t.Fatal(err)
	}
	v, err := f.SecretRead("agent-03", "openai", t0)
	if err == nil || v != nil || !strings.Contains(err.Error(), "audit log") {
		t.Fatalf("read = %q, %v", v, err)
	}
	env, err := f.JobSecretEnv(context.Background(), JobRef{Task: "T1", Agent: "agent-03", Job: "job-1"}, []string{"openai"})
	if err == nil || env != nil {
		t.Fatalf("job = %q, %v", env, err)
	}
	if _, err := raw.Exec(`DROP TRIGGER audit_down`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.SecretRead("agent-03", "openai", t0); err != nil {
		t.Fatal(err)
	}
}

// dockerEnvFile reads an env file as docker run --env-file does
// (docker/cli opts/file.go): a line at a time, leading space dropped, #
// a comment, the rest after the first = verbatim.
func dockerEnvFile(b []byte) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for first := true; sc.Scan(); first = false {
		line := sc.Bytes()
		if !utf8.Valid(line) {
			return nil, errors.New("invalid utf8")
		}
		if first {
			line = bytes.TrimPrefix(line, []byte("\xEF\xBB\xBF"))
		}
		s := strings.TrimLeftFunc(string(line), unicode.IsSpace)
		if s == "" || strings.HasPrefix(s, "#") {
			continue
		}
		k, v, _ := strings.Cut(s, "=")
		if k == "" || strings.ContainsAny(k, " \t\n\v\f\r") {
			return nil, errors.New("bad key")
		}
		out[k] = v
	}
	return out, sc.Err()
}

func TestAJobsEnvFileCarriesAValueExactlyOrRefusesIt(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	assignAs(t, f, "agent-03", "T1", "operator")
	cases := []struct {
		name, value string
		ok          bool
	}{
		{"shell", `p@$HOME${X}"it's"\`, true},
		{"spaces", "  lead and trail \t", true},
		{"hash", "#not-a-comment = still=the value", true},
		{"utf8", "pässwörd-✓", true},
		{"cr", "a\rb", false},
		{"lf", "a\nb", false},
		{"nul", "a\x00b", false},
		{"latin1", "p\xe4ss", false},
		{"long", strings.Repeat("k", 64<<10-len("V=")), false},
		{"longest", strings.Repeat("k", 64<<10-len("V=\n")), true},
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			secret := "s" + string(rune('a'+i))
			if _, err := f.SecretPut(secret, []byte(c.value), true, t0); err != nil { // a few are short: this is about the env file
				t.Fatal(err)
			}
			_ = f.SecretGrant(secret, "T1", "", "operator", 0, t0)
			env, err := f.JobSecretEnv(context.Background(), JobRef{Task: "T1", Agent: "agent-03", Job: "job-1"}, []string{"V=" + secret})
			if !c.ok {
				if !errors.Is(err, ErrBadInput) || env != nil {
					t.Fatalf("= %q, %v: want it refused", env, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, err := dockerEnvFile(env)
			if err != nil || len(got) != 1 || got["V"] != c.value {
				t.Fatalf("docker reads %q, %v; want %q", got, err, c.value)
			}
			if os.Getenv("FLEET_TEST_DOCKER") != "" && len(c.value) < 1024 {
				runDocker(t, env, c.value)
			}
		})
	}
}

// runDocker checks the env file with docker itself (FLEET_TEST_DOCKER set).
func runDocker(t *testing.T, env []byte, want string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "env")
	if err := os.WriteFile(p, env, 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("docker", "run", "--rm", "--env-file", p, "busybox", "printenv", "V").Output()
	if err != nil || string(out) != want+"\n" {
		t.Fatalf("docker printenv V = %q, %v; want %q", out, err, want)
	}
}

// A job reading just under the limit's pace hovers at it: one burst, not an
// alert a read. The burst ends only after a full window at or under the
// limit; then the next is a burst of its own.
func TestReadsThatHoverAtTheLimitAreOneBurst(t *testing.T) {
	t.Parallel()
	f := grantedFleet(t, "openai")
	n := &notifier{}
	f.notify = n
	f.SetSecretsPolicy(config.SecretsPolicy{BurstReads: 20, BurstWindow: 10 * time.Minute})
	at := t0
	for range 250 { // two hours, a read every 29s
		if _, err := f.SecretRead("agent-03", "openai", at); err != nil {
			t.Fatal(err)
		}
		at = at.Add(29 * time.Second)
	}
	if err := f.sendSecretAlerts(context.Background()); err != nil || n.with("reads in the last") != 1 {
		t.Fatalf("hovering at the limit: %d bursts, %v", n.with("reads in the last"), err)
	}
	// A minute's lull is less than a window: still the same burst.
	at = at.Add(time.Minute)
	for range 30 {
		_, _ = f.SecretRead("agent-03", "openai", at)
		at = at.Add(10 * time.Second)
	}
	if err := f.sendSecretAlerts(context.Background()); err != nil || n.with("reads in the last") != 1 {
		t.Fatalf("after a short lull: %d bursts, %v", n.with("reads in the last"), err)
	}
	// A full window under the limit ends it.
	at = at.Add(20 * time.Minute)
	for range 21 {
		_, _ = f.SecretRead("agent-03", "openai", at)
		at = at.Add(time.Second)
	}
	if err := f.sendSecretAlerts(context.Background()); err != nil || n.with("reads in the last") != 2 {
		t.Fatalf("after a full window: %d bursts, %v", n.with("reads in the last"), err)
	}
}

// The sender runs from fleetd's start: what was left untold goes out at once,
// a read wakes it, and it stops when its context ends.
func TestTheAlertSenderStartsAtBootAndStopsOnShutdown(t *testing.T) {
	t.Parallel()
	f := grantedFleet(t, "openai", "npm")
	n := &notifier{}
	f.notify = n
	if _, err := f.SecretRead("agent-03", "openai", t0); err != nil {
		t.Fatal(err)
	}
	if n.with("for the first time") != 0 {
		t.Fatal("a read sent an alert with no sender running")
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { f.RunSecretAlerts(ctx); close(stopped) }()
	waitFor(t, func() bool { return n.with("openai for the first time") == 1 })
	if _, err := f.SecretRead("agent-03", "npm", t0); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return n.with("npm for the first time") == 1 })
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("the sender did not stop")
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !ok(); {
		if time.Now().After(end) {
			t.Fatal("timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A project grant on the real ledger: the projects core files a task under
// its project (SetTaskPlan), and only that project's task reads.
func TestAProjectGrantFollowsTheLedgersTaskPlan(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.SetTaskProject(f.db.TaskProject)
	putSecret(t, f, "openai", apiKey)
	putProject(t, f, "proj-p")
	if err := f.SecretGrantProject("openai", "proj-p", "operator", 0, t0); err != nil {
		t.Fatal(err)
	}
	assignAs(t, f, "agent-03", "T1", "operator")
	assignAs(t, f, "agent-05", "T2", "operator")
	if err := f.db.SetTaskPlan("T1", "proj-p", "m1", "item-1"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.SetTaskPlan("T2", "proj-q", "m1", "item-1"); err != nil {
		t.Fatal(err)
	}
	if v, err := f.SecretRead("agent-03", "openai", t0); err != nil || string(v) != apiKey {
		t.Fatalf("read on project P's task = %q, %v", v, err)
	}
	if _, err := f.SecretRead("agent-05", "openai", t0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read on project Q's task: %v", err)
	}
	rs, _ := f.SecretAudit("openai", time.Time{})
	if len(rs) != 1 || rs[0].Project != "proj-p" || rs[0].Task != "T1" {
		t.Fatalf("audit = %+v", rs)
	}
}

// A ledger that files no task under a project refuses a project grant,
// which would match nothing.
func TestAProjectGrantNeedsTasksProject(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	putSecret(t, f, "openai", apiKey)
	raw, err := sql.Open("sqlite", filepath.Join(f.cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`ALTER TABLE tasks DROP COLUMN project`); err != nil {
		t.Fatal(err)
	}
	err = f.SecretGrantProject("openai", "proj-p", "operator", 0, t0)
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "tasks.project") {
		t.Fatalf("grant --project with no tasks.project: %v", err)
	}
	if ss, _ := f.Secrets(t0); len(ss[0].Grants) != 0 {
		t.Fatalf("grants = %+v", ss[0].Grants)
	}
}

// A first read not yet told when its secret is removed is still told.
func TestRmKeepsAPendingFirstReadAlert(t *testing.T) {
	t.Parallel()
	f := grantedFleet(t, "openai")
	n := &notifier{}
	f.notify = n
	if _, err := f.SecretRead("agent-03", "openai", t0); err != nil {
		t.Fatal(err)
	}
	if err := f.SecretRemove("openai"); err != nil {
		t.Fatal(err)
	}
	if err := f.sendSecretAlerts(context.Background()); err != nil || n.with("agent-03 read openai for the first time") != 1 {
		t.Fatalf("alerts = %q, %v", n.alerts, err)
	}
	// Told, it is forgotten: put again, the next read is new.
	putSecret(t, f, "openai", apiKey)
	_ = f.SecretGrant("openai", "T1", "", "operator", 0, t0)
	if _, err := f.SecretRead("agent-03", "openai", t0); err != nil {
		t.Fatal(err)
	}
	if err := f.sendSecretAlerts(context.Background()); err != nil || n.with("for the first time") != 2 {
		t.Fatalf("alerts = %q, %v", n.alerts, err)
	}
}

// Readers known only from an older fleetd's event log are one alert at
// boot, not one each, and not trusted as already told.
func TestReadersFromTheOldLogAreOneSummaryAlert(t *testing.T) {
	t.Parallel()
	f := grantedFleet(t, "openai", "npm")
	n := &notifier{}
	f.notify = n
	if _, err := f.db.AddReleases([]ledger.Release{
		{At: t0, Secret: "openai", Agent: "agent-03", Via: "log"},
		{At: t0, Secret: "npm", Agent: "agent-03", Via: "log"},
		{At: t0, Secret: "openai", Agent: "agent-05", Via: "log"},
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { f.RunSecretAlerts(ctx); close(done) }()
	waitFor(t, func() bool { return n.with("older fleetd's event log") == 1 })
	cancel()
	<-done
	if a := n.alerts; len(a) != 1 || !strings.Contains(a[0], "agent-03 read npm, openai; agent-05 read openai") {
		t.Fatalf("alerts = %q", a)
	}
	if nr, _ := f.db.NewReaders(); len(nr) != 0 {
		t.Fatalf("still pending = %+v", nr)
	}
}

// burstAt records reads of openai by agent, a second apart, ending at end.
func burstAt(t *testing.T, f *Fleet, agent string, end time.Time, reads int) {
	t.Helper()
	var rs []ledger.Release
	for i := range reads {
		rs = append(rs, ledger.Release{At: end.Add(time.Duration(i-reads+1) * time.Second), Secret: "openai", Agent: agent, Task: "T1", Via: "exec"})
	}
	if _, err := f.db.AddReleases(rs); err != nil {
		t.Fatal(err)
	}
}

func skipFleet(t *testing.T) (*Fleet, *notifier) {
	t.Helper()
	f := grantedFleet(t, "openai")
	n := &notifier{}
	f.notify = n
	f.SetSecretsPolicy(config.SecretsPolicy{BurstReads: 20, BurstWindow: 10 * time.Minute, QuietHours: "00:00-23:59", TZ: "UTC"})
	return f, n
}

func passes(t *testing.T, f *Fleet, n int) {
	t.Helper()
	for range n {
		if err := f.sendSecretAlerts(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func TestABacklogOfOldSecretBurstsIsOneSummary(t *testing.T) {
	t.Parallel()
	f, n := skipFleet(t)
	for i := range 40 {
		burstAt(t, f, "agent-03", t0.Add(time.Duration(i-100)*time.Hour), 25)
	}
	passes(t, f, 2)
	if len(n.alerts) != 1 || !strings.Contains(n.alerts[0], "skipped alerts for 1000 secret reads made before 2026-10-08 11:50:00 UTC (1 of them an agent's first of a secret): fleetctl secret audit --since 125h") {
		t.Fatalf("alerts = %q", n.alerts)
	}
	rs, _ := f.SecretAudit("", time.Time{})
	if c, _ := f.db.SecretAlertState("cursor"); c != rs[len(rs)-1].ID {
		t.Fatalf("cursor = %d, want %d", c, rs[len(rs)-1].ID)
	}
	// A burst now alerts as ever, and no summary comes again.
	burstAt(t, f, "agent-03", t0, 21)
	passes(t, f, 2)
	if len(n.alerts) != 3 || n.with("Secret: agent-03 made 21 reads in the last 10m, more than the 20 allowed; the latest of openai (task T1): fleetctl secret audit") != 1 || n.with("in quiet hours") != 1 {
		t.Fatalf("alerts = %q", n.alerts)
	}
}

// A restart opens the ledger afresh, which must leave the cursor where it was.
func TestTheSkippedSecretsSummaryIsNotToldAgainAfterARestart(t *testing.T) {
	t.Parallel()
	f, n := skipFleet(t)
	for i := range 40 {
		burstAt(t, f, "agent-03", t0.Add(time.Duration(i-100)*time.Hour), 25)
	}
	passes(t, f, 1)
	if len(n.alerts) != 1 || n.with("skipped alerts for 1000 secret reads") != 1 {
		t.Fatalf("the first start: %q", n.alerts)
	}
	want, _ := f.db.SecretAlertState("cursor")
	for i := range 2 {
		db := openLedger(t, filepath.Join(f.cfg.StateDir, "fleet.db"))
		g, err := New(f.cfg, db, f.box, f.push, n)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(g.Shutdown)
		g.SetSecretsPolicy(f.secretsState().policy)
		secretsClock(g, t0.Add(time.Duration(i+1)*time.Hour))
		if c, err := db.SecretAlertState("cursor"); err != nil || c != want {
			t.Errorf("restart %d: cursor = %d, %v, want %d", i+1, c, err, want)
		}
		passes(t, g, 1)
		if len(n.alerts) != 1 {
			t.Fatalf("restart %d told again: %q", i+1, n.alerts)
		}
	}
}

func TestASecretBurstNowAlertsBesideTheBacklogsSummary(t *testing.T) {
	t.Parallel()
	f, n := skipFleet(t)
	burstAt(t, f, "agent-03", t0.Add(-time.Hour), 25)
	burstAt(t, f, "agent-03", t0, 21)
	passes(t, f, 2)
	if n.with("21 reads in the last 10m") != 1 || n.with("skipped alerts for 25 secret reads") != 1 || n.with("reads in the last") != 1 {
		t.Fatalf("alerts = %q", n.alerts)
	}
}

func TestAFailedSecretAlertIsNoFloodAfterARestart(t *testing.T) {
	t.Parallel()
	f, n := skipFleet(t)
	n.fail = true
	for i := range 5 {
		agent := fmt.Sprintf("agent-%02d", 11+i)
		burstAt(t, f, agent, t0, 25)
	}
	if err := f.sendSecretAlerts(context.Background()); err == nil {
		t.Fatal("a failed Notify is no error")
	}
	// An hour on, a new fleetd on the same ledger; its first tries fail too.
	g, err := New(f.cfg, f.db, f.box, f.push, n)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.Shutdown)
	g.SetSecretsPolicy(f.secretsState().policy)
	for i := range 3 {
		secretsClock(g, t0.Add(time.Hour+time.Duration(i)*time.Minute))
		if err := g.sendSecretAlerts(context.Background()); err == nil {
			t.Fatal("a failed summary is no error")
		}
	}
	n.fail = false
	passes(t, g, 2)
	if len(n.alerts) != 1 || n.with("skipped alerts for 125 secret reads") != 1 || n.with("(5 of them an agent's first of a secret)") != 1 {
		t.Fatalf("alerts = %q", n.alerts)
	}
}

func TestOldFirstSecretReadersAreOneSummary(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		past bool // the cursor is already past their reads
	}{{"cursor at 0", false}, {"cursor past them", true}} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f, n := skipFleet(t)
			for i := range 12 {
				burstAt(t, f, fmt.Sprintf("agent-%02d", 11+i), t0.Add(-24*time.Hour), 1)
			}
			if c.past {
				rs, _ := f.SecretAudit("", time.Time{})
				if err := f.db.SetSecretAlertState("cursor", rs[len(rs)-1].ID); err != nil {
					t.Fatal(err)
				}
			}
			passes(t, f, 2)
			if len(n.alerts) != 1 || n.with("skipped alerts for 12 secret reads") != 1 || n.with("(12 of them an agent's first of a secret)") != 1 {
				t.Fatalf("alerts = %q", n.alerts)
			}
			if nr, _ := f.db.NewReaders(); len(nr) != 0 {
				t.Fatalf("still pending = %+v", nr)
			}
		})
	}
}
