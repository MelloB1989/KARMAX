package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// jobHosts is what a job needs done on build hosts and in agents' containers;
// dockerHosts (jobhosts.go) is the real one, tests use a fake.
type jobHosts interface {
	// Ship copies the agent's worktree to the job's dir on h and restores its
	// dependency caches there, returning the cache mounts the job uses.
	Ship(ctx context.Context, agent, dir string, h sched.Host, sc sched.Config, jobID, image string) ([]sched.CacheMount, error)
	// Start writes the job's env file (when env is not empty) and starts its container.
	Start(ctx context.Context, h sched.Host, sc sched.Config, j sched.Job, image string, mounts []sched.CacheMount, env []byte) error
	// Follow streams the container's log into w until it exits, and returns its exit code.
	Follow(ctx context.Context, h sched.Host, sc sched.Config, jobID string, w io.Writer) (int, error)
	// Fetch brings the job's artifacts dir back into dest.
	Fetch(ctx context.Context, h sched.Host, sc sched.Config, jobID, dest string) error
	// SaveCache keeps the job's copy of a cache as the host's entry and returns its size in MB;
	// errCacheNotSaved when the job's install did not succeed.
	SaveCache(ctx context.Context, h sched.Host, sc sched.Config, jobID string, m sched.CacheMount) (int64, error)
	// Evict removes cache entries from the host.
	Evict(ctx context.Context, h sched.Host, sc sched.Config, es []sched.CacheEntry) error
	// Cleanup removes the job's container, job dir and env file.
	Cleanup(ctx context.Context, h sched.Host, sc sched.Config, jobID string) error
	// Containers lists every job container on the host.
	Containers(ctx context.Context, h sched.Host) ([]sched.Container, error)
	// Kill removes one container.
	Kill(ctx context.Context, h sched.Host, container string) error
}

// schedState is the scheduler wiring's state (jobs.go, jobhosts.go, artifacts.go).
type schedState struct {
	mu     sync.Mutex
	hosts  jobHosts
	clock  func() time.Time
	last   time.Time            // the last tick that placed and reaped
	pruned time.Time            // the last prune of old artifacts and logs
	seen   map[string]time.Time // when each build host last answered
	live   map[string]context.CancelCauseFunc
	prev   sched.Episodes
	misses sched.Misses
	sent   map[string]bool // alert keys already sent
	wg     sync.WaitGroup
}

var (
	errJobCancelled  = errors.New("cancelled")
	errJobTimedOut   = errors.New("timed out")
	errCacheNotSaved = errors.New("install did not succeed: cache not saved")
)

// openJobStates are jobs not yet ended.
var openJobStates = []string{ledger.JobQueued, ledger.JobStarting, ledger.JobRunning}

func (f *Fleet) schedInit() *schedState {
	s := &f.sched
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hosts == nil {
		s.hosts = &dockerHosts{f: f}
	}
	if s.clock == nil {
		s.clock = time.Now
	}
	if s.seen == nil {
		s.seen, s.live, s.sent = map[string]time.Time{}, map[string]context.CancelCauseFunc{}, map[string]bool{}
	}
	return s
}

// buildHost is a configured build host as sched sees it, and its sched config.
func (f *Fleet) buildHost(name string) (sched.Host, sched.Config, bool) {
	bh, ok := f.cfg.BuildHosts[name]
	if !ok {
		return sched.Host{}, sched.Config{}, false
	}
	cp := f.cfg.Compute
	return sched.Host{Name: name, Exec: bh.Exec, CPU: bh.Capacity.CPU, MemMB: gbToMB(bh.Capacity.MemGB),
			DiskMB: gbToMB(bh.Capacity.DiskGB), Disabled: bh.Disabled},
		sched.Config{MaxPerAgent: cp.PerAgent, StuckAfter: cp.AlertAfter, Image: cp.Image,
			JobRoot: bh.JobRoot, CacheRoot: bh.CacheDir}, true
}

func gbToMB(gb float64) int64 { return int64(gb * 1024) }

// toSched is a ledger job as sched sees it: starting is placing, lost is orphaned.
func toSched(j ledger.Job) sched.Job {
	st := j.State
	switch st {
	case ledger.JobStarting:
		st = sched.Placing
	case ledger.JobLost:
		st = sched.Orphaned
	}
	return sched.Job{ID: j.ID, Task: j.Task, Agent: j.Agent, Kind: j.Kind,
		Ask:     sched.Ask{CPU: j.CPU, MemMB: gbToMB(j.MemGB), DiskMB: gbToMB(j.DiskGB), Timeout: j.Timeout},
		Cmd:     jobArgv(j.Cmd, j.Artifacts),
		Secrets: secretNames(j.Secrets), Queued: j.Queued, Started: j.Started, Finished: j.Ended, Host: j.Host, State: st}
}

