package daemon

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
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
	// dependency caches there, returning the cache mounts the job uses and
	// the files the deny-list kept back.
	Ship(ctx context.Context, agent, dir string, h sched.Host, sc sched.Config, jobID, image string) (shipped, error)
	// Start writes the job's env file (when env is not empty) and starts its container. It calls handed right before it
	// gives docker the command, and gives it nothing when that fails.
	Start(ctx context.Context, h sched.Host, sc sched.Config, j sched.Job, image string, mounts []sched.CacheMount, env []byte, handed func() error) error
	// Follow streams the container's stdout and stderr until it exits, and returns its exit code.
	Follow(ctx context.Context, h sched.Host, sc sched.Config, jobID string, stdout, stderr io.Writer) (int, error)
	// Fetch brings the job's artifacts dir back into dest, at most maxBytes of it.
	Fetch(ctx context.Context, h sched.Host, sc sched.Config, jobID, dest string, maxBytes int64) error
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
	// Stop ends a job's container and leaves it there with its log; it reports false when it had ended by itself.
	Stop(ctx context.Context, h sched.Host, jobID string) (bool, error)
	// Recorded is the exit code that a job left on the host, for one whose container is gone; false when there is none.
	Recorded(ctx context.Context, h sched.Host, sc sched.Config, jobID string) (int, bool, error)
	// JobFiles lists the jobs that have a dir or an env file on the host.
	JobFiles(ctx context.Context, h sched.Host, sc sched.Config) ([]string, error)
}

// shipped is what a Ship did.
type shipped struct {
	Mounts  []sched.CacheMount
	Skipped []string // kept back by compute.ship_deny, as paths in the worktree
	From    shippedFrom
}

// schedState is the scheduler wiring's state (jobs.go, jobhosts.go, artifacts.go).
type schedState struct {
	mu      sync.Mutex
	hosts   jobHosts
	clock   func() time.Time
	last    time.Time            // the last tick that placed and reaped
	pruned  time.Time            // the last prune of old artifacts and logs
	seen    map[string]time.Time // when each build host last answered
	down    map[string]bool      // build hosts whose last probe failed
	stopped map[string]bool      // build hosts whose last two probes failed
	away    map[string]time.Time // when each build host last counted as stopped
	probe   map[string]hostNote  // what each build host's last probe found wrong (hostnote.go)
	sweep   map[string]hostNote  // and its last sweep
	live    map[string]context.CancelCauseFunc
	follow  map[string]bool      // live runners following their container
	ending  map[string]bool      // live runners that took over a job past its time limit and end it
	orphan  map[string]time.Time // when a followed job's container was first found gone
	moving  map[string]bool      // live runners told that their build host leaves
	probing map[string]bool      // build hosts with a probe out
	failing map[string]time.Time // since when each build host has failed its probes
	swept   map[string]time.Time // when each build host is next swept of leftovers
	clears  map[string]bool      // build hosts whose leftovers are being listed or removed
	stuck   map[string]time.Time // host/job: when the sweep last failed to remove its files
	named   map[string]time.Time // host/job: when the log last said that its files stay
	prev    sched.Episodes
	past    sched.Past        // what the last placement went by, and the hosts it kept
	why     map[string]string // why each queued job waits, as of the last placement
	misses  sched.Misses
	sent    map[string]bool // alert keys already sent
	wg      sync.WaitGroup
	halt    context.Context // over once fleetd is told to stop (StopJobs)
	stop    context.CancelFunc
}

// StopJobs says that fleetd stops: nothing is placed any more, and what fails from now on is left as it is for the next
// fleetd. The stop may have hit the docker and ssh that fleetd runs, so their failure says nothing about the job.
func (f *Fleet) StopJobs() { f.schedInit().stop() }

func (s *schedState) halted() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.halt != nil && s.halt.Err() != nil
}

// stopsNow reports whether something failed because fleetd is being stopped. A stop of the whole process group can end
// docker a moment before fleetd hears of it, so it waits for that moment.
func (f *Fleet) stopsNow() bool {
	select {
	case <-f.schedInit().halt.Done():
		return true
	case <-time.After(f.stopLook):
		return false
	}
}

var (
	errJobCancelled  = errors.New("cancelled")
	errJobTimedOut   = errors.New("timed out")
	errJobLost       = errors.New("its container is gone")
	errCacheNotSaved = errors.New("install did not succeed: cache not saved")
)

// How the leftovers of ended jobs are removed (sweepBuildHosts).
const (
	sweepMax   = 3 // jobs of one build host in a round
	sweepPause = time.Minute
	sweepEvery = time.Hour
	stuckAgain = 24 * time.Hour
)

// openJobStates are jobs not yet ended.
var openJobStates = []string{ledger.JobQueued, ledger.JobStarting, ledger.JobRunning}

// placedJobStates are the open states of a job that is on a build host.
var placedJobStates = []string{ledger.JobStarting, ledger.JobRunning}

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
	if s.halt == nil {
		s.halt, s.stop = context.WithCancel(context.Background())
	}
	if s.seen == nil {
		s.seen, s.live, s.sent = map[string]time.Time{}, map[string]context.CancelCauseFunc{}, map[string]bool{}
		s.follow, s.orphan, s.swept = map[string]bool{}, map[string]time.Time{}, map[string]time.Time{}
		s.ending, s.clears = map[string]bool{}, map[string]bool{}
		s.stuck, s.named = map[string]time.Time{}, map[string]time.Time{}
	}
	if s.down == nil {
		s.down, s.stopped, s.away = map[string]bool{}, map[string]bool{}, map[string]time.Time{}
		s.moving, s.probing, s.failing = map[string]bool{}, map[string]bool{}, map[string]time.Time{}
	}
	if s.probe == nil {
		s.probe, s.sweep = map[string]hostNote{}, map[string]hostNote{}
	}
	return s
}

