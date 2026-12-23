package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// TaskProject is the project a task belongs to; false when it has none or
// the task is unknown.
type TaskProject func(taskID string) (string, bool)

// JobRef is a scheduled job that asks for secrets: the task and agent it
// runs for, and the job's own id.
type JobRef struct{ Task, Agent, Job string }

// secretsExt is the secrets' own state beside a Fleet: its policy, the
// task→project lookup and the alert sender. What an alert episode has
// reached is on the ledger (secret_readers, secret_alert_state).
type secretsExt struct {
	mu        sync.Mutex
	policy    config.SecretsPolicy
	projectOf TaskProject
	// wake is the alert sender's queue: one pending pass at most, since
	// the work is the ledger's releases. sending runs one pass at a time.
	wake    chan struct{}
	sending sync.Mutex
	now     func() time.Time // the sender's clock (tests replace it)
}

var secretsExts sync.Map // *Fleet → *secretsExt

func (f *Fleet) secretsState() *secretsExt {
	if v, ok := secretsExts.Load(f); ok {
		return v.(*secretsExt)
	}
	st := &secretsExt{wake: make(chan struct{}, 1), now: time.Now}
	st.policy.Defaults()
	v, _ := secretsExts.LoadOrStore(f, st)
	return v.(*secretsExt)
}

func (st *secretsExt) project() TaskProject {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.projectOf
}

// SetSecretsPolicy is fleet.yaml's secrets, defaults filled.
func (f *Fleet) SetSecretsPolicy(p config.SecretsPolicy) {
	p.Defaults()
	st := f.secretsState()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.policy = p
}

// SetTaskProject is how a task's project is found, for project grants.
func (f *Fleet) SetTaskProject(fn TaskProject) {
	st := f.secretsState()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.projectOf = fn
}

// JobSecretEnv is a job's secrets as an env file's body, for the
// scheduler to put on tmpfs for the job's life. Each name is a secret, or
// ENV=secret to set another variable. The job's task must be its agent's
// open task, and every secret granted as for exec: all or nothing. Every
// release is logged before a value is opened.
//
// The body is docker run --env-file's format, which takes a line verbatim:
// NAME=value and a newline, with no quoting or escapes, so $, quotes and
// backslashes arrive as they are. A value it cannot carry exactly is
// refused: one with NUL, CR or LF, one that is not UTF-8 (docker refuses the
// file), and one whose line is longer than docker reads (64 KiB).
func (f *Fleet) JobSecretEnv(ctx context.Context, job JobRef, names []string) ([]byte, error) {
	body, err := f.jobEnv(job, names, time.Now())
	if err != nil {
		f.event(job.Agent, "fleet.secret.denied", "", map[string]any{"task": job.Task, "job": job.Job, "error": err.Error()})
		return nil, err
	}
	return body, nil
}

func (f *Fleet) jobEnv(job JobRef, names []string, now time.Time) ([]byte, error) {
	if job.Job == "" || len(names) == 0 {
		return nil, fmt.Errorf("%w: a job and at least one secret", ErrBadInput)
	}
	task, project, err := f.secretScope(job.Agent)
	if err != nil {
		return nil, err
	}
	if task != job.Task {
		return nil, fmt.Errorf("%w: job %s is for task %s, not %s's open task", ErrForbidden, job.Job, job.Task, job.Agent)
	}
	type pair struct{ env, secret string }
	var ps []pair
	var rs []ledger.Release
	seen := map[string]bool{}
	for _, n := range names {
		env, secret := envPair(n)
		if !envVar.MatchString(env) || seen[env] {
			return nil, fmt.Errorf("%w: %q: want a secret whose name is a variable's, or ENV=secret, each variable once", ErrBadInput, n)
		}
		seen[env] = true
		if err := checkSecretName(secret); err != nil {
			return nil, err
		}
		if err := f.checkGrant(secret, job.Agent, task, project, now); err != nil {
			return nil, err
		}
		ps = append(ps, pair{env, secret})
		rs = append(rs, ledger.Release{At: now, Secret: secret, Agent: job.Agent, Task: task, Project: project, Job: job.Job, Via: "job"})
	}
	var b strings.Builder
	for _, p := range ps {
		v, err := f.openSecret(p.secret)
		if err != nil {
			return nil, err
		}
		if err := envFileValue(p.env, v); err != nil {
			return nil, fmt.Errorf("%w: secret %s %v", ErrBadInput, p.secret, err)
		}
		b.WriteString(p.env + "=" + string(v) + "\n")
	}
	if err := f.release(rs); err != nil {
		return nil, err
	}
	var secrets []string
	for _, p := range ps {
		secrets = append(secrets, p.secret)
	}
	f.event(job.Agent, "fleet.secret.job", "", map[string]any{"secrets": secrets, "task": job.Task, "job": job.Job, "project": project})
	return []byte(b.String()), nil
}