// collectScript runs the job's command, then copies the files its artifact
// globs match into $FLEET_ARTIFACTS, and exits with the command's code.
const collectScript = `bash -c "$1"; rc=$?; shift
cd ` + sched.JobWorkdir + ` && for g in "$@"; do for f in $g; do
  if [ -f "$f" ]; then mkdir -p "$FLEET_ARTIFACTS/$(dirname "$f")" && cp -p "$f" "$FLEET_ARTIFACTS/$f"; fi
done; done
exit $rc`

// jobArgv is the container command for a job's shell command and artifact globs.
func jobArgv(cmd string, globs []string) []string {
	if len(globs) == 0 {
		return []string{"bash", "-c", cmd}
	}
	return append([]string{"bash", "-O", "globstar", "-O", "nullglob", "-c", collectScript, "fleet-job", cmd}, globs...)
}

// secretNames is the env names of NAME=secret pairs, as sched writes them.
func secretNames(pairs []string) []string {
	var out []string
	for _, p := range pairs {
		name, _, _ := strings.Cut(p, "=")
		out = append(out, name)
	}
	return out
}

func newJobID(now time.Time) string {
	b := make([]byte, 3)
	_, _ = rand.Read(b)
	return "j-" + now.UTC().Format("20060102-150405") + "-" + hex.EncodeToString(b)
}

// SubmitJob queues an agent's job. Its task and project are the ledger's,
// never the request's; its ask is the default where it names none, and
// refused past max_job and max_timeout.
func (f *Fleet) SubmitJob(ctx context.Context, r fleetapi.JobRequest, now time.Time) (*fleetapi.Job, error) {
	cp := f.cfg.Compute
	if !cp.On() || len(f.cfg.BuildHosts) == 0 {
		return nil, fmt.Errorf("%w: compute is off: no build hosts are configured", ErrRefused)
	}
	if err := f.known(r.From); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrForbidden, err)
	}
	task := f.State(r.From).Task
	if task == "" {
		return nil, fmt.Errorf("%w: %s has no task: a job runs for a task", ErrBadInput, r.From)
	}
	if t, err := f.db.Task(task); err != nil || t.Agent != r.From || !t.Closed.IsZero() {
		return nil, fmt.Errorf("%w: %s has no open task", ErrBadInput, r.From)
	}
	project, err := f.db.TaskProject(task)
	if err != nil {
		return nil, err
	}
	return f.queueJob(r, task, project, now)
}

// fleetdAgent is the agent of a job fleetd runs itself (a merge's checks), shipped from a directory on fleetd's machine.
const fleetdAgent = "fleetd"

// submitFleetdJob queues a job of fleetd's own for a task and project, with an agent's caps and placement.
func (f *Fleet) submitFleetdJob(r fleetapi.JobRequest, task, project string, now time.Time) (*fleetapi.Job, error) {
	if !f.cfg.Compute.On() || len(f.cfg.BuildHosts) == 0 {
		return nil, fmt.Errorf("%w: compute is off: no build hosts are configured", ErrRefused)
	}
	r.From = fleetdAgent
	return f.queueJob(r, task, project, now)
}