// buildHost is a configured build host as sched sees it, and its sched config.
func (f *Fleet) buildHost(name string) (sched.Host, sched.Config, bool) {
	bh, ok := f.buildHostCfg(name)
	if !ok {
		return sched.Host{}, sched.Config{}, false
	}
	h := sched.Host{Name: name, Exec: bh.Exec, CPU: bh.Capacity.CPU, MemMB: gbToMB(bh.Capacity.MemGB),
		DiskMB: gbToMB(bh.Capacity.DiskGB), MaxJobs: bh.Capacity.MaxJobs, Disabled: bh.Disabled}
	if t, ok := f.temps.get(name); ok {
		h.Until = t.until
	}
	if f.takesPrivate(name) {
		h.Labels = map[string]string{privateLabel: "yes"}
	}
	sc := f.schedConfig()
	sc.JobRoot, sc.CacheRoot = bh.JobRoot, bh.CacheDir
	return h, sc, true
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
	var labels map[string]string
	if !j.Public {
		labels = map[string]string{privateLabel: "yes"}
	}
	return sched.Job{ID: j.ID, Task: j.Task, Project: j.Project, Agent: j.Agent, Kind: j.Kind,
		Ask:     sched.Ask{CPU: j.CPU, MemMB: gbToMB(j.MemGB), DiskMB: gbToMB(j.DiskGB), Timeout: j.Timeout, Labels: labels},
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
	if !cp.On() || len(f.buildHostNames()) == 0 {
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
	project, _ := f.db.TaskProject(task)
	if !f.inWorktree(r.From, r.Dir) {
		return nil, fmt.Errorf("%w: dir %q is not inside one of %s's worktrees (%s)", ErrBadInput, r.Dir, r.From,
			strings.Join(f.worktreeRoots(r.From), ", "))
	}
	r.Repo = "" // fleetd finds it itself when it ships the worktree
	return f.queueJob(ctx, r, task, project, now)
}

// fleetdAgent is the agent of a job fleetd runs itself (a merge's checks), shipped from a directory on fleetd's machine.
const fleetdAgent = "fleetd"

// submitFleetdJob queues a job of fleetd's own for a task and project, with an agent's caps and placement.
func (f *Fleet) submitFleetdJob(ctx context.Context, r fleetapi.JobRequest, task, project string, now time.Time) (*fleetapi.Job, error) {
	if !f.cfg.Compute.On() || len(f.buildHostNames()) == 0 {
		return nil, fmt.Errorf("%w: compute is off: no build hosts are configured", ErrRefused)
	}
	r.From = fleetdAgent
	return f.queueJob(ctx, r, task, project, now)
}

// queueJob checks a job's ask against the caps and queues it for placement.
func (f *Fleet) queueJob(ctx context.Context, r fleetapi.JobRequest, task, project string, now time.Time) (*fleetapi.Job, error) {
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
		if r.From == fleetdAgent {
			return nil, fmt.Errorf("%w: fleetd's own jobs carry no secrets", ErrBadInput)
		}
		if err := f.checkJobSecrets(r.From, r.Secrets, now); err != nil {
			return nil, err
		}
	}
	j := ledger.Job{ID: newJobID(now), Task: task, Project: project, Agent: r.From, Kind: kind, Cmd: r.Cmd, Repo: r.Repo,
		CPU: ask.CPU, MemGB: ask.MemGB, DiskGB: ask.DiskGB, Timeout: timeout, Secrets: r.Secrets, State: ledger.JobQueued,
		Queued: now, Dir: r.Dir, Artifacts: r.Artifacts, Public: f.jobIsPublic(ctx, r.From, r.Dir, r.Repo, r.Secrets)}
	if err := f.db.AddJob(j); err != nil {
		return nil, err
	}
	f.event(r.From, "fleet.job.queued", "", map[string]any{"job": j.ID, "task": task, "kind": kind, "cmd": clip(f.redactSecrets(r.Cmd), 200)})
	return f.JobInfo(j.ID)
}

// checkJobSecrets refuses NAME=secret pairs the agent may not use, before
// the job queues; the values are read only when it starts.
func (f *Fleet) checkJobSecrets(agent string, pairs []string, now time.Time) error {
	task, project, err := f.secretScope(agent)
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
		if err := f.checkGrant(secret, agent, task, project, now); err != nil {
			return err
		}
	}
	return nil
}

// worktreeRoots are the dirs an agent's worktrees are in, as its container
// sees them: its desk's wt/ and its own dirs under the shared code's .worktrees.
func (f *Fleet) worktreeRoots(agent string) []string {
	base, _, _ := strings.Cut(agent, ":")
	roots := []string{"/work/wt"}
	if f.cfg.Code == "" {
		return roots
	}
	wt := path.Join(filepath.ToSlash(f.cfg.Code), ".worktrees")
	roots = append(roots, path.Join(wt, base))
	for k := 2; k <= f.cfg.Agents[base].Slots; k++ {
		roots = append(roots, path.Join(wt, base+"-"+strconv.Itoa(k)), path.Join(wt, base+":"+strconv.Itoa(k)))
	}
	return roots
}