// envFileMax is the longest line docker reads from an env file, its newline
// included (bufio.Scanner's default).
const envFileMax = 64 << 10

// envFileValue is nil when env=v is a line docker --env-file reads back as
// exactly v.
func envFileValue(env string, v []byte) error {
	switch {
	case bytes.ContainsAny(v, "\x00\r\n"):
		return errors.New("holds NUL, CR or LF, which an env file line cannot")
	case !utf8.Valid(v):
		return errors.New("is not UTF-8, which docker refuses in an env file")
	case len(env)+1+len(v)+1 > envFileMax:
		return fmt.Errorf("makes a line longer than the %d KiB docker reads from an env file", envFileMax>>10)
	}
	return nil
}

// envPair splits ENV=secret; a bare secret is its own variable.
func envPair(n string) (env, secret string) {
	if e, s, ok := strings.Cut(n, "="); ok {
		return e, s
	}
	return n, n
}

// SecretAudit is the release log: of one secret when name is set, since a
// time when it is not zero.
func (f *Fleet) SecretAudit(name string, since time.Time) ([]ledger.Release, error) {
	return f.db.Releases(name, since)
}

// release logs releases before their values are opened; a release that
// cannot be logged is refused. The alerts go out after, apart from the read.
func (f *Fleet) release(rs []ledger.Release) error {
	if _, err := f.db.AddReleases(rs); err != nil {
		f.Log("ledger: secret release: %v", err)
		return fmt.Errorf("the audit log could not record this release, so nothing is released: %v", err)
	}
	f.secretAlertsDue()
	return nil
}

// secretAlertsDue asks the alert sender for a pass, never waiting on it.
func (f *Fleet) secretAlertsDue() {
	select {
	case f.secretsState().wake <- struct{}{}:
	default: // a pass is pending; it will see these releases too
	}
}

// RunSecretAlerts is the alert sender, until ctx ends: a pass at once, for
// what was left untold before a restart, then one each time a read asks.
func (f *Fleet) RunSecretAlerts(ctx context.Context) {
	st := f.secretsState()
	retry := time.NewTimer(0)
	defer retry.Stop()
	wait := secretAlertRetry
	for {
		select {
		case <-ctx.Done():
			return
		case <-st.wake:
		case <-retry.C:
		}
		if err := f.sendSecretAlerts(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			f.Log("secret alerts: %v; again in %s", err, wait)
			retry.Reset(wait)
			wait = min(2*wait, secretAlertRetryMax)
			continue
		}
		retry.Stop()
		wait = secretAlertRetry
	}
}

// secretAlertRetry is the first wait before a failed alert is tried again,
// doubled for each failure in a row up to secretAlertRetryMax.
const (
	secretAlertRetry    = 30 * time.Second
	secretAlertRetryMax = 10 * time.Minute
)