// queueJob checks a job's ask against the caps and queues it for placement.
func (f *Fleet) queueJob(r fleetapi.JobRequest, task, project string, now time.Time) (*fleetapi.Job, error) {
	cp := f.cfg.Compute
	kind := r.Kind
	if kind == "" {
		kind = ledger.JobBuild
	}
	if !slices.Contains([]string{ledger.JobBuild, ledger.JobTest, ledger.JobCheck, ledger.JobCustom}, kind) {
		return nil, fmt.Errorf("%w: kind %q: want build, test, check or custom", ErrBadInput, kind)
	}
	if strings.TrimSpace(r.Cmd) == "" {
		return nil, fmt.Errorf("%w: a job needs a command", ErrBadInput)
	}
	if !path.IsAbs(r.Dir) {
		return nil, fmt.Errorf("%w: dir %q: want the worktree's absolute path", ErrBadInput, r.Dir)
	}
	for _, g := range r.Artifacts {
		if g == "" || path.IsAbs(g) || slices.Contains(strings.Split(g, "/"), "..") || strings.ContainsAny(g, "\n") {
			return nil, fmt.Errorf("%w: artifact %q: want a glob inside the worktree", ErrBadInput, g)
		}
	}
	ask := config.Capacity{CPU: r.CPU, MemGB: r.MemGB, DiskGB: r.DiskGB}
	if ask.CPU <= 0 {
		ask.CPU = cp.Default.CPU
	}
	if ask.MemGB <= 0 {
		ask.MemGB = cp.Default.MemGB
	}
	if ask.DiskGB <= 0 {
		ask.DiskGB = cp.Default.DiskGB
	}
	if (cp.MaxJob.CPU > 0 && ask.CPU > cp.MaxJob.CPU) || (cp.MaxJob.MemGB > 0 && ask.MemGB > cp.MaxJob.MemGB) ||
		(cp.MaxJob.DiskGB > 0 && ask.DiskGB > cp.MaxJob.DiskGB) {
		return nil, fmt.Errorf("%w: the job asks for cpu=%g mem=%gGB disk=%gGB; one job may have at most cpu=%g mem=%gGB disk=%gGB",
			ErrBadInput, ask.CPU, ask.MemGB, ask.DiskGB, cp.MaxJob.CPU, cp.MaxJob.MemGB, cp.MaxJob.DiskGB)
	}
	timeout := time.Duration(r.TimeoutS) * time.Second
	if timeout <= 0 {
		timeout = cp.Timeout
	}
	if timeout > cp.MaxTimeout {
		return nil, fmt.Errorf("%w: timeout %s is above max_timeout %s", ErrBadInput, timeout, cp.MaxTimeout)
	}
	if len(r.Secrets) > 0 {
		if err := f.checkJobSecrets(r.From, r.Secrets, now); err != nil {
			return nil, err
		}
	}
	j := ledger.Job{ID: newJobID(now), Task: task, Project: project, Agent: r.From, Kind: kind, Cmd: r.Cmd, Repo: r.Repo,
		CPU: ask.CPU, MemGB: ask.MemGB, DiskGB: ask.DiskGB, Timeout: timeout, Secrets: r.Secrets, State: ledger.JobQueued,
		Queued: now, Dir: r.Dir, Artifacts: r.Artifacts}
	if err := f.db.AddJob(j); err != nil {
		return nil, err
	}
	f.event(r.From, "fleet.job.queued", "", map[string]any{"job": j.ID, "task": task, "kind": kind, "cmd": clip(r.Cmd, 200)})
	return f.JobInfo(j.ID)
}

// checkJobSecrets refuses NAME=secret pairs the agent may not use, before
// the job queues; the values are read only when it starts.
func (f *Fleet) checkJobSecrets(agent string, pairs []string, now time.Time) error {
	task, err := f.mayUseSecrets(agent)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, p := range pairs {
		name, secret, ok := strings.Cut(p, "=")
		if !ok || !envName(name) || secret == "" || seen[name] {
			return fmt.Errorf("%w: secret %q: want NAME=secret, each NAME once", ErrBadInput, p)
		}
		seen[name] = true
		granted, err := f.db.Granted(secret, agent, task, now)
		if err != nil {
			return err
		}
		if !granted {
			return fmt.Errorf("%w: %s is not granted to %s or its task %s", ErrForbidden, secret, agent, task)
		}
	}
	return nil
}

func envName(s string) bool {
	if s == "" || (s[0] >= '0' && s[0] <= '9') {
		return false
	}
	for _, c := range s {
		if !(c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return false
		}
	}
	return true
}

// jobEnv is the env file of a job's secrets, read through the grants now.
func (f *Fleet) jobEnv(j ledger.Job, now time.Time) ([]byte, error) {
	if len(j.Secrets) == 0 {
		return nil, nil
	}
	vars := map[string]string{}
	for _, p := range j.Secrets {
		name, secret, _ := strings.Cut(p, "=")
		v, err := f.SecretRead(j.Agent, secret, now)
		if err != nil {
			return nil, err
		}
		vars[name] = string(v)
	}
	return sched.EnvFileBody(vars)
}

// JobInfo is one job, with what it brought back; a failed job's error ends
// with its log's tail.
func (f *Fleet) JobInfo(id string) (*fleetapi.Job, error) {
	j, err := f.db.GetJob(id)
	if err != nil {
		return nil, err
	}
	out := apiJob(*j)
	as, err := f.db.JobArtifacts(id)
	if err != nil {
		return nil, err
	}
	for _, a := range as {
		out.Artifacts = append(out.Artifacts, a.ID)
	}
	if j.State == ledger.JobFailed || j.State == ledger.JobTimeout {
		if tail := logTail(j.LogPath, 2048); tail != "" {
			out.Error = strings.TrimSpace(out.Error + "\n--- log tail ---\n" + tail)
		}
	}
	return &out, nil
}