// inWorktree reports whether dir is strictly inside one of the agent's
// worktree roots; the pack checks it again with symlinks resolved.
func (f *Fleet) inWorktree(agent, dir string) bool {
	if !path.IsAbs(dir) {
		return false
	}
	dir = path.Clean(dir)
	return slices.ContainsFunc(f.worktreeRoots(agent), func(r string) bool { return strings.HasPrefix(dir, r+"/") })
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

// jobEnvFile is a job's env file: its secrets through JobSecretEnv, which checks and logs each release, written as
// the shell assignments the job's wrapper sources, every value single-quoted.
func (f *Fleet) jobEnvFile(ctx context.Context, j ledger.Job) ([]byte, error) {
	if len(j.Secrets) == 0 {
		return nil, nil
	}
	body, err := f.JobSecretEnv(ctx, JobRef{Task: j.Task, Agent: j.Agent, Job: j.ID}, j.Secrets)
	if err != nil {
		return nil, err
	}
	defer clear(body)
	vars := map[string]string{}
	for _, line := range strings.Split(strings.TrimSuffix(string(body), "\n"), "\n") {
		k, v, _ := strings.Cut(line, "=") // one line each: JobSecretEnv refuses NUL, CR and LF in a value
		vars[k] = v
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
	red, rerr := f.secretRedactor()
	if rerr != nil {
		f.Log("redact: %v", rerr)
	}
	out := apiJob(*j, red)
	as, err := f.db.JobArtifacts(id)
	if err != nil {
		return nil, err
	}
	for _, a := range as {
		out.Artifacts = append(out.Artifacts, a.ID)
	}
	if j.State == ledger.JobFailed || j.State == ledger.JobTimeout {
		if tail := red.Redact(logTail(j.LogPath, 2048)); tail != "" {
			out.Error = strings.TrimSpace(out.Error + "\n--- log tail ---\n" + tail)
		}
	}
	return &out, nil
}

// apiJob is a job as the API shows it, its command and error redacted: an
// error can quote output, and a secret put after the job ended.
func apiJob(j ledger.Job, red *redactor) fleetapi.Job {
	if j.Commit == "" { // not shipped yet, or from what fleetd cannot tell: a repo alone is only what someone said
		j.Repo = ""
	}
	held := make([]string, 0, len(j.Held))
	for _, n := range j.Held {
		held = append(held, red.Redact(n))
	}
	secrets := []string{}
	if j.LogPath != "" && j.State != ledger.JobQueued && j.State != ledger.JobStarting { // it ran, so it was given them
		for _, p := range j.Secrets {
			if _, secret, ok := strings.Cut(p, "="); ok && !slices.Contains(secrets, secret) {
				secrets = append(secrets, secret)
			}
		}
	}
	return fleetapi.Job{ID: j.ID, Task: j.Task, Project: j.Project, Agent: j.Agent, Kind: j.Kind, Cmd: red.Redact(j.Cmd),
		CPU: j.CPU, MemGB: j.MemGB, DiskGB: j.DiskGB, Host: j.Host, State: j.State, ExitCode: j.ExitCode,
		Queued: j.Queued, Started: j.Started, Ended: j.Ended, CacheHit: j.CacheHit, Error: red.Redact(j.Error),
		Repo: j.Repo, Commit: j.Commit, Clean: j.Clean, Held: held, HeldCount: j.HeldCount, NotCompared: red.Redact(j.NotCompared), Secrets: secrets}
}

// JobBoard is the build hosts' load and the jobs a query picks.
func (f *Fleet) JobBoard(q fleetapi.JobQuery) (*fleetapi.JobBoard, error) {
	s := f.schedInit()
	jq := ledger.JobQuery{Project: q.Project, Task: q.Task, Limit: f.jobBoardLimit, Newest: true}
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
	for _, name := range f.buildHostNames() {
		bh, _ := f.buildHostCfg(name)
		l := fleetapi.BuildHostLoad{Name: name, Disabled: bh.Disabled, CPU: bh.Capacity.CPU, MemGB: bh.Capacity.MemGB,
			DiskGB: bh.Capacity.DiskGB, MaxJobs: bh.Capacity.MaxJobs}
		st := f.buildHostState(name, now)
		l.Reachable, l.Waking, l.Asleep, l.Error, l.SeenAt = st.Reachable, st.Waking, st.Asleep, st.Error, st.SeenAt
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
	red, err := f.secretRedactor()
	if err != nil {
		f.Log("redact: %v", err)
	}
	s.mu.Lock()
	why := s.why // never written to once it is there
	s.mu.Unlock()
	for _, j := range jobs {
		a := apiJob(j, red)
		if j.State == ledger.JobQueued {
			a.Why = why[j.ID]
		}
		board.Jobs = append(board.Jobs, a)
	}
	return board, nil
}

// jobBoardLimit is how many jobs the board lists, the newest.
var jobBoardLimit = 500

func copyMap[K comparable, V any](m map[K]V) map[K]V {
	out := make(map[K]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// CancelJob ends a job: a queued one at once, a placed one by stopping its
// container. by is "operator" (the full scope) or the verified agent, which
// may cancel only its own jobs.
func (f *Fleet) CancelJob(ctx context.Context, id, by string, now time.Time) error {
	s := f.schedInit()
	j, err := f.db.GetJob(id)
	if err != nil {
		return err
	}
	if by != "operator" && by != j.Agent {
		return fmt.Errorf("%w: job %s is %s's", ErrForbidden, id, cmp.Or(j.Agent, "fleetd"))
	}
	if j.Done() {
		return fmt.Errorf("job %s has already ended (%s)", id, j.State)
	}
	f.event(j.Agent, "fleet.job.cancel", "", map[string]string{"job": id, "by": by})
	// A runner registers before it moves the job off queued, so a queued job
	// is either ended here or its runner is told: it never starts.
	for {
		s.mu.Lock()
		cancel, live := s.live[id]
		moving := s.moving[id]
		if live && !moving {
			cancel(errJobCancelled)
		}
		s.mu.Unlock()
		if live && moving { // its runner is putting it back in the queue: ended here, it is not run again
			return f.endJob(id, ledger.JobCancelled, nil, "cancelled by "+by, now)
		}
		if live {
			return nil
		}
		if j.State == ledger.JobQueued {
			err := f.endJobIf(id, []string{ledger.JobQueued}, ledger.JobCancelled, nil, "cancelled by "+by, now)
			if !errors.Is(err, ledger.ErrJobMoved) {
				return err
			}
			if j, err = f.db.GetJob(id); err != nil {
				return err
			}
			if j.Done() {
				return fmt.Errorf("job %s has already ended (%s)", id, j.State)
			}
			continue
		}
		break
	}
	// Placed by an earlier fleetd and not yet followed again.
	if h, sc, ok := f.buildHost(j.Host); ok {
		if err := s.hosts.Cleanup(ctx, h, sc, id); err != nil {
			f.Log("job %s: cleanup on %s: %v", id, j.Host, err)
		}
	}
	return f.endJob(id, ledger.JobCancelled, nil, "cancelled by "+by, now)
}

// endJob records how a job ended, if it has not ended already.
func (f *Fleet) endJob(id, state string, exit *int, msg string, now time.Time) error {
	return f.endJobIf(id, openJobStates, state, exit, msg, now)
}

// endJobIf ends a job only from one of the states from; ledger.ErrJobMoved when it was not in one.
func (f *Fleet) endJobIf(id string, from []string, state string, exit *int, msg string, now time.Time) error {
	u := ledger.JobUpdate{State: &state, Ended: &now, ExitCode: exit, If: from}
	if msg != "" {
		msg = f.redactSecrets(msg)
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
	if !cp.On() || len(f.buildHostNames()) == 0 && !f.anyJobOpen() {
		return
	}
	s := f.schedInit()
	if s.halted() {
		return
	}
	defer f.tickHostErrs(now) // at every tick, probed in it or not
	s.mu.Lock()
	if !s.last.IsZero() && now.Sub(s.last) < cp.Every {
		s.mu.Unlock()
		return
	}
	s.last = now
	s.mu.Unlock()

	observed := f.observeBuildHosts(ctx, now)
	f.tickTempHosts(now)
	f.sweepBuildHosts(observed)
	// Read after the probes, so a job queued while they ran is placed this tick.
	jobs, err := f.db.Jobs(ledger.JobQuery{States: openJobStates, Limit: 1000})
	if err != nil {
		f.Log("ledger: jobs: %v", err)
		return
	}
	jobs = f.expireQueued(jobs, now)
	jobs = f.reapJobs(ctx, jobs, observed, now)
	f.placeJobs(ctx, jobs, now)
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
			if err := f.endJobIf(j.ID, []string{ledger.JobQueued}, ledger.JobFailed, nil, msg, now); err != nil {
				if !errors.Is(err, ledger.ErrJobMoved) {
					f.Log("ledger: job %s: %v", j.ID, err)
				}
				continue
			}
			f.event(j.Agent, "fleet.job.expired", "", map[string]string{"job": j.ID, "task": j.Task})
			continue
		}
		keep = append(keep, j)
	}
	return keep
}

// Probe timeouts: a host that answered last time may be slow; one that did not
// and can be woken is most likely stopped, and a stopped VM never answers.
const (
	probeTimeout     = 30 * time.Second
	downProbeTimeout = 5 * time.Second
)

// observeBuildHosts lists each reachable host's job containers, probing the
// hosts in parallel; a host that does not answer is left out.
func (f *Fleet) observeBuildHosts(ctx context.Context, now time.Time) map[string][]sched.Container {
	s := &f.sched
	out := map[string][]sched.Container{}
	var mu sync.Mutex
	over := false         // the tick went on: what comes later is only noted
	var wg sync.WaitGroup // the probes the tick waits for
	var slow []chan struct{}
	busy := f.busyHosts()
	for _, name := range f.buildHostNames() {
		h, _, ok := f.buildHost(name)
		if !ok {
			continue
		}
		s.mu.Lock()
		was, probing := s.down[name], s.probing[name]
		if !probing {
			s.probing[name] = true
		}
		s.mu.Unlock()
		if probing {
			continue // an earlier tick's is still out
		}
		timeout, ctx := probeTimeout, ctx
		done := wg.Done
		if bh, _ := f.buildHostCfg(name); was && len(bh.Wake) > 0 {
			timeout = downProbeTimeout
			wg.Add(1)
		} else if was { // it hung before: the tick gives all such hosts one short wait; if it answers later, the next waits for it
			ch := make(chan struct{})
			slow, done, ctx = append(slow, ch), func() { close(ch) }, f.bgCtx() // it outlives the tick
		} else {
			wg.Add(1)
		}
		go func() {
			defer done()
			c, cancel := context.WithTimeout(ctx, timeout)
			cs, err := s.hosts.Containers(c, h)
			if err != nil && errors.Is(c.Err(), context.DeadlineExceeded) {
				err = noAnswer{timeout}
			}
			cancel()
			s.mu.Lock()
			delete(s.probing, name)
			s.down[name] = err != nil
			// Down at two probes in a row: EnsureHost wakes it without a ping.
			s.stopped[name] = err != nil && was
			if s.stopped[name] && ctx.Err() == nil {
				s.away[name] = now
			}
			if err == nil {
				s.seen[name] = now
				delete(s.failing, name)
			} else if s.failing[name].IsZero() && ctx.Err() == nil {
				s.failing[name] = now
			}
			s.mu.Unlock()
			if err != nil {
				if ctx.Err() != nil {
					return // the tick ended first: this says nothing about the host
				}
				n := f.probeNote(name, err, busy[name])
				switch changed := s.noteHost(s.probe, name, n); {
				case !changed:
				case n.asleep:
					f.Log("build host %s is asleep: it wakes on demand", name)
				case n.kind == "other":
					f.Log("build host %s does not answer: %s", name, n.text)
				default:
					f.Log("build host %s: %s", name, n.text)
				}
				return
			}
			s.noteHost(s.probe, name, hostNote{})
			if was {
				f.Log("build host %s answers again", name)
			}
			mu.Lock()
			if !over {
				out[name] = cs
			}
			mu.Unlock()
		}()
	}
	limit := time.NewTimer(f.downWait)
	defer limit.Stop()
wait:
	for _, ch := range slow {
		select {
		case <-ch:
		case <-limit.C:
			break wait
		case <-ctx.Done():
			break wait
		}
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	over = true
	return out
}

// sweepBuildHosts removes the job dirs and env files of jobs no longer open: what a crash or a failed cleanup left
// behind. It lists and removes them beside the tick, which waits for no host. It takes at most sweepMax of a host at a
// time, and looks again after sweepPause when there are more or the list failed, else after sweepEvery. One that cannot
// be removed is tried again a day later.
func (f *Fleet) sweepBuildHosts(observed map[string][]sched.Container) {
	s := &f.sched
	for _, name := range f.buildHostNames() {
		if _, reached := observed[name]; !reached {
			continue
		}
		h, sc, ok := f.buildHost(name)
		if !ok {
			continue
		}
		now := s.clock()
		s.mu.Lock()
		wait := s.clears[name] || now.Before(s.swept[name])
		if !wait {
			s.clears[name] = true
		}
		s.mu.Unlock()
		if wait {
			continue
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer func() {
				s.mu.Lock()
				delete(s.clears, name)
				s.mu.Unlock()
			}()
			f.clearJobs(h, sc, f.leftJobs(h, sc))
		}()
	}
}

// leftJobs lists the ended jobs that left files on h and are to be removed now, and notes when to look again.
func (f *Fleet) leftJobs(h sched.Host, sc sched.Config) []string {
	s := &f.sched
	c, cancel := context.WithTimeout(s.halt, 2*time.Minute)
	ids, err := s.hosts.JobFiles(c, h, sc)
	cancel()
	if s.halted() {
		return nil // cut short by fleetd's own stop
	}
	now := s.clock()
	if err != nil {
		if n := f.hostError(h.Name, err); s.noteHost(s.sweep, h.Name, n) {
			f.Log("build host %s: list job files: %s", h.Name, n.text)
		}
		s.mu.Lock()
		s.swept[h.Name] = now.Add(sweepPause)
		s.mu.Unlock()
		return nil
	}
	s.noteHost(s.sweep, h.Name, hostNote{})
	var old []string
	for _, id := range ids {
		// Only what this fleetd left here: the machine may be another fleetd's too.
		if j, err := f.db.GetJob(id); err != nil || !j.Done() || j.Host != h.Name {
			continue
		}
		s.mu.Lock()
		_, live := s.live[id] // its runner still cleans up
		tried, failed := s.stuck[h.Name+"/"+id]
		s.mu.Unlock()
		if !live && (!failed || now.Sub(tried) >= stuckAgain) {
			old = append(old, id)
		}
	}
	next := sweepEvery
	if len(old) > sweepMax {
		old, next = old[:sweepMax], sweepPause
	}
	s.mu.Lock()
	s.swept[h.Name] = now.Add(next)
	s.mu.Unlock()
	return old
}

// clearJobs removes what the ended jobs ids left on h, one after another.
func (f *Fleet) clearJobs(h sched.Host, sc sched.Config, ids []string) {
	s := &f.sched
	for _, id := range ids {
		if s.halted() {
			return
		}
		c, cancel := context.WithTimeout(s.halt, 2*time.Minute)
		err := s.hosts.Cleanup(c, h, sc, id)
		cancel()
		if s.halted() {
			return // cut short by fleetd's own stop
		}
		key := h.Name + "/" + id
		s.mu.Lock()
		if err != nil {
			s.stuck[key] = s.clock()
		} else {
			delete(s.stuck, key)
		}
		s.mu.Unlock()
		if err != nil {
			f.notCleared(h.Name, id, err)
		}
	}
}

// notCleared logs that a job's files are still on a build host, once a day for each job.
func (f *Fleet) notCleared(host, id string, err error) {
	s := &f.sched
	now, key := s.clock(), host+"/"+id
	s.mu.Lock()
	maps.DeleteFunc(s.named, func(_ string, at time.Time) bool { return now.Sub(at) >= stuckAgain })
	_, said := s.named[key]
	if !said {
		s.named[key] = now
	}
	s.mu.Unlock()
	if !said {
		f.Log("job %s: cleanup on %s: %v", id, host, err)
	}
}

// reapJobs acts on sched.Reconcile: containers fleetd has no live job for
// are removed, jobs past their timeout are stopped, and placed jobs whose
// container is gone are lost. A job fleetd still runs is its runner's to end;
// one whose runner is gone (fleetd restarted) is followed again when it has a
// container, and is takeOver's when not. It returns the jobs still open.
func (f *Fleet) reapJobs(ctx context.Context, jobs []ledger.Job, observed map[string][]sched.Container, now time.Time) []ledger.Job {
	s := &f.sched
	var sj []sched.Job
	byID := map[string]ledger.Job{}
	for _, j := range jobs {
		sj = append(sj, toSched(j))
		byID[j.ID] = j
	}
	ended, given := map[string]bool{}, map[string]string{} // given: why a job without a runner is given up now
	sc0 := f.schedConfig()
	s.mu.Lock()
	acts, misses := sched.Reconcile(sc0, sj, observed, now, s.misses)
	s.misses = misses
	// A followed job whose container shows up alive is no orphan.
	for id := range s.orphan {
		j, ok := byID[id]
		alive := ok && slices.ContainsFunc(observed[j.Host], func(c sched.Container) bool { return c.Job == id && c.Alive() })
		if !ok || !s.follow[id] || alive {
			delete(s.orphan, id)
		}
	}
	s.mu.Unlock()
	for _, a := range acts {
		h, sc, ok := f.buildHost(a.Host)
		if !ok {
			continue
		}
		s.mu.Lock()
		cancel, live := s.live[a.Job]
		s.mu.Unlock()
		if a.Kind != sched.ActKill && !live && !f.jobStill(byID[a.Job]) {
			continue // its runner ended it or put it back meanwhile
		}
		switch a.Kind {
		case sched.ActKill:
			if _, open := byID[a.Job]; live && !open {
				continue // it has its result, and its runner is cleaning up
			}
			f.Log("build host %s: removing container %s of job %s: %s", a.Host, a.Container, a.Job, a.Reason)
			if err := s.hosts.Kill(ctx, h, a.Container); err != nil {
				f.Log("build host %s: remove %s: %v", a.Host, a.Container, err)
			}
			if sched.ValidID(a.Job) {
				if err := s.hosts.Cleanup(ctx, h, sc, a.Job); err != nil {
					f.notCleared(a.Host, a.Job, err)
				}
			}
			f.event("", "fleet.job.reaped", "", map[string]string{"job": a.Job, "host": a.Host, "reason": a.Reason})
		case sched.ActTimeout:
			if live {
				s.mu.Lock()
				ending := s.ending[a.Job]
				s.mu.Unlock()
				if !ending {
					cancel(errJobTimedOut)
				}
				continue
			}
			if _, reached := observed[a.Host]; reached {
				given[a.Job] = a.Reason
				continue // below, with what its host still has of it
			}
			if err := s.hosts.Cleanup(ctx, h, sc, a.Job); err != nil {
				f.notCleared(a.Host, a.Job, err)
			}
			if f.endJob(a.Job, ledger.JobTimeout, nil, a.Reason, now) == nil {
				f.event(byID[a.Job].Agent, "fleet.job.timeout", "", map[string]string{"job": a.Job, "error": a.Reason})
			}
			ended[a.Job] = true
		case sched.ActOrphaned:
			if live {
				// A runner may be stuck on a container that is gone: after a grace, it is told so.
				s.mu.Lock()
				following := s.follow[a.Job]
				since, seen := s.orphan[a.Job]
				if following && !seen {
					s.orphan[a.Job], since = now, now
				}
				s.mu.Unlock()
				if following && now.Sub(since) >= f.cfg.Compute.OrphanGrace {
					f.Log("job %s: %s; its runner is stopped", a.Job, a.Reason)
					cancel(errJobLost)
				}
				continue
			}
			given[a.Job] = a.Reason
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
		if !f.jobStill(j) {
			keep = keep[:len(keep)-1]
			continue
		}
		if _, ok := f.buildHostCfg(j.Host); !ok && j.Host != "" { // it left while no runner had the job, as over a restart
			keep = keep[:len(keep)-1]
			if f.rerunJob(j, now) {
				j.State, j.Host, j.Started, j.Queued = ledger.JobQueued, "", time.Time{}, now
				keep = append(keep, j)
			}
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
		if t, ok := f.temps.get(j.Host); ok && t.draining { // stopped with its host, by a fleetd that stopped before it said so
			keep = keep[:len(keep)-1]
			if h, sc, ok := f.buildHost(j.Host); ok {
				_ = s.hosts.Cleanup(ctx, h, sc, j.ID)
			}
			f.rerunJob(j, now) // placed again at the next tick
			continue
		}
		if !f.takeOver(ctx, j, given[j.ID], now) {
			keep = keep[:len(keep)-1]
		}
	}
	return keep
}

// takeOver settles a job that an earlier fleetd left without a runner and that cannot be followed. One that was running
// and has no container ended while that fleetd cleaned up: its result is what it recorded on the host. One that was
// starting goes back into the queue, once, but only when the ledger says that its command was never given to docker: a
// command is not run twice. While the host does not answer the job stays open, until the reaper gives it up (why). It
// reports whether the job is still as it was.
func (f *Fleet) takeOver(ctx context.Context, j ledger.Job, why string, now time.Time) bool {
	s := &f.sched
	h, sc, ok := f.buildHost(j.Host)
	if !ok || s.halted() {
		return true
	}
	ctx, done := context.WithTimeout(ctx, 2*time.Minute)
	defer done()
	cleanup := func() error {
		err := s.hosts.Cleanup(ctx, h, sc, j.ID)
		if err != nil {
			f.notCleared(j.Host, j.ID, err)
		}
		return err
	}
	end := func(state string, code *int, msg string) {
		if err := f.endJobIf(j.ID, []string{j.State}, state, code, msg, now); err == nil {
			f.event(j.Agent, "fleet.job."+state, "", map[string]any{"job": j.ID, "host": j.Host, "exit": code, "error": clip(f.redactSecrets(msg), 300)})
		} else if !errors.Is(err, ledger.ErrJobMoved) {
			f.Log("ledger: job %s: %v", j.ID, err)
			return // its files stay, for the next look
		}
		_ = cleanup()
	}
	if j.State == ledger.JobRunning {
		code, ok, err := s.hosts.Recorded(ctx, h, sc, j.ID)
		switch {
		case ok:
			if l, err := f.db.JobArtifacts(j.ID); err == nil && len(l) == 0 {
				f.collectArtifacts(ctx, j, h, sc)
			}
			state, msg := exitResult(code, f.jobLogPath(j.ID))
			end(state, &code, msg)
		case err != nil && why == "":
			f.Log("job %s: its exit code on %s: %v", j.ID, j.Host, err)
			return true
		case err != nil && f.stopsNow():
			return true
		default:
			end(ledger.JobLost, nil, "its container is gone, and no exit code of it was found: how it ended is not known")
		}
		return false
	}
	// Its container says nothing here: a stop that hits docker too, or the fleetd that stops, can have removed one whose
	// command ran.
	switch {
	case j.Handed == nil:
		end(ledger.JobLost, nil, "fleetd restarted while the job was starting, and the fleetd before it did not note whether the command had been given to docker: it may have run, so it was not run again")
	case *j.Handed:
		end(ledger.JobLost, nil, "fleetd restarted just as it had given the job's command to docker: it may have run, so it was not run again")
	default:
		if cleanup() != nil && why == "" {
			return true // what was shipped goes first
		}
		if s.halted() {
			return true
		}
		ok, err := f.db.RerunJob(j.ID, j.Host, now)
		if err != nil {
			f.Log("ledger: job %s: %v", j.ID, err)
			return true
		}
		if !ok {
			end(ledger.JobLost, nil, "fleetd restarted before the job's command began, and it had been put back in the queue once before")
			return false
		}
		f.Log("job %s: fleetd restarted before its command began; it is queued again", j.ID)
		f.event(j.Agent, "fleet.job.requeued", "", map[string]string{"job": j.ID, "host": j.Host, "why": "fleetd restarted before its command began"})
		f.touch()
	}
	return false
}

// exitResult is what a job that ended by itself came to.
func exitResult(exit int, logPath string) (state, msg string) {
	if exit == 0 {
		return ledger.JobDone, ""
	}
	msg = fmt.Sprintf("exit %d", exit)
	if exit == 128 {
		if log := logTail(logPath, 4<<10); strings.Contains(log[strings.LastIndexByte(log, '\n')+1:], "not a git repository") {
			msg += ": not a git repository: a job's copy has no .git, so its command can use no git"
		}
	}
	return ledger.JobFailed, msg
}

// jobStill reports whether a job is as the tick read it: a runner may have ended it or put it back in the queue since.
func (f *Fleet) jobStill(j ledger.Job) bool {
	cur, err := f.db.GetJob(j.ID)
	return err == nil && cur.State == j.State && cur.Host == j.Host
}

// anyJobOpen reports whether a job is queued or placed.
func (f *Fleet) anyJobOpen() bool {
	js, err := f.db.Jobs(ledger.JobQuery{States: openJobStates, Limit: 1})
	return err != nil || len(js) > 0
}

// stoppedWakeable reports whether a build host counts as stopped and can be woken.
func (f *Fleet) stoppedWakeable(name string) bool {
	bh, ok := f.buildHostCfg(name)
	return ok && !bh.Disabled && len(bh.Wake) > 0 && f.sched.isStopped(name)
}

// wentAway reports whether job j's build host counted as stopped at some time since the job started.
func (f *Fleet) wentAway(j ledger.Job) bool {
	s := &f.sched
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.away[j.Host]
	return ok && at.After(j.Started)
}

const hostTaken = "its build host was taken away or restarted while it ran: how far it got is not known, so it was not run again"

// cutOff reports whether a job's exit code is that of a container that went down with its machine and not of its
// command, whose wrapper records the code. 255 is what docker gives a container it finds dead when it starts; 137 and
// 143 are a kill, which counts only when the host was away.
func (f *Fleet) cutOff(ctx context.Context, j ledger.Job, h sched.Host, sc sched.Config, exit int) bool {
	if exit != 255 && !((exit == 137 || exit == 143) && f.wentAway(j)) {
		return false
	}
	_, ok, err := f.sched.hosts.Recorded(ctx, h, sc, j.ID)
	return err == nil && !ok
}

// placeJobs puts each queued job that fits on a host and starts its runner.
func (f *Fleet) placeJobs(ctx context.Context, jobs []ledger.Job, now time.Time) {
	var active, queue []sched.Job
	byID := map[string]ledger.Job{}
	perHost := map[string]int{}
	// A stopped host has no load, and is woken so that its jobs are settled by what it says once it answers. Until then
	// they stay open: two failed probes may be the network's, and then they still run.
	dead := map[string]bool{}
	for _, j := range jobs {
		byID[j.ID] = j
		if j.State == ledger.JobQueued {
			queue = append(queue, toSched(j))
		} else if dead[j.Host] || f.stoppedWakeable(j.Host) {
			if !dead[j.Host] && f.wake.canWake(j.Host) {
				f.EnsureHost(ctx, j.Host)
			}
			dead[j.Host] = true
		} else {
			active = append(active, toSched(j))
			perHost[j.Host]++
		}
	}
	if len(queue) == 0 {
		f.setWaits(sched.Past{}, nil)
		return
	}
	sc := f.schedConfig()
	hosts := f.placeHosts(now)
	past := f.jobPast(queue)
	f.setUsual(active, byID)
	f.setUsual(queue, byID)
	plan := sched.Place(sc, hosts, active, queue, past, now)
	why := map[string]string{}
	for _, u := range append(plan.Waiting, plan.NeverFits...) {
		why[u.Job] = u.Reason
	}
	f.saveKeeps(past.Keeps, plan.Keeps)
	past.Keeps = plan.Keeps
	defer func() { f.setWaits(past, why) }()
	placed := map[string]bool{}
	for _, p := range plan.Placed {
		if f.placeJob(byID[p.Job], p.Host, perHost, now) {
			placed[p.Job] = true
			j := byID[p.Job]
			j.Host, j.State = p.Host, ledger.JobStarting
			active = append(active, toSched(j))
		}
	}
	// What no host that answers can take now may go to one that is down and
	// can be woken: placed there once EnsureHost says it answers, else queued.
	asleep := map[string]bool{}
	for i, h := range hosts {
		if bh, _ := f.buildHostCfg(h.Name); h.Disabled && !bh.Disabled && len(bh.Wake) > 0 {
			hosts[i].Disabled, asleep[h.Name] = false, true
		}
	}
	// A host whose wake failed is passed over while another has not failed (a
	// stockout in one zone must not hold the queue), and while in its backoff.
	fresh := false
	for n := range asleep {
		if failed, _ := f.wakeFailed(n); !failed {
			fresh = true
		}
	}
	for i, h := range hosts {
		if !asleep[h.Name] {
			continue
		}
		if failed, backoff := f.wakeFailed(h.Name); failed && fresh || backoff {
			hosts[i].Disabled = true
			delete(asleep, h.Name)
		}
	}
	queue = slices.DeleteFunc(queue, func(j sched.Job) bool { return placed[j.ID] })
	if len(asleep) == 0 || len(queue) == 0 {
		return
	}
	up := map[string]bool{}
	for _, p := range sched.Place(sc, hosts, active, queue, past, now).Placed {
		if !asleep[p.Host] || dead[p.Host] { // one with jobs was asked to wake above, and takes more once it was looked at
			continue
		}
		ok, asked := up[p.Host]
		if !asked {
			ok = f.EnsureHost(ctx, p.Host)
			up[p.Host] = ok
			if ok {
				f.sched.mu.Lock()
				f.sched.seen[p.Host], f.sched.down[p.Host], f.sched.stopped[p.Host] = now, false, false
				f.sched.probe[p.Host] = hostNote{}
				f.sched.mu.Unlock()
			}
		}
		if ok {
			f.placeJob(byID[p.Job], p.Host, perHost, now)
		} else {
			why[p.Job] = "waits for " + p.Host + " to wake"
		}
	}
}

// jobPast is what placement needs to know of earlier rounds. It comes from the ledger, so a restart changes nothing.
func (f *Fleet) jobPast(queue []sched.Job) sched.Past {
	past := sched.Past{Served: map[string]time.Time{}}
	for _, j := range queue {
		if _, ok := past.Served[j.Project]; ok || j.Project == "" {
			continue
		}
		at, err := f.db.LastJobStart(j.Project)
		if err != nil {
			f.Log("ledger: last job of %s: %v", j.Project, err)
		}
		past.Served[j.Project] = at
	}
	ks, err := f.db.JobKeeps()
	if err != nil {
		f.Log("ledger: kept build hosts: %v", err)
	}
	for _, k := range ks {
		past.Keeps = append(past.Keeps, sched.Keep(k))
	}
	return past
}

// setUsual fills in how long each job usually takes.
func (f *Fleet) setUsual(js []sched.Job, byID map[string]ledger.Job) {
	for i := range js {
		d, err := f.db.UsualJobTime(byID[js[i].ID])
		if err != nil {
			f.Log("ledger: usual time of job %s: %v", js[i].ID, err)
		}
		js[i].Usual = d
	}
}

// saveKeeps writes the kept build hosts to the ledger when they changed.
func (f *Fleet) saveKeeps(was, is []sched.Keep) {
	if slices.EqualFunc(was, is, func(a, b sched.Keep) bool { return a.Job == b.Job && a.Host == b.Host && a.Since.Equal(b.Since) }) {
		return
	}
	ks := make([]ledger.JobKeep, 0, len(is))
	for _, k := range is {
		ks = append(ks, ledger.JobKeep(k))
	}
	if err := f.db.SetJobKeeps(ks); err != nil {
		f.Log("ledger: kept build hosts: %v", err)
	}
}

// setWaits remembers what the last placement went by and why it left jobs in the queue.
func (f *Fleet) setWaits(past sched.Past, why map[string]string) {
	f.sched.mu.Lock()
	f.sched.past, f.sched.why = past, why
	f.sched.mu.Unlock()
}

// placeJob starts a queued job on host, unless the host is at capacity.max_jobs
// or the job has moved on; it reports whether it did.
func (f *Fleet) placeJob(j ledger.Job, host string, perHost map[string]int, now time.Time) bool {
	f.temps.mu.RLock() // a host that starts to drain waits for this placement, or this one sees it drain
	defer f.temps.mu.RUnlock()
	bh, ok := f.cfg.BuildHosts[host]
	if t, temp := f.temps.m[host]; temp {
		bh, ok = t.BuildHost, !t.draining
	}
	if !ok {
		return false
	}
	if mj := bh.Capacity.MaxJobs; mj > 0 && perHost[host] >= mj {
		return false
	}
	f.sched.mu.Lock()
	_, live := f.sched.live[j.ID]
	f.sched.mu.Unlock()
	if live || f.sched.halted() { // put back in the queue by a runner that is not done yet
		return false
	}
	// Registered first, so a cancel from now on reaches the runner.
	ctx, cancel := f.registerRunner(j.ID)
	st := ledger.JobStarting
	if err := f.db.UpdateJob(j.ID, ledger.JobUpdate{State: &st, Host: &host, Started: &now, Handed: new(bool), If: []string{ledger.JobQueued}}); err != nil {
		f.dropRunner(j.ID, cancel)
		if !errors.Is(err, ledger.ErrJobMoved) {
			f.Log("ledger: job %s: %v", j.ID, err)
		}
		return false
	}
	perHost[host]++
	j.State, j.Host, j.Started = st, host, now
	f.event(j.Agent, "fleet.job.placed", "", map[string]string{"job": j.ID, "host": host})
	f.startRunner(ctx, cancel, j, false)
	return true
}

// placeHosts is the build hosts as placement sees them: one not reached lately takes no new jobs, nor
// one that can be woken and failed its last probe (EnsureHost decides whether to wake it).
func (f *Fleet) placeHosts(now time.Time) []sched.Host {
	s := &f.sched
	s.mu.Lock()
	seen, down := copyMap(s.seen), copyMap(s.down)
	s.mu.Unlock()
	var hosts []sched.Host
	for _, name := range f.buildHostNames() {
		h, _, _ := f.buildHost(name)
		bh, _ := f.buildHostCfg(name)
		_, temp := f.temps.get(name)
		if at, ok := seen[name]; !ok || down[name] && (temp || len(bh.Wake) > 0) || now.Sub(at) > f.cfg.Compute.Every*3+time.Minute {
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
	sc := f.schedConfig()
	hosts := f.placeHosts(now)
	s.mu.Lock()
	alerts, next := sched.Pressure(sc, hosts, active, queue, s.past, now, s.prev)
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
	ctx, cancel := f.registerRunner(j.ID)
	if s := &f.sched; attach && s.overdue(j) { // known before the next tick, which would tell it that its time is over
		s.mu.Lock()
		s.ending[j.ID] = true
		s.mu.Unlock()
	}
	f.startRunner(ctx, cancel, j, attach)
}

// overdue reports whether a running job is past its time limit.
func (s *schedState) overdue(j ledger.Job) bool {
	return j.Timeout > 0 && !j.Started.IsZero() && s.clock().Sub(j.Started) >= j.Timeout
}

// registerRunner makes a job live: CancelJob and the reaper stop it through its context from now on.
func (f *Fleet) registerRunner(id string) (context.Context, context.CancelCauseFunc) {
	s := &f.sched
	ctx, cancel := context.WithCancelCause(context.Background())
	s.mu.Lock()
	s.live[id] = cancel
	s.mu.Unlock()
	return ctx, cancel
}

func (f *Fleet) dropRunner(id string, cancel context.CancelCauseFunc) {
	s := &f.sched
	s.mu.Lock()
	delete(s.live, id)
	delete(s.follow, id)
	delete(s.ending, id)
	delete(s.orphan, id)
	delete(s.moving, id)
	s.mu.Unlock()
	cancel(nil)
}

func (f *Fleet) startRunner(ctx context.Context, cancel context.CancelCauseFunc, j ledger.Job, attach bool) {
	s := &f.sched
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer f.dropRunner(j.ID, cancel)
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
	var skipped []string
	cleanup := func(ctx context.Context) {
		if err := s.hosts.Cleanup(ctx, h, sc, j.ID); err != nil {
			f.notCleared(j.Host, j.ID, err)
		}
	}
	fail := func(state, msg string) {
		left := state != ledger.JobCancelled && state != ledger.JobTimeout && f.hostLeft(ctx, j.ID, h, 0)
		limit := 2 * time.Minute
		if left {
			limit = hostGoneStop
		}
		bg, done := context.WithTimeout(context.Background(), limit)
		defer done()
		if left {
			cleanup(bg)
			f.rerunJob(j, s.clock())
			return
		}
		if context.Cause(ctx) == errJobCancelled { // told so while its host was looked at
			state, msg = ledger.JobCancelled, "cancelled"
		}
		if err := f.endJob(j.ID, state, nil, msg, s.clock()); err == nil {
			f.event(j.Agent, "fleet.job."+state, "", map[string]string{"job": j.ID, "error": clip(f.redactSecrets(msg), 300)})
		} else if !errors.Is(err, ledger.ErrJobMoved) {
			f.Log("ledger: job %s: %v", j.ID, err)
			return
		}
		cleanup(bg) // after its result: a stop in between leaves a container to remove, not a job to lose
	}
	stopped := func() (string, string, bool) {
		switch context.Cause(ctx) {
		case errJobCancelled:
			return ledger.JobCancelled, "cancelled", true
		case errJobTimedOut:
			return ledger.JobTimeout, fmt.Sprintf("ran past its %s timeout", j.Timeout), true
		case errJobLost:
			return ledger.JobLost, "its container went away while fleetd followed it", true
		case errHostGone:
			return ledger.JobLost, errHostGone.Error(), true
		}
		return "", "", false
	}
	// Every secret is read once, here: a job whose log could not be redacted does not run.
	red, err := f.secretRedactor()
	if err != nil {
		fail(ledger.JobFailed, "secrets: cannot read them to redact the job's log: "+err.Error())
		return
	}
	if !attach {
		if st, msg, ok := stopped(); ok { // cancelled as it was placed
			fail(st, msg)
			return
		}
		env, err := f.jobEnvFile(ctx, j)
		if err != nil {
			fail(ledger.JobFailed, "secrets: "+err.Error())
			return
		}
		image := f.cfg.Compute.Image
		var sh shipped
		sh, err = s.hosts.Ship(ctx, j.Agent, j.Dir, h, sc, j.ID, image)
		mounts, skipped = sh.Mounts, sh.Skipped
		if err == nil {
			err = s.hosts.Start(ctx, h, sc, toSched(j), image, mounts, env, func() error {
				if s.halted() {
					return errors.New("fleetd stops")
				}
				yes := true
				return f.db.UpdateJob(j.ID, ledger.JobUpdate{Handed: &yes, If: []string{ledger.JobStarting}})
			})
		}
		clear(env)
		if errors.Is(err, errPrivateCode) && f.keepPrivate(ctx, j) {
			return
		}
		if err != nil {
			if st, msg, ok := stopped(); ok {
				fail(st, msg)
			} else if f.stopsNow() {
				f.Log("job %s: fleetd stops while it starts: %v", j.ID, err)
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
		// Followed from before the ledger says it runs: the reaper that reads it as running counts from its first look.
		s.mu.Lock()
		s.follow[j.ID] = true
		s.mu.Unlock()
		err = f.db.UpdateJob(j.ID, ledger.JobUpdate{State: &st, Started: &now, LogPath: &logPath, CacheHit: &hit,
			Repo: &sh.From.Repo, Commit: &sh.From.Commit, Clean: sh.From.Clean, Held: sh.From.Held, NotCompared: &sh.From.NotCompared, If: []string{ledger.JobStarting}})
		if errors.Is(err, ledger.ErrJobMoved) { // ended meanwhile: its container must not run on
			bg, done := context.WithTimeout(context.Background(), 2*time.Minute)
			cleanup(bg)
			done()
			return
		}
		if err != nil {
			f.Log("ledger: job %s: %v", j.ID, err)
		}
		j.Started = now
		f.touch()
	}

	// A time limit that passed while no fleetd ran: the container is stopped but stays until its log is read.
	s.mu.Lock()
	late := s.ending[j.ID]
	s.mu.Unlock()
	overdue := false
	if late {
		c, done := context.WithTimeout(ctx, probeTimeout)
		stopped, err := s.hosts.Stop(c, h, j.ID)
		done()
		if err != nil {
			f.Log("job %s: stop on %s: %v", j.ID, j.Host, err)
			fail(ledger.JobTimeout, fmt.Sprintf("ran past its %s timeout; what it wrote while fleetd was away could not be read", j.Timeout))
			return
		}
		overdue = stopped // else it had ended by itself, and has its result
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		fail(ledger.JobFailed, "log: "+err.Error())
		return
	}
	// A followed container's log comes again from its start.
	lf, err := openJobLog(logPath, f.cfg.Compute.MaxJobLog)
	if err != nil {
		fail(ledger.JobFailed, "log: "+err.Error())
		return
	}
	if len(skipped) > 0 {
		io.WriteString(lf, red.Redact("fleet: not shipped (compute.ship_deny): "+strings.Join(skipped, ", "))+"\n")
	}
	runCtx, stop := ctx, context.CancelFunc(func() {})
	if late {
		runCtx, stop = context.WithTimeout(ctx, 10*time.Minute) // it runs no more: this is for its log
	} else if j.Timeout > 0 {
		left := j.Timeout
		if !j.Started.IsZero() {
			left -= s.clock().Sub(j.Started)
		}
		runCtx, stop = context.WithTimeoutCause(ctx, max(left, 0), errJobTimedOut)
	}
	stdout, stderr := &redactWriter{w: lf, r: red}, &redactWriter{w: lf, r: red}
	s.mu.Lock()
	s.follow[j.ID] = true
	s.mu.Unlock()
	exit, ferr := s.hosts.Follow(runCtx, h, sc, j.ID, stdout, stderr)
	s.mu.Lock()
	delete(s.follow, j.ID)
	s.mu.Unlock()
	timedOut := overdue || errors.Is(context.Cause(runCtx), errJobTimedOut)
	stop()
	stdout.Flush()
	stderr.Flush()
	lf.Close()

	if ferr != nil && !timedOut && context.Cause(ctx) == nil && f.stopsNow() {
		f.Log("job %s: fleetd stops while it runs: %v", j.ID, ferr)
		return // the next fleetd follows it, or reads what it recorded
	}
	// A job that ended by itself has its result, whatever became of the host since.
	if cause := context.Cause(ctx); !timedOut && cause != errJobCancelled && cause != errJobLost && (ferr != nil || exit != 0) && f.hostLeft(ctx, j.ID, h, exit) {
		bg, done := context.WithTimeout(context.Background(), hostGoneStop)
		defer done()
		if err := s.hosts.Kill(bg, h, sched.ContainerName(j.ID)); err != nil {
			f.Log("job %s: kill on %s: %v", j.ID, j.Host, err)
		}
		cleanup(bg)
		f.rerunJob(j, s.clock())
		return
	}
	cause := context.Cause(ctx)
	bg, done := context.WithTimeout(context.Background(), 10*time.Minute)
	defer done()
	state, msg := ledger.JobDone, ""
	var code *int
	switch {
	case timedOut:
		state, msg = ledger.JobTimeout, fmt.Sprintf("ran past its %s timeout", j.Timeout)
	case cause == errJobCancelled:
		state, msg = ledger.JobCancelled, "cancelled"
	case cause == errJobLost:
		state, msg = ledger.JobLost, "its container went away while fleetd followed it"
		if f.wentAway(j) {
			msg = hostTaken
		}
	case ferr != nil && f.wentAway(j):
		state, msg = ledger.JobLost, hostTaken+" ("+ferr.Error()+")"
	case ferr != nil:
		state, msg = ledger.JobFailed, ferr.Error()
	case f.cutOff(bg, j, h, sc, exit):
		state, msg = ledger.JobLost, hostTaken
	default:
		code = &exit
		state, msg = exitResult(exit, logPath)
	}
	if state == ledger.JobTimeout || state == ledger.JobCancelled || state == ledger.JobLost {
		// Stopped before it ended: the container goes before anything is read back.
		if err := s.hosts.Kill(bg, h, sched.ContainerName(j.ID)); err != nil {
			f.Log("job %s: kill on %s: %v", j.ID, j.Host, err)
		}
	}
	if state != ledger.JobCancelled && state != ledger.JobLost {
		f.collectArtifacts(bg, j, h, sc)
	}
	if code != nil {
		f.saveCaches(bg, j, h, sc, mounts) // sched saves only after a good install
	}
	// The result first: a fleetd that stops in between leaves a container to remove, not a job to lose.
	if err := f.endJob(j.ID, state, code, msg, s.clock()); err == nil {
		f.event(j.Agent, "fleet.job."+state, "", map[string]any{"job": j.ID, "exit": code})
	} else if !errors.Is(err, ledger.ErrJobMoved) {
		f.Log("ledger: job %s: %v", j.ID, err)
		return // its container stays, and is read again
	}
	cleanup(bg)
}

// redactWriter redacts one stream on its way to w. It holds back what could
// still begin a secret, so one split across writes is still caught, and the
// end of a line not yet ended, so stdout and stderr sharing w interleave by
// whole lines; a line past maxHeldLine goes out unended. Flush writes the rest.
type redactWriter struct {
	w   io.Writer
	r   *redactor
	buf []byte
}

// maxHeldLine is the most of an unended line a stream holds back.
const maxHeldLine = 16 << 10

func (rw *redactWriter) Write(p []byte) (int, error) {
	rw.buf = append(rw.buf, p...)
	end := bytes.LastIndexByte(rw.buf, '\n') + 1
	if len(rw.buf)-end > maxHeldLine {
		end = len(rw.buf)
	}
	if end == 0 {
		return len(p), nil
	}
	out, n := rw.r.cut(rw.buf[:end], false)
	if n > 0 {
		rw.buf = append(rw.buf[:0], rw.buf[n:]...)
		if _, err := rw.w.Write(out); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// Flush writes what is held back.
func (rw *redactWriter) Flush() {
	if len(rw.buf) > 0 {
		out, _ := rw.r.cut(rw.buf, true)
		rw.w.Write(out)
		rw.buf = rw.buf[:0]
	}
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