// sendSecretAlerts tells you, once per episode, of an agent's first read
// of a secret, of more reads in the window than the policy allows, and of
// a read in quiet hours. An episode is marked told only once Notify takes
// it: a failure leaves it for the next pass. Reads older than the window are
// not news: all of them together are one summary (tellSkipped).
func (f *Fleet) sendSecretAlerts(ctx context.Context) error {
	st := f.secretsState()
	st.sending.Lock()
	defer st.sending.Unlock()
	st.mu.Lock()
	p := st.policy
	st.mu.Unlock()
	if err := f.alertNewReaders(ctx, st.now().Add(-p.BurstWindow)); err != nil {
		return err
	}
	for {
		cursor, err := f.db.SecretAlertState("cursor")
		if err != nil {
			return err
		}
		rs, err := f.db.ReleasesAfter(cursor, 500)
		if err != nil {
			return err
		}
		if len(rs) == 0 {
			return f.tellSkipped(ctx, st.now())
		}
		cutoff := st.now().Add(-p.BurstWindow)
		old := rs[0].At.Before(cutoff)
		if i := slices.IndexFunc(rs, func(r ledger.Release) bool { return r.At.Before(cutoff) != old }); i > 0 {
			rs = rs[:i]
		}
		if old {
			sk := skipped{reads: int64(len(rs)), before: cutoff.Unix()}
			for _, r := range rs {
				sk.from(r.At)
			}
			if err := f.addSkipped(sk); err != nil {
				return err
			}
			if err := f.db.SetSecretAlertState("cursor", rs[len(rs)-1].ID); err != nil {
				return err
			}
			continue
		}
		if err := f.alertReleases(ctx, p, cursor, rs); err != nil {
			return err
		}
	}
}

// skipped is the old reads no alert went out for, kept on the ledger until
// their summary is told: how many, how many of them an agent's first of a
// secret, the oldest's time, and a time they are all before.
type skipped struct{ reads, first, since, before int64 }

func (s *skipped) from(at time.Time) {
	if u := at.Unix(); s.since == 0 || u < s.since {
		s.since = u
	}
}

func (s *skipped) fields() map[string]*int64 {
	return map[string]*int64{"skipped_reads": &s.reads, "skipped_first": &s.first, "skipped_since": &s.since, "skipped_before": &s.before}
}

func (f *Fleet) loadSkipped() (skipped, error) {
	var s skipped
	for k, v := range s.fields() {
		var err error
		if *v, err = f.db.SecretAlertState(k); err != nil {
			return s, err
		}
	}
	return s, nil
}

func (f *Fleet) saveSkipped(s skipped) error {
	for k, v := range s.fields() {
		if err := f.db.SetSecretAlertState(k, *v); err != nil {
			return err
		}
	}
	return nil
}

func (f *Fleet) addSkipped(more skipped) error {
	s, err := f.loadSkipped()
	if err != nil {
		return err
	}
	s.reads += more.reads
	s.first += more.first
	s.from(time.Unix(more.since, 0))
	s.before = max(s.before, more.before)
	return f.saveSkipped(s)
}

// tellSkipped is the one summary of the reads skipped, logged once it is told.
func (f *Fleet) tellSkipped(ctx context.Context, now time.Time) error {
	s, err := f.loadSkipped()
	if err != nil || s.reads == 0 {
		return err
	}
	first := ""
	if s.first > 0 {
		first = fmt.Sprintf(" (%d of them an agent's first of a secret)", s.first)
	}
	// --since takes a duration: a day more, for a summary read late.
	hours := int64(now.Sub(time.Unix(s.since, 0))/time.Hour) + 25
	text := fmt.Sprintf("Secret: fleetd skipped alerts for %d secret reads made before %s%s: fleetctl secret audit --since %dh",
		s.reads, time.Unix(s.before, 0).UTC().Format("2006-01-02 15:04:05 MST"), first, hours)
	if err := f.tellSecret(ctx, "", text); err != nil {
		return err
	}
	f.Log("%s", text)
	return f.saveSkipped(skipped{})
}