func apiJob(j ledger.Job) fleetapi.Job {
	return fleetapi.Job{ID: j.ID, Task: j.Task, Project: j.Project, Agent: j.Agent, Kind: j.Kind, Cmd: j.Cmd,
		CPU: j.CPU, MemGB: j.MemGB, DiskGB: j.DiskGB, Host: j.Host, State: j.State, ExitCode: j.ExitCode,
		Queued: j.Queued, Started: j.Started, Ended: j.Ended, CacheHit: j.CacheHit, Error: j.Error}
}

// JobBoard is the build hosts' load and the jobs a query picks.
func (f *Fleet) JobBoard(q fleetapi.JobQuery) (*fleetapi.JobBoard, error) {
	s := f.schedInit()
	jq := ledger.JobQuery{Project: q.Project, Task: q.Task, Limit: 1000}
	switch q.State {
	case "":
	case "open":
		jq.States = openJobStates
	default:
		jq.States = []string{q.State}
	}
	jobs, err := f.db.Jobs(jq)
	if err != nil {
		return nil, err
	}
	open, err := f.db.Jobs(ledger.JobQuery{States: openJobStates, Limit: 1000})
	if err != nil {
		return nil, err
	}
	cache, err := f.db.CacheEntries("")
	if err != nil {
		return nil, err
	}
	board := &fleetapi.JobBoard{Jobs: []fleetapi.Job{}}
	now := s.clock()
	s.mu.Lock()
	seen := copyMap(s.seen)
	s.mu.Unlock()
	for _, name := range f.cfg.BuildHostNames() {
		bh := f.cfg.BuildHosts[name]
		l := fleetapi.BuildHostLoad{Name: name, Disabled: bh.Disabled, CPU: bh.Capacity.CPU, MemGB: bh.Capacity.MemGB,
			DiskGB: bh.Capacity.DiskGB, MaxJobs: bh.Capacity.MaxJobs, SeenAt: seen[name]}
		l.Reachable = !l.SeenAt.IsZero() && now.Sub(l.SeenAt) < 3*f.cfg.Compute.Every+time.Minute
		for _, j := range open {
			if j.Host == name && j.State != ledger.JobQueued {
				l.UsedCPU += j.CPU
				l.UsedMemGB += j.MemGB
				l.UsedDiskGB += j.DiskGB
				l.Jobs++
			}
		}
		for _, e := range cache {
			if e.Host == name {
				l.CacheGB += float64(e.Size) / (1 << 30)
				l.CacheEntries++
			}
		}
		board.Hosts = append(board.Hosts, l)
	}
	for _, j := range open {
		if j.State == ledger.JobQueued && now.Sub(j.Queued) > board.Waiting {
			board.Waiting = now.Sub(j.Queued)
		}
	}
	for _, j := range jobs {
		board.Jobs = append(board.Jobs, apiJob(j))
	}
	return board, nil
}

