package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

func projects(m map[string]string) TaskProject {
	return func(id string) (string, bool) { p, ok := m[id]; return p, ok }
}

// alertsWith is the alerts that went out holding s, once the sender has
// caught up.
func alertsWith(f *Fleet, o *outbox, s string) []string {
	secretsClock(f, t0)
	if err := f.sendSecretAlerts(context.Background()); err != nil {
		panic(err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []string
	for _, a := range o.alerts {
		if strings.Contains(a, s) {
			out = append(out, a)
		}
	}
	return out
}

func TestAProjectGrantIsReadOnAnOpenTaskOfThatProjectOnly(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.SetTaskProject(projects(map[string]string{"T1": "karmax", "T2": "other"}))
	putSecret(t, f, "openai", apiKey)
	putProject(t, f, "karmax")
	if err := f.SecretGrantProject("openai", "karmax", "operator", 0, t0); err != nil {
		t.Fatal(err)
	}
	assignAs(t, f, "agent-03", "T1", "operator")
	assignAs(t, f, "agent-05", "T2", "operator")
	if v, err := f.SecretRead("agent-03", "openai", t0); err != nil || string(v) != apiKey {
		t.Fatalf("read on the project's task = %q, %v", v, err)
	}
	if _, err := f.SecretRead("agent-05", "openai", t0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read on another project's task: %v", err)
	}
	ss, _ := f.Secrets(t0)
	if len(ss[0].Grants) != 1 || ss[0].Grants[0].Project != "karmax" || ss[0].Grants[0].Task != "" {
		t.Fatalf("grants = %+v", ss[0].Grants)
	}
	// The grant outlives the task, but a closed task reads nothing.
	if err := f.Done("agent-03", "T1", "", "", "", t0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.SecretRead("agent-03", "openai", t0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read after the task closed: %v", err)
	}
	if ss, _ := f.Secrets(t0); len(ss[0].Grants) != 1 {
		t.Fatalf("the project grant went with the task: %+v", ss[0].Grants)
	}
	assignAs(t, f, "agent-03", "T1", "operator")
	if err := f.SecretRevokeProject("openai", "karmax"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.SecretRead("agent-03", "openai", t0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read after revoke: %v", err)
	}
	if err := f.SecretRevokeProject("openai", "karmax"); !errors.Is(err, ErrNoGrant) {
		t.Fatalf("revoke twice: %v", err)
	}
	if err := f.SecretGrantProject("openai", "bad project", "operator", 0, t0); !errors.Is(err, ErrBadInput) {
		t.Fatalf("a bad project name: %v", err)
	}
}

func TestAProjectGrantWithATTLEndsWhenItPasses(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.SetTaskProject(projects(map[string]string{"T1": "karmax"}))
	putSecret(t, f, "openai", apiKey)
	assignAs(t, f, "agent-03", "T1", "operator")
	putProject(t, f, "karmax")
	_ = f.SecretGrantProject("openai", "karmax", "operator", time.Hour, t0)
	if _, err := f.SecretRead("agent-03", "openai", t0.Add(59*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.SecretRead("agent-03", "openai", t0.Add(time.Hour)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("read at the ttl: %v", err)
	}
}

func TestAJobGetsAnEnvFileOfItsGrantedSecretsAndEachIsRecorded(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	f.SetTaskProject(projects(map[string]string{"T1": "karmax"}))
	putSecret(t, f, "openai", apiKey)
	putSecret(t, f, "npm.token", "npm-0123456789")
	putSecret(t, f, "deploy-key", "-----BEGIN KEY-----\nAAAA\n-----END KEY-----")
	putSecret(t, f, "other", "other-0123456789")
	assignAs(t, f, "agent-03", "T1", "operator")
	_ = f.SecretGrant("openai", "T1", "", "operator", 0, t0)
	putProject(t, f, "karmax")
	_ = f.SecretGrantProject("npm.token", "karmax", "operator", 0, t0)
	_ = f.SecretGrantProject("deploy-key", "karmax", "operator", 0, t0)
	ctx := context.Background()
	job := JobRef{Task: "T1", Agent: "agent-03", Job: "job-1"}

	env, err := f.JobSecretEnv(ctx, job, []string{"openai", "NPM_TOKEN=npm.token"})
	if err != nil {
		t.Fatal(err)
	}
	if string(env) != "openai="+apiKey+"\nNPM_TOKEN=npm-0123456789\n" {
		t.Fatalf("env file = %q", env)
	}
	rs, _ := f.SecretAudit("", time.Time{})
	if len(rs) != 2 || rs[0].Secret != "openai" || rs[1].Secret != "npm.token" {
		t.Fatalf("releases = %+v", rs)
	}
	for _, r := range rs {
		if r.Via != "job" || r.Job != "job-1" || r.Task != "T1" || r.Agent != "agent-03" || r.Project != "karmax" {
			t.Fatalf("release = %+v", r)
		}
	}

	cases := []struct {
		name  string
		job   JobRef
		names []string
		want  error
	}{
		{"not granted", job, []string{"openai", "other"}, ErrForbidden},
		{"another task", JobRef{Task: "T9", Agent: "agent-03", Job: "job-2"}, []string{"openai"}, ErrForbidden},
		{"an agent with no task", JobRef{Task: "T1", Agent: "agent-05", Job: "job-2"}, []string{"openai"}, ErrForbidden},
		{"no job id", JobRef{Task: "T1", Agent: "agent-03"}, []string{"openai"}, ErrBadInput},
		{"no names", job, nil, ErrBadInput},
		{"not a variable", job, []string{"npm.token"}, ErrBadInput},
		{"a variable twice", job, []string{"openai", "openai=openai"}, ErrBadInput},
		{"a multi-line value", job, []string{"KEY=deploy-key"}, ErrBadInput},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env, err := f.JobSecretEnv(ctx, c.job, c.names)
			if !errors.Is(err, c.want) || env != nil {
				t.Fatalf("= %q, %v; want %v", env, err, c.want)
			}
			if strings.Contains(err.Error(), apiKey) || strings.Contains(err.Error(), "AAAA") {
				t.Fatalf("the error quotes a value: %v", err)
			}
		})
	}
	// All or nothing: a refused job released nothing.
	if rs, _ := f.SecretAudit("", time.Time{}); len(rs) != 2 {
		t.Fatalf("releases after refusals = %+v", rs)
	}
	leaks(t, f, apiKey)
	leaks(t, f, "npm-0123456789")
}

func TestEveryReleaseIsInTheAuditLogWithNoValue(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	putSecret(t, f, "openai", apiKey)
	putSecret(t, f, "npm", "npm-0123456789")
	assignAs(t, f, "agent-03", "T1", "operator")
	_ = f.SecretGrant("openai", "T1", "", "operator", 0, t0)
	_ = f.SecretGrant("npm", "", "agent-03", "operator", 0, t0)
	for i, name := range []string{"openai", "npm", "openai"} {
		if _, err := f.SecretRead("agent-03", name, t0.Add(time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = f.SecretRead("agent-05", "openai", t0) // refused: not a release

	all, _ := f.SecretAudit("", time.Time{})
	if len(all) != 3 {
		t.Fatalf("log = %+v", all)
	}
	want := ledger.Release{ID: all[0].ID, At: t0, Secret: "openai", Agent: "agent-03", Task: "T1", Via: "exec"}
	if all[0] != want {
		t.Fatalf("row = %+v, want %+v", all[0], want)
	}
	if rs, _ := f.SecretAudit("openai", time.Time{}); len(rs) != 2 {
		t.Fatalf("--name openai = %+v", rs)
	}
	if rs, _ := f.SecretAudit("", t0.Add(90*time.Minute)); len(rs) != 1 || !rs[0].At.Equal(t0.Add(2*time.Hour)) {
		t.Fatalf("--since = %+v", rs)
	}
	if b, _ := jsonOf(all); strings.Contains(b, apiKey) {
		t.Fatalf("the log holds the value: %s", b)
	}
	leaks(t, f, apiKey)
}

func TestAFirstReadByAnAgentAlertsOnce(t *testing.T) {
	t.Parallel()
	f, _, out := newFleet(t)
	putSecret(t, f, "openai", apiKey)
	putSecret(t, f, "npm", "npm-0123456789")
	assignAs(t, f, "agent-03", "T1", "operator")
	assignAs(t, f, "agent-05", "T2", "operator")
	for _, n := range []string{"openai", "npm"} {
		_ = f.SecretGrant(n, "", "agent-03", "operator", 0, t0)
		_ = f.SecretGrant(n, "", "agent-05", "operator", 0, t0)
	}
	for _, r := range []struct{ agent, name string }{
		{"agent-03", "openai"}, {"agent-03", "openai"}, {"agent-03", "npm"}, {"agent-05", "openai"}, {"agent-05", "openai"},
	} {
		if _, err := f.SecretRead(r.agent, r.name, t0); err != nil {
			t.Fatal(err)
		}
	}
	// One pass: an agent's first reads are one alert.
	got := alertsWith(f, out, "for the first time")
	if len(got) != 2 || len(alertsWith(f, out, "agent-03 read npm, openai for the first time")) != 1 ||
		len(alertsWith(f, out, "agent-05 read openai for the first time")) != 1 {
		t.Fatalf("first-read alerts = %q", got)
	}
	for _, a := range alertsWith(f, out, "") {
		if strings.Contains(a, apiKey) {
			t.Fatalf("an alert holds the value: %q", a)
		}
	}
}

func TestMoreReadsThanTheWindowAllowsAlertOncePerBurst(t *testing.T) {
	t.Parallel()
	f, _, out := newFleet(t)
	f.SetSecretsPolicy(config.SecretsPolicy{BurstReads: 3, BurstWindow: 10 * time.Minute})
	putSecret(t, f, "openai", apiKey)
	assignAs(t, f, "agent-03", "T1", "operator")
	_ = f.SecretGrant("openai", "T1", "", "operator", 0, t0)
	read := func(at time.Time) {
		t.Helper()
		if _, err := f.SecretRead("agent-03", "openai", at); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 3 {
		read(t0.Add(time.Duration(i) * time.Minute))
	}
	if got := alertsWith(f, out, "reads in the last"); len(got) != 0 {
		t.Fatalf("at the limit: %q", got)
	}
	for i := range 4 { // the fourth read starts a burst; the rest are in it
		read(t0.Add(time.Duration(3+i) * time.Minute))
	}
	if got := alertsWith(f, out, "reads in the last"); len(got) != 1 || !strings.Contains(got[0], "4 reads in the last 10m") {
		t.Fatalf("one burst: %q", got)
	}
	read(t0.Add(7 * time.Minute)) // twice the count told: told again
	if got := alertsWith(f, out, "reads in the last"); len(got) != 2 || !strings.Contains(got[1], "8 reads in the last 10m") {
		t.Fatalf("the burst doubled: %q", got)
	}
	// Quiet again, then a second burst is a second episode.
	read(t0.Add(time.Hour))
	for i := range 4 {
		read(t0.Add(time.Hour + time.Duration(i+1)*time.Minute))
	}
	if got := alertsWith(f, out, "reads in the last"); len(got) != 3 {
		t.Fatalf("two bursts: %q", got)
	}
}

// Each agent has its own window: one reading at its limit hides no other's
// burst.
func TestAnAgentsBurstIsAlertedWhileAnotherReadsAtTheLimit(t *testing.T) {
	t.Parallel()
	f, _, out := newFleet(t)
	f.SetSecretsPolicy(config.SecretsPolicy{BurstReads: 20, BurstWindow: time.Minute})
	putSecret(t, f, "openai", apiKey)
	assignAs(t, f, "agent-03", "T1", "operator")
	assignAs(t, f, "agent-05", "T2", "operator")
	_ = f.SecretGrant("openai", "T1", "", "operator", 0, t0)
	_ = f.SecretGrant("openai", "T2", "", "operator", 0, t0)
	at := t0
	for range 120 { // agent-03: 20 a minute, for six minutes
		if _, err := f.SecretRead("agent-03", "openai", at); err != nil {
			t.Fatal(err)
		}
		at = at.Add(3 * time.Second)
	}
	if got := alertsWith(f, out, "reads in the last"); len(got) != 0 {
		t.Fatalf("at the limit: %q", got)
	}
	spike := t0.Add(3 * time.Minute)
	for i := range 200 { // agent-05: 200 in a minute, while agent-03 reads on
		if _, err := f.SecretRead("agent-05", "openai", spike.Add(time.Duration(i)*250*time.Millisecond)); err != nil {
			t.Fatal(err)
		}
	}
	got := alertsWith(f, out, "reads in the last")
	if len(got) == 0 || !strings.Contains(got[0], "agent-05 made 21 reads") {
		t.Fatalf("agent-05's spike: %q", got)
	}
	for _, a := range got {
		if strings.Contains(a, "agent-03 made") {
			t.Fatalf("agent-03 at its limit was alerted: %q", got)
		}
	}
	// Told at 21, 42, 84 and 168: each doubling, not each read.
	if len(got) != 4 {
		t.Fatalf("agent-05's alerts: %q", got)
	}
}

func TestAReadInQuietHoursAlertsOncePerQuietSpell(t *testing.T) {
	t.Parallel()
	f, _, out := newFleet(t)
	f.SetSecretsPolicy(config.SecretsPolicy{QuietHours: "22:00-07:00", TZ: "UTC"})
	putSecret(t, f, "openai", apiKey)
	assignAs(t, f, "agent-03", "T1", "operator")
	_ = f.SecretGrant("openai", "T1", "", "operator", 0, t0)
	day := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		at   time.Duration
		want int
	}{
		{12 * time.Hour, 0},                // midday
		{23 * time.Hour, 1},                // the night's first read
		{26 * time.Hour, 1},                // 02:00, the same night
		{30*time.Hour + 59*time.Minute, 1}, // 06:59, still that night
		{31 * time.Hour, 1},                // 07:00, morning
		{46 * time.Hour, 2},                // the next night
	} {
		if _, err := f.SecretRead("agent-03", "openai", day.Add(c.at)); err != nil {
			t.Fatal(err)
		}
		if got := alertsWith(f, out, "in quiet hours"); len(got) != c.want {
			t.Fatalf("after a read at %s: %q", day.Add(c.at).Format("Jan 2 15:04"), got)
		}
	}
}

func TestNoQuietHoursNoQuietAlert(t *testing.T) {
	t.Parallel()
	f, _, out := newFleet(t)
	putSecret(t, f, "openai", apiKey)
	assignAs(t, f, "agent-03", "T1", "operator")
	_ = f.SecretGrant("openai", "T1", "", "operator", 0, t0)
	_, _ = f.SecretRead("agent-03", "openai", time.Date(2026, 10, 8, 3, 0, 0, 0, time.UTC))
	if got := alertsWith(f, out, "quiet hours"); len(got) != 0 {
		t.Fatalf("%q", got)
	}
}