// skipOldReaders leaves first reads made before cutoff to the summary, and
// returns the rest. An older fleetd's are one alert already (alertLogReaders).
func (f *Fleet) skipOldReaders(readers []ledger.NewReader, cutoff time.Time) ([]ledger.NewReader, error) {
	cursor, err := f.db.SecretAlertState("cursor")
	if err != nil {
		return nil, err
	}
	sk := skipped{before: cutoff.Unix()}
	var old, live []ledger.NewReader
	for _, r := range readers {
		if r.Via == "log" || !r.FirstAt.Before(cutoff) {
			live = append(live, r)
			continue
		}
		old = append(old, r)
		sk.first++
		sk.from(r.FirstAt)
		if r.ID <= cursor { // else its release is still to be counted
			sk.reads++
		}
	}
	if len(old) == 0 {
		return live, nil
	}
	if err := f.addSkipped(sk); err != nil {
		return nil, err
	}
	return live, f.db.ReadersAlerted(old)
}

func (f *Fleet) alertNewReaders(ctx context.Context, cutoff time.Time) error {
	readers, err := f.db.NewReaders()
	if err != nil || len(readers) == 0 {
		return err
	}
	if readers, err = f.skipOldReaders(readers, cutoff); err != nil {
		return err
	}
	if err := f.alertLogReaders(ctx, readers); err != nil {
		return err
	}
	byAgent := map[string][]ledger.NewReader{}
	var agents []string
	for _, r := range readers {
		if r.Via == "log" {
			continue
		}
		if byAgent[r.Agent] == nil {
			agents = append(agents, r.Agent)
		}
		byAgent[r.Agent] = append(byAgent[r.Agent], r)
	}
	for _, a := range agents {
		rs := byAgent[a]
		var names []string
		for _, r := range rs {
			names = append(names, r.Secret)
		}
		sort.Strings(names)
		if err := f.notifySecret(ctx, a, fmt.Sprintf("Secret: %s read %s for the first time (%s)", a, strings.Join(names, ", "), releaseWho(rs[0].Release))); err != nil {
			return err
		}
		if err := f.db.ReadersAlerted(rs); err != nil {
			return err
		}
	}
	return nil
}

// alertLogReaders is one alert for every reader known only from an older
// fleetd's event log, which hooks could write: who, by that log, read what.
func (f *Fleet) alertLogReaders(ctx context.Context, readers []ledger.NewReader) error {
	var rs []ledger.NewReader
	read := map[string][]string{}
	var agents []string
	for _, r := range readers {
		if r.Via != "log" {
			continue
		}
		if read[r.Agent] == nil {
			agents = append(agents, r.Agent)
		}
		read[r.Agent] = append(read[r.Agent], r.Secret)
		rs = append(rs, r)
	}
	if len(rs) == 0 {
		return nil
	}
	sort.Strings(agents)
	var parts []string
	for _, a := range agents {
		sort.Strings(read[a])
		parts = append(parts, a+" read "+strings.Join(read[a], ", "))
	}
	text := fmt.Sprintf("Secret: an older fleetd's event log, which agents' hooks could write, says %s; fleetd has no record of its own of these: fleetctl secret audit",
		strings.Join(parts, "; "))
	if err := f.notifySecret(ctx, "", text); err != nil {
		return err
	}
	return f.db.ReadersAlerted(rs)
}