func copyMap[K comparable, V any](m map[K]V) map[K]V {
	out := make(map[K]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// CancelJob ends a job: a queued one at once, a placed one by stopping its
// container. An agent may cancel only its own jobs.
func (f *Fleet) CancelJob(ctx context.Context, id, by string, now time.Time) error {
	s := f.schedInit()
	j, err := f.db.GetJob(id)
	if err != nil {
		return err
	}
	if by != "operator" && by != j.Agent {
		if err := f.known(by); err == nil {
			return fmt.Errorf("%w: job %s is %s's", ErrForbidden, id, j.Agent)
		}
	}
	if j.Done() {
		return fmt.Errorf("job %s has already ended (%s)", id, j.State)
	}
	s.mu.Lock()
	cancel, live := s.live[id]
	s.mu.Unlock()
	f.event(j.Agent, "fleet.job.cancel", "", map[string]string{"job": id, "by": by})
	if live {
		cancel(errJobCancelled)
		return nil
	}
	if j.Host != "" {
		if h, sc, ok := f.buildHost(j.Host); ok {
			if err := s.hosts.Cleanup(ctx, h, sc, id); err != nil {
				f.Log("job %s: cleanup on %s: %v", id, j.Host, err)
			}
		}
	}
	return f.endJob(id, ledger.JobCancelled, nil, "cancelled by "+by, now)
}

// endJob records how a job ended.
func (f *Fleet) endJob(id, state string, exit *int, msg string, now time.Time) error {
	u := ledger.JobUpdate{State: &state, Ended: &now, ExitCode: exit}
	if msg != "" {
		u.Error = &msg
	}
	if err := f.db.UpdateJob(id, u); err != nil {
		return err
	}
	f.touch()
	return nil
}

// tickJobs, once every compute.every: fail jobs queued too long, observe the
// build hosts and reap what fleetd does not know, place what fits, and tell
// the operator once when a job waits for capacity.
func (f *Fleet) tickJobs(ctx context.Context, now time.Time) {
	cp := f.cfg.Compute
	if !cp.On() || len(f.cfg.BuildHosts) == 0 {
		return
	}
	s := f.schedInit()
	s.mu.Lock()
	if !s.last.IsZero() && now.Sub(s.last) < cp.Every {
		s.mu.Unlock()
		return
	}
	s.last = now
	s.mu.Unlock()

	jobs, err := f.db.Jobs(ledger.JobQuery{States: openJobStates, Limit: 1000})
	if err != nil {
		f.Log("ledger: jobs: %v", err)
		return
	}
	jobs = f.expireQueued(jobs, now)
	observed := f.observeBuildHosts(ctx, now)
	jobs = f.reapJobs(ctx, jobs, observed, now)
	f.placeJobs(jobs, now)
	f.capacityAlerts(ctx, jobs, now)
	f.pruneArtifacts(now)
}

// expireQueued fails jobs queued longer than compute.queue_timeout and
// returns the rest.
func (f *Fleet) expireQueued(jobs []ledger.Job, now time.Time) []ledger.Job {
	qt := f.cfg.Compute.QueueTimeout
	var keep []ledger.Job
	for _, j := range jobs {
		if j.State == ledger.JobQueued && qt > 0 && now.Sub(j.Queued) >= qt {
			msg := fmt.Sprintf("no build host had room for cpu=%g mem=%gGB disk=%gGB within %s", j.CPU, j.MemGB, j.DiskGB, Dur(qt))
			if err := f.endJob(j.ID, ledger.JobFailed, nil, msg, now); err != nil {
				f.Log("ledger: job %s: %v", j.ID, err)
			}
			f.event(j.Agent, "fleet.job.expired", "", map[string]string{"job": j.ID, "task": j.Task})
			continue
		}
		keep = append(keep, j)
	}
	return keep
}

// observeBuildHosts lists each reachable host's job containers; a host that
// does not answer is left out.
func (f *Fleet) observeBuildHosts(ctx context.Context, now time.Time) map[string][]sched.Container {
	s := &f.sched
	out := map[string][]sched.Container{}
	for _, name := range f.cfg.BuildHostNames() {
		h, _, _ := f.buildHost(name)
		c, cancel := context.WithTimeout(ctx, 30*time.Second)
		cs, err := s.hosts.Containers(c, h)
		cancel()
		if err != nil {
			f.Log("build host %s: %v", name, err)
			continue
		}
		out[name] = cs
		s.mu.Lock()
		s.seen[name] = now
		s.mu.Unlock()
	}
	return out
}

// reapJobs acts on sched.Reconcile: containers fleetd has no live job for
// are removed, jobs past their timeout are stopped, and placed jobs whose
// container is gone are lost. A job fleetd still runs is its runner's to end;
// one whose runner is gone (fleetd restarted) but whose container runs is
// followed again. It returns the jobs still open.
func (f *Fleet) reapJobs(ctx context.Context, jobs []ledger.Job, observed map[string][]sched.Container, now time.Time) []ledger.Job {
	s := &f.sched
	var sj []sched.Job
	byID := map[string]ledger.Job{}
	for _, j := range jobs {
		sj = append(sj, toSched(j))
		byID[j.ID] = j
	}
	ended := map[string]bool{}
	_, sc0, _ := f.buildHost(f.cfg.BuildHostNames()[0])
	s.mu.Lock()
	acts, misses := sched.Reconcile(sc0, sj, observed, now, s.misses)
	s.misses = misses
	s.mu.Unlock()
	for _, a := range acts {
		h, sc, ok := f.buildHost(a.Host)
		if !ok {
			continue
		}
		s.mu.Lock()
		cancel, live := s.live[a.Job]
		s.mu.Unlock()
		if a.Kind != sched.ActKill && !live && !f.jobOpen(a.Job) {
			continue // its runner ended it meanwhile
		}
		switch a.Kind {
		case sched.ActKill:
			f.Log("build host %s: removing container %s of job %s: %s", a.Host, a.Container, a.Job, a.Reason)
			if err := s.hosts.Kill(ctx, h, a.Container); err != nil {
				f.Log("build host %s: remove %s: %v", a.Host, a.Container, err)
			}
			f.event("", "fleet.job.reaped", "", map[string]string{"job": a.Job, "host": a.Host, "reason": a.Reason})
		case sched.ActTimeout:
			if live {
				cancel(errJobTimedOut)
				continue
			}
			if err := s.hosts.Cleanup(ctx, h, sc, a.Job); err != nil {
				f.Log("job %s: cleanup on %s: %v", a.Job, a.Host, err)
			}
			_ = f.endJob(a.Job, ledger.JobTimeout, nil, a.Reason, now)
			ended[a.Job] = true
		case sched.ActOrphaned:
			if live {
				continue
			}
			if err := s.hosts.Cleanup(ctx, h, sc, a.Job); err != nil {
				f.Log("job %s: cleanup on %s: %v", a.Job, a.Host, err)
			}
			_ = f.endJob(a.Job, ledger.JobLost, nil, a.Reason, now)
			f.event(byID[a.Job].Agent, "fleet.job.lost", "", map[string]string{"job": a.Job, "host": a.Host})
			ended[a.Job] = true
		}
	}
	var keep []ledger.Job
	for _, j := range jobs {
		if ended[j.ID] {
			continue
		}
		keep = append(keep, j)
		if j.State == ledger.JobQueued {
			continue
		}
		s.mu.Lock()
		_, live := s.live[j.ID]
		s.mu.Unlock()
		if live {
			continue
		}
		if !f.jobOpen(j.ID) {
			keep = keep[:len(keep)-1]
			continue
		}
		cs, reached := observed[j.Host]
		if !reached {
			continue
		}
		if slices.ContainsFunc(cs, func(c sched.Container) bool { return c.Job == j.ID }) && j.State == ledger.JobRunning {
			f.runJob(j, true)
			continue
		}
		// Placed by an earlier fleetd that stopped before its container ran.
		if h, sc, ok := f.buildHost(j.Host); ok {
			_ = s.hosts.Cleanup(ctx, h, sc, j.ID)
		}
		_ = f.endJob(j.ID, ledger.JobLost, nil, "fleetd restarted while the job was starting", now)
		keep = keep[:len(keep)-1]
	}
	return keep
}

// jobOpen reports whether the ledger still has a job open.
func (f *Fleet) jobOpen(id string) bool {
	j, err := f.db.GetJob(id)
	return err == nil && !j.Done()
}

// placeJobs puts each queued job that fits on a host and starts its runner.
func (f *Fleet) placeJobs(jobs []ledger.Job, now time.Time) {
	var active, queue []sched.Job
	byID := map[string]ledger.Job{}
	perHost := map[string]int{}
	for _, j := range jobs {
		byID[j.ID] = j
		if j.State == ledger.JobQueued {
			queue = append(queue, toSched(j))
		} else {
			active = append(active, toSched(j))
			perHost[j.Host]++
		}
	}
	if len(queue) == 0 {
		return
	}
	_, sc, _ := f.buildHost(f.cfg.BuildHostNames()[0])
	plan := sched.Place(sc, f.placeHosts(now), active, queue, now)
	for _, p := range plan.Placed {
		// sched has no per-host job cap; a placement past capacity.max_jobs waits.
		if mj := f.cfg.BuildHosts[p.Host].Capacity.MaxJobs; mj > 0 && perHost[p.Host] >= mj {
			continue
		}
		perHost[p.Host]++
		j := byID[p.Job]
		st, host := ledger.JobStarting, p.Host
		if err := f.db.UpdateJob(j.ID, ledger.JobUpdate{State: &st, Host: &host, Started: &now}); err != nil {
			f.Log("ledger: job %s: %v", j.ID, err)
			continue
		}
		j.State, j.Host, j.Started = st, host, now
		f.event(j.Agent, "fleet.job.placed", "", map[string]string{"job": j.ID, "host": host})
		f.runJob(j, false)
	}
}

// placeHosts is the build hosts as placement sees them: one not reached lately takes no new jobs.
func (f *Fleet) placeHosts(now time.Time) []sched.Host {
	s := &f.sched
	s.mu.Lock()
	seen := copyMap(s.seen)
	s.mu.Unlock()
	var hosts []sched.Host
	for _, name := range f.cfg.BuildHostNames() {
		h, _, _ := f.buildHost(name)
		if at, ok := seen[name]; !ok || now.Sub(at) > f.cfg.Compute.Every*3+time.Minute {
			h.Disabled = true
		}
		hosts = append(hosts, h)
	}
	return hosts
}

// capacityAlerts tells the operator, once per episode, when a job has waited
// compute.alert_after for a host: what waits and what it needs.
func (f *Fleet) capacityAlerts(ctx context.Context, jobs []ledger.Job, now time.Time) {
	s := &f.sched
	var active, queue []sched.Job
	for _, j := range jobs {
		if j.Done() {
			continue
		}
		if j.State == ledger.JobQueued {
			// Placed this tick: the ledger says so now.
			if cur, err := f.db.GetJob(j.ID); err == nil && cur.State != ledger.JobQueued {
				continue
			}
			queue = append(queue, toSched(j))
		} else {
			active = append(active, toSched(j))
		}
	}
	_, sc, _ := f.buildHost(f.cfg.BuildHostNames()[0])
	hosts := f.placeHosts(now)
	s.mu.Lock()
	alerts, next := sched.Pressure(sc, hosts, active, queue, now, s.prev)
	s.prev = next
	s.mu.Unlock()
	var overloaded string
	for _, a := range alerts {
		if a.Kind == sched.AlertOverloaded {
			overloaded = a.Msg
		}
	}
	for _, a := range alerts {
		msg := a.Msg
		switch a.Kind {
		case sched.AlertOverloaded:
			continue // said with the stuck job
		case sched.AlertStuck:
			if overloaded != "" {
				msg += "; " + overloaded
			}
		case sched.AlertNeverFits:
			if now.Sub(a.Since) < f.cfg.Compute.AlertAfter {
				continue
			}
		}
		s.mu.Lock()
		sent := s.sent[a.Key]
		s.sent[a.Key] = true
		s.mu.Unlock()
		if sent || !f.firstAlert("compute:"+a.Key, now) {
			continue
		}
		f.alert(ctx, "", "fleet compute: "+msg)
	}
	// Forget keys whose episode closed.
	s.mu.Lock()
	open := map[string]bool{}
	for _, a := range alerts {
		open[a.Key] = true
	}
	for k := range s.sent {
		if !open[k] {
			delete(s.sent, k)
		}
	}
	s.mu.Unlock()
}

// runJob runs a placed job in its own goroutine: ship, start, follow, bring
// back artifacts, save caches, clean up, record. attach follows a container
// an earlier fleetd started.
func (f *Fleet) runJob(j ledger.Job, attach bool) {
	s := &f.sched
	ctx, cancel := context.WithCancelCause(context.Background())
	s.mu.Lock()
	s.live[j.ID] = cancel
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			delete(s.live, j.ID)
			s.mu.Unlock()
			cancel(nil)
		}()
		f.runJobNow(ctx, j, attach)
	}()
}

