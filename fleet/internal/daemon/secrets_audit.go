package daemon

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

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
// task→project lookup and where each alert episode stands.
type secretsExt struct {
	mu        sync.Mutex
	policy    config.SecretsPolicy
	projectOf TaskProject
	// inBurst is while the reads in the window stay over the limit;
	// quietSpell is the start of the quiet spell last alerted.
	inBurst    bool
	quietSpell time.Time
}

var secretsExts sync.Map // *Fleet → *secretsExt

func (f *Fleet) secretsState() *secretsExt {
	if v, ok := secretsExts.Load(f); ok {
		return v.(*secretsExt)
	}
	st := &secretsExt{}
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

// JobSecretEnv is a job's secrets as an env file's body, one NAME=value a
// line, for the scheduler to put on tmpfs for the job's life. Each name is a
// secret, or ENV=secret to set another variable. The job's task must be its
// agent's open task, and every secret granted as for exec: all or nothing.
// Each release is recorded.
func (f *Fleet) JobSecretEnv(ctx context.Context, job JobRef, names []string) ([]byte, error) {
	now := time.Now()
	body, project, err := f.jobEnv(job, names, now)
	if err != nil {
		f.event(job.Agent, "fleet.secret.denied", "", map[string]any{"task": job.Task, "job": job.Job, "error": err.Error()})
		return nil, err
	}
	var rs []ledger.Release
	var secrets []string
	for _, n := range names {
		_, secret := envPair(n)
		secrets = append(secrets, secret)
		rs = append(rs, ledger.Release{At: now, Secret: secret, Agent: job.Agent, Task: job.Task, Project: project, Job: job.Job, Via: "job"})
	}
	f.event(job.Agent, "fleet.secret.job", "", map[string]any{"secrets": secrets, "task": job.Task, "job": job.Job, "project": project})
	f.releasedCtx(ctx, rs, now)
	return body, nil
}

func (f *Fleet) jobEnv(job JobRef, names []string, now time.Time) ([]byte, string, error) {
	if job.Job == "" || len(names) == 0 {
		return nil, "", fmt.Errorf("%w: a job and at least one secret", ErrBadInput)
	}
	task, project, err := f.secretScope(job.Agent)
	if err != nil {
		return nil, project, err
	}
	if task != job.Task {
		return nil, project, fmt.Errorf("%w: job %s is for task %s, not %s's open task", ErrForbidden, job.Job, job.Task, job.Agent)
	}
	var b strings.Builder
	seen := map[string]bool{}
	for _, n := range names {
		env, secret := envPair(n)
		if !envVar.MatchString(env) || seen[env] {
			return nil, project, fmt.Errorf("%w: %q: want a secret whose name is a variable's, or ENV=secret, each variable once", ErrBadInput, n)
		}
		seen[env] = true
		if err := checkSecretName(secret); err != nil {
			return nil, project, err
		}
		v, err := f.grantedValue(secret, job.Agent, task, project, now)
		if err != nil {
			return nil, project, err
		}
		if strings.ContainsAny(string(v), "\x00\r\n") {
			return nil, project, fmt.Errorf("%w: secret %s spans lines, which an env file cannot hold", ErrBadInput, secret)
		}
		b.WriteString(env + "=" + string(v) + "\n")
	}
	return []byte(b.String()), project, nil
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

func (f *Fleet) released(rs []ledger.Release, now time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	f.releasedCtx(ctx, rs, now)
}

// releasedCtx logs releases and alerts you, once per episode, of a first
// read of a secret by an agent, of more reads in the window than the policy
// allows, and of a read in quiet hours.
func (f *Fleet) releasedCtx(ctx context.Context, rs []ledger.Release, now time.Time) {
	var first []string
	for _, r := range rs {
		before, err := f.db.ReadBefore(r.Secret, r.Agent)
		if err != nil {
			f.Log("ledger: secret releases: %v", err)
		}
		if err := f.db.AddRelease(r); err != nil {
			f.Log("ledger: secret release: %v", err)
			continue
		}
		if err == nil && !before {
			first = append(first, r.Secret)
		}
	}
	if len(rs) == 0 {
		return
	}
	who, agent := releaseWho(rs[0]), rs[0].Agent
	if len(first) > 0 {
		sort.Strings(first)
		f.alert(ctx, agent, fmt.Sprintf("Secret: %s read %s for the first time (%s)", agent, strings.Join(first, ", "), who))
	}
	st := f.secretsState()
	st.mu.Lock()
	p := st.policy
	st.mu.Unlock()
	n, err := f.db.ReleasesSince(now.Add(-p.BurstWindow))
	if err != nil {
		f.Log("ledger: secret releases: %v", err)
	}
	st.mu.Lock()
	burst := err == nil && n > p.BurstReads && !st.inBurst
	if err == nil {
		st.inBurst = n > p.BurstReads
	}
	spell, quiet := p.QuietSpell(now)
	quiet = quiet && !spell.Equal(st.quietSpell)
	if quiet {
		st.quietSpell = spell
	}
	st.mu.Unlock()
	if burst {
		f.alert(ctx, agent, fmt.Sprintf("Secret: %d reads in the last %s, more than the %d allowed; the latest by %s (%s): fleetctl secret audit",
			n, Dur(p.BurstWindow), p.BurstReads, agent, who))
	}
	if quiet {
		f.alert(ctx, agent, fmt.Sprintf("Secret: %s read %s in quiet hours (%s, %s)", agent, releaseNames(rs), p.QuietHours, who))
	}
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

func releaseNames(rs []ledger.Release) string {
	var ns []string
	for _, r := range rs {
		ns = append(ns, r.Secret)
	}
	return strings.Join(ns, ", ")
}