// alertReleases walks releases after cursor in order, each agent's window
// of those before them rebuilt from the log. An agent's burst starts at a
// read that takes its window over the limit, and is one alert, again only
// when its count doubles past the last one told: it ends once a full window
// has passed at or under the limit, so reads that hover at the limit are not
// a burst each. burst_until:<agent> is when its window last fell back to the
// limit, or will with no more reads; burst_told:<agent> the count last told.
func (f *Fleet) alertReleases(ctx context.Context, p config.SecretsPolicy, cursor int64, rs []ledger.Release) error {
	before, err := f.db.Releases("", rs[0].At.Add(-p.BurstWindow))
	if err != nil {
		return err
	}
	windows := map[string][]time.Time{}
	for _, r := range before {
		if r.ID <= cursor {
			windows[r.Agent] = append(windows[r.Agent], r.At)
		}
	}
	spell, err := f.db.SecretAlertState("quiet_spell")
	if err != nil {
		return err
	}
	type burst struct{ until, told int64 }
	bursts := map[string]*burst{}
	burstOf := func(agent string) (*burst, error) {
		if b, ok := bursts[agent]; ok {
			return b, nil
		}
		u, err := f.db.SecretAlertState("burst_until:" + agent)
		if err != nil {
			return nil, err
		}
		t, err := f.db.SecretAlertState("burst_told:" + agent)
		if err != nil {
			return nil, err
		}
		bursts[agent] = &burst{u, t}
		return bursts[agent], nil
	}
	for _, r := range rs {
		window := slices.DeleteFunc(windows[r.Agent], func(at time.Time) bool { return !at.After(r.At.Add(-p.BurstWindow)) })
		window = append(window, r.At)
		slices.SortFunc(window, time.Time.Compare)
		windows[r.Agent] = window
		b, err := burstOf(r.Agent)
		if err != nil {
			return err
		}
		var msgs []string
		n := int64(len(window))
		over := n > int64(p.BurstReads)
		fresh := over && r.At.Unix()-b.until >= int64(p.BurstWindow/time.Second)
		told := over && (fresh || n >= 2*b.told)
		if told {
			msgs = append(msgs, fmt.Sprintf("Secret: %s made %d reads in the last %s, more than the %d allowed; the latest of %s (%s): fleetctl secret audit",
				r.Agent, n, Dur(p.BurstWindow), p.BurstReads, r.Secret, releaseWho(r)))
		}
		s, quiet := p.QuietSpell(r.At)
		if quiet = quiet && s.Unix() != spell; quiet {
			msgs = append(msgs, fmt.Sprintf("Secret: %s read %s in quiet hours (%s, %s)", r.Agent, r.Secret, p.QuietHours, releaseWho(r)))
		}
		if len(msgs) > 0 {
			if err := f.notifySecret(ctx, r.Agent, strings.Join(msgs, "\n")); err != nil {
				return err
			}
		}
		if told {
			b.told = n
			if err := f.db.SetSecretAlertState("burst_told:"+r.Agent, n); err != nil {
				return err
			}
		}
		if over {
			if u := window[len(window)-p.BurstReads-1].Add(p.BurstWindow).Unix(); u > b.until {
				b.until = u
				if err := f.db.SetSecretAlertState("burst_until:"+r.Agent, u); err != nil {
					return err
				}
			}
		}
		if len(msgs) == 0 {
			continue
		}
		if quiet {
			spell = s.Unix()
			if err := f.db.SetSecretAlertState("quiet_spell", spell); err != nil {
				return err
			}
		}
		if err := f.db.SetSecretAlertState("cursor", r.ID); err != nil {
			return err
		}
	}
	return f.db.SetSecretAlertState("cursor", rs[len(rs)-1].ID)
}

// notifySecret is alert's, but a failed Notify is an error, for a retry.
func (f *Fleet) notifySecret(ctx context.Context, agent, text string) error {
	f.Log("%s", text)
	return f.tellSecret(ctx, agent, text)
}

func (f *Fleet) tellSecret(ctx context.Context, agent, text string) error {
	if f.notify != nil {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if err := f.notify.Notify(ctx, text); err != nil {
			return fmt.Errorf("alert %s: %w", agent, err)
		}
	}
	f.event(agent, "fleet.alert", "", map[string]string{"text": text})
	return nil
}

func releaseWho(r ledger.Release) string {
	var parts []string
	for _, kv := range [][2]string{{"task", r.Task}, {"project", r.Project}, {"job", r.Job}} {
		if kv[1] != "" {
			parts = append(parts, kv[0]+" "+kv[1])
		}
	}
	return strings.Join(parts, ", ")
}