func (f *Fleet) runJobNow(ctx context.Context, j ledger.Job, attach bool) {
	s := &f.sched
	h, sc, ok := f.buildHost(j.Host)
	if !ok {
		_ = f.endJob(j.ID, ledger.JobFailed, nil, "build host "+j.Host+" is no longer configured", s.clock())
		return
	}
	logPath := f.jobLogPath(j.ID)
	var mounts []sched.CacheMount
	fail := func(state, msg string) {
		bg, done := context.WithTimeout(context.Background(), 2*time.Minute)
		defer done()
		if err := s.hosts.Cleanup(bg, h, sc, j.ID); err != nil {
			f.Log("job %s: cleanup on %s: %v", j.ID, j.Host, err)
		}
		_ = f.endJob(j.ID, state, nil, msg, s.clock())
		f.event(j.Agent, "fleet.job."+state, "", map[string]string{"job": j.ID, "error": clip(msg, 300)})
	}
	stopped := func() (string, string, bool) {
		switch context.Cause(ctx) {
		case errJobCancelled:
			return ledger.JobCancelled, "cancelled", true
		case errJobTimedOut:
			return ledger.JobTimeout, fmt.Sprintf("ran past its %s timeout", j.Timeout), true
		}
		return "", "", false
	}
	if !attach {
		env, err := f.jobEnv(j, s.clock())
		if err != nil {
			fail(ledger.JobFailed, "secrets: "+err.Error())
			return
		}
		image := f.cfg.Compute.Image
		mounts, err = s.hosts.Ship(ctx, j.Agent, j.Dir, h, sc, j.ID, image)
		if err == nil {
			err = s.hosts.Start(ctx, h, sc, toSched(j), image, mounts, env)
		}
		clear(env)
		if err != nil {
			if st, msg, ok := stopped(); ok {
				fail(st, msg)
			} else {
				fail(ledger.JobFailed, "start: "+err.Error())
			}
			return
		}
		now, st := s.clock(), ledger.JobRunning
		hit := len(mounts) > 0
		for _, m := range mounts {
			if !f.cacheHas(j.Host, m) {
				hit = false
			}
		}
		if err := f.db.UpdateJob(j.ID, ledger.JobUpdate{State: &st, Started: &now, LogPath: &logPath, CacheHit: &hit}); err != nil {
			f.Log("ledger: job %s: %v", j.ID, err)
		}
		f.touch()
	}

	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		fail(ledger.JobFailed, "log: "+err.Error())
		return
	}
	// A followed container's log comes again from its start.
	lf, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		fail(ledger.JobFailed, "log: "+err.Error())
		return
	}
	runCtx, stop := ctx, context.CancelFunc(func() {})
	if j.Timeout > 0 {
		left := j.Timeout
		if attach && !j.Started.IsZero() {
			left -= s.clock().Sub(j.Started)
		}
		runCtx, stop = context.WithTimeoutCause(ctx, max(left, 0), errJobTimedOut)
	}
	exit, ferr := s.hosts.Follow(runCtx, h, sc, j.ID, lf)
	timedOut := errors.Is(context.Cause(runCtx), errJobTimedOut)
	stop()
	lf.Close()

	// Whatever happened, bring back what the job made, then clean up.
	bg, done := context.WithTimeout(context.Background(), 10*time.Minute)
	defer done()
	f.collectArtifacts(bg, j, h, sc)
	state, msg := ledger.JobDone, ""
	var code *int
	switch {
	case timedOut:
		state, msg = ledger.JobTimeout, fmt.Sprintf("ran past its %s timeout", j.Timeout)
	case context.Cause(ctx) == errJobCancelled:
		state, msg = ledger.JobCancelled, "cancelled"
	case ferr != nil:
		state, msg = ledger.JobFailed, ferr.Error()
	default:
		code = &exit
		if exit != 0 {
			state, msg = ledger.JobFailed, fmt.Sprintf("exit %d", exit)
		}
		f.saveCaches(bg, j, h, sc, mounts) // sched saves only after a good install
	}
	if err := s.hosts.Cleanup(bg, h, sc, j.ID); err != nil {
		f.Log("job %s: cleanup on %s: %v", j.ID, j.Host, err)
	}
	if err := f.endJob(j.ID, state, code, msg, s.clock()); err != nil {
		f.Log("ledger: job %s: %v", j.ID, err)
	}
	f.event(j.Agent, "fleet.job."+state, "", map[string]any{"job": j.ID, "exit": code})
}

// cacheHas reports whether the host already keeps a cache entry.
func (f *Fleet) cacheHas(host string, m sched.CacheMount) bool {
	es, err := f.db.CacheEntries(host)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(es, func(e ledger.CacheEntry) bool { return e.Key == cacheKey(m) })
}

func cacheKey(m sched.CacheMount) string { return m.Tool + ":" + m.Key }

// saveCaches keeps the caches a job's good install filled, records them, and
// evicts the least recently used past cache.max_gb.
func (f *Fleet) saveCaches(ctx context.Context, j ledger.Job, h sched.Host, sc sched.Config, mounts []sched.CacheMount) {
	if !f.cfg.Cache.On() || len(mounts) == 0 {
		return
	}
	s := &f.sched
	now := s.clock()
	var keep []string
	for _, m := range mounts {
		keep = append(keep, m.Key)
		hit := f.cacheHas(j.Host, m)
		e := ledger.CacheEntry{Host: j.Host, Key: cacheKey(m), Lockfile: strings.Join(m.Lockfiles, ","), Image: f.cfg.Compute.Image,
			Made: now, Used: now}
		if !hit {
			mb, err := s.hosts.SaveCache(ctx, h, sc, j.ID, m)
			if errors.Is(err, errCacheNotSaved) {
				continue
			}
			if err != nil {
				f.Log("job %s: save cache %s: %v", j.ID, m.Tool, err)
				continue
			}
			e.Size = mb << 20
		} else {
			es, _ := f.db.CacheEntries(j.Host)
			for _, old := range es {
				if old.Key == e.Key {
					e.Size, e.Made = old.Size, old.Made
				}
			}
		}
		if err := f.db.PutCache(e, hit); err != nil {
			f.Log("ledger: cache: %v", err)
		}
	}
	es, err := f.db.CacheEntries(j.Host)
	if err != nil {
		return
	}
	var idx sched.CacheIndex
	for _, e := range es {
		tool, key, _ := strings.Cut(e.Key, ":")
		idx.Touch(tool, key, e.Size>>20, e.Used)
	}
	evicted := idx.Evict(int64(f.cfg.Cache.MaxGB*1024), keep...)
	if len(evicted) == 0 {
		return
	}
	if err := s.hosts.Evict(ctx, h, sc, evicted); err != nil {
		f.Log("build host %s: evict cache: %v", j.Host, err)
		return
	}
	for _, e := range evicted {
		_ = f.db.DropCache(j.Host, e.Tool+":"+e.Key)
	}
}
