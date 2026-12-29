package daemon

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// fakeHosts is a build host that runs nothing: a job's container exists from
// Start until Cleanup, and its exit code is 3 when its command says fail.
type fakeHosts struct {
	mu         sync.Mutex
	calls      []string
	containers map[string][]sched.Container
	down       bool
	hold       chan struct{} // when set, Follow waits for it (or the job's end)
	files      map[string]string
	src, stage string            // Ship packs src (the worktree, here) and untars it into stage
	shipped    []string          // what the last Ship unpacked
	env        map[string]string // each job's env file, as Start got it
	say        string            // Follow writes this to the log too
	exit       int               // Follow ends with it, when it is not 0
	recorded   map[string]int    // the exit codes the jobs' wrappers recorded
	jobFiles   []string          // what JobFiles finds
	fetchMax   int64             // the last Fetch's maxBytes
	fetchMaxes []int64           // every Fetch's maxBytes
	fetchErr   error             // Fetch fails with it, after writing its files
}

func newFakeHosts() *fakeHosts { return &fakeHosts{containers: map[string][]sched.Container{}} }

func (h *fakeHosts) log(s string) { h.mu.Lock(); h.calls = append(h.calls, s); h.mu.Unlock() }

func (h *fakeHosts) did(prefix string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, c := range h.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (h *fakeHosts) Ship(ctx context.Context, agent, dir string, host sched.Host, _ sched.Config, id, _ string) (shipped, error) {
	h.log("ship " + id + " " + agent + ":" + dir + " " + host.Name)
	if h.src == "" {
		return shipped{}, nil
	}
	stage := filepath.Join(h.stage, id)
	if err := os.MkdirAll(stage, 0o700); err != nil {
		return shipped{}, err
	}
	u, err := unpack(stage, untarLimits{MaxBytes: 1 << 20, MaxFiles: 100, Deny: config.DefaultShipDeny}, packLocal(ctx, packArgs(h.src, nil)))
	if err != nil {
		return shipped{}, err
	}
	var got []string
	_ = filepath.WalkDir(stage, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(stage, p)
			got = append(got, filepath.ToSlash(rel))
		}
		return nil
	})
	h.mu.Lock()
	h.shipped = got
	h.mu.Unlock()
	return shipped{Skipped: u.Skipped}, nil
}

func (h *fakeHosts) Start(_ context.Context, host sched.Host, sc sched.Config, j sched.Job, _ string, _ []sched.CacheMount, env []byte, handed func() error) error {
	if err := handed(); err != nil {
		return err
	}
	h.log("start " + j.ID + " " + strings.Join(j.Cmd, " "))
	h.mu.Lock()
	if h.env == nil {
		h.env = map[string]string{}
	}
	h.env[j.ID] = string(env)
	h.containers[host.Name] = append(h.containers[host.Name], sched.Container{ID: "c-" + j.ID, Job: j.ID, Task: j.Task, Agent: j.Agent, State: "running", Owner: sc.OwnerOn(host.Name)})
	h.mu.Unlock()
	return nil
}

func (h *fakeHosts) Follow(ctx context.Context, host sched.Host, _ sched.Config, id string, w, _ io.Writer) (int, error) {
	io.WriteString(w, "building "+id+"\n"+h.say)
	if h.hold != nil {
		select {
		case <-h.hold:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.exit != 0 {
		return h.exit, nil
	}
	for _, c := range h.calls {
		if strings.HasPrefix(c, "start "+id+" ") && strings.Contains(c, "fail") {
			return 3, nil
		}
	}
	return 0, nil
}

func (h *fakeHosts) Fetch(_ context.Context, _ sched.Host, _ sched.Config, id, dest string, maxBytes int64) error {
	h.log("fetch " + id)
	h.mu.Lock()
	h.fetchMax = maxBytes
	h.fetchMaxes = append(h.fetchMaxes, maxBytes)
	fail := h.fetchErr
	h.mu.Unlock()
	for name, body := range h.files {
		p := filepath.Join(dest, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			return err
		}
	}
	return fail
}

func (h *fakeHosts) SaveCache(context.Context, sched.Host, sched.Config, string, sched.CacheMount) (int64, error) {
	return 1, nil
}

func (h *fakeHosts) Evict(context.Context, sched.Host, sched.Config, []sched.CacheEntry) error {
	return nil
}

func (h *fakeHosts) Cleanup(_ context.Context, host sched.Host, _ sched.Config, id string) error {
	h.log("cleanup " + id)
	h.mu.Lock()
	defer h.mu.Unlock()
	var keep []sched.Container
	for _, c := range h.containers[host.Name] {
		if c.Job != id {
			keep = append(keep, c)
		}
	}
	h.containers[host.Name] = keep
	return nil
}

func (h *fakeHosts) Containers(_ context.Context, host sched.Host) ([]sched.Container, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.down {
		return nil, errors.New("build host does not answer")
	}
	return append([]sched.Container(nil), h.containers[host.Name]...), nil
}

func (h *fakeHosts) JobFiles(context.Context, sched.Host, sched.Config) ([]string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.jobFiles, nil
}

// find is a job's container on host, nil when it has none.
func (h *fakeHosts) find(host, id string) *sched.Container {
	for i, c := range h.containers[host] {
		if c.Job == id {
			return &h.containers[host][i]
		}
	}
	return nil
}

func (h *fakeHosts) Stop(_ context.Context, host sched.Host, id string) (bool, error) {
	h.log("stop " + id)
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.find(host.Name, id)
	if c == nil {
		return false, errors.New("No such container")
	}
	was := c.State
	c.State = "exited"
	return was == "running", nil
}

func (h *fakeHosts) Recorded(_ context.Context, _ sched.Host, _ sched.Config, id string) (int, bool, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	code, ok := h.recorded[id]
	return code, ok, nil
}

func (h *fakeHosts) Kill(_ context.Context, host sched.Host, container string) error {
	h.log("kill " + container)
	h.mu.Lock()
	defer h.mu.Unlock()
	var keep []sched.Container
	for _, c := range h.containers[host.Name] {
		if c.ID != container && sched.ContainerName(c.Job) != container {
			keep = append(keep, c)
		}
	}
	h.containers[host.Name] = keep
	return nil
}

// jobFleet is a fleet with one build host, build-1, on a fake, and agent-03 on task T1.
func jobFleet(t *testing.T, edit func(*config.Config)) (*Fleet, *fakeHosts, *outbox) {
	t.Helper()
	f, _, out := newFleet(t)
	f.cfg.BuildHosts = map[string]config.BuildHost{"build-1": {Exec: []string{"docker", "--context", "build-1"}, SSH: "fleetbuild@build-1",
		Capacity: config.Capacity{CPU: 8, MemGB: 16, DiskGB: 100}, JobRoot: "/var/tmp/fleet-jobs", CacheDir: "/var/cache/fleet-deps"}}
	f.cfg.Compute = config.Compute{Image: "fleet-image", Default: config.Capacity{CPU: 2, MemGB: 4, DiskGB: 10},
		MaxJob: config.Capacity{CPU: 8, MemGB: 16, DiskGB: 100}, Timeout: time.Hour, MaxTimeout: 6 * time.Hour,
		QueueTimeout: 2 * time.Hour, AlertAfter: 10 * time.Minute, PerAgent: 2, Every: 5 * time.Second,
		ArtifactsDir: filepath.Join(f.cfg.StateDir, "artifacts"), KeepArtifacts: 14 * 24 * time.Hour, KeepLogs: 7 * 24 * time.Hour,
		MaxArtifactBytes: 1 << 20}
	if edit != nil {
		edit(f.cfg)
	}
	hosts := newFakeHosts()
	hosts.src, hosts.stage = t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(hosts.src, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.sched.hosts, f.stopLook = hosts, time.Millisecond
	f.sched.clock = func() time.Time { return t0 }
	if err := f.Assign(context.Background(), "agent-03", "T1", "operator", "", t0); err != nil {
		t.Fatal(err)
	}
	return f, hosts, out
}

func submit(t *testing.T, f *Fleet, r fleetapi.JobRequest, now time.Time) *fleetapi.Job {
	t.Helper()
	if r.From == "" {
		r.From = "agent-03"
	}
	if r.Dir == "" {
		r.Dir = "/work/wt/shop"
	}
	j, err := f.SubmitJob(context.Background(), r, now)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func jobState(t *testing.T, f *Fleet, id string) *fleetapi.Job {
	t.Helper()
	j, err := f.JobInfo(id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestAJobIsQueuedPlacedRunAndDone(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	if err := f.db.SetTaskPlan("T1", "shop", "m1", "api"); err != nil {
		t.Fatal(err)
	}
	j := submit(t, f, fleetapi.JobRequest{Kind: "test", Cmd: "go test ./..."}, t0)
	if j.State != ledger.JobQueued || j.Task != "T1" || j.Project != "shop" || j.CPU != 2 || j.MemGB != 4 {
		t.Fatalf("submitted: %+v", j)
	}

	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()

	got := jobState(t, f, j.ID)
	if got.State != ledger.JobDone || got.Host != "build-1" || got.ExitCode == nil || *got.ExitCode != 0 {
		t.Fatalf("after the run: %+v", got)
	}
	for _, step := range []string{"ship " + j.ID + " agent-03:/work/wt/shop build-1", "start " + j.ID + " bash -c go test ./...", "cleanup " + j.ID} {
		if hosts.did(step) != 1 {
			t.Errorf("no %q in %v", step, hosts.calls)
		}
	}
	text, next, err := f.JobLog(j.ID, "", 0)
	if err != nil || text != "building "+j.ID+"\n" || next != int64(len(text)) {
		t.Errorf("log: %q %d %v", text, next, err)
	}
	if rest, _, _ := f.JobLog(j.ID, "", next); rest != "" {
		t.Errorf("log after its end: %q", rest)
	}
	board, err := f.JobBoard(fleetapi.JobQuery{Project: "shop"})
	if err != nil || len(board.Hosts) != 1 || !board.Hosts[0].Reachable || len(board.Jobs) != 1 {
		t.Fatalf("board: %+v %v", board, err)
	}
}

// Git's 128 for want of a .git reads like a failed test: the job says what it was, and stays failed.
func TestAJobThatRanGitSaysTheCopyHasNone(t *testing.T) {
	t.Parallel()
	const git = "fatal: not a git repository (or any of the parent directories): .git\n"
	for name, c := range map[string]struct {
		exit int
		say  string
		want bool
	}{
		"git at the end":     {128, "15 passed\n" + git, true},
		"another 128":        {128, git + "fatal: bad revision\n", false},
		"another exit":       {1, git, false},
		"git did not matter": {0, git, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, hosts, _ := jobFleet(t, nil)
			hosts.exit, hosts.say = c.exit, c.say
			j := submit(t, f, fleetapi.JobRequest{Cmd: "make test && git status --short"}, t0)
			f.tickJobs(context.Background(), t0.Add(time.Second))
			f.sched.wg.Wait()
			got := jobState(t, f, j.ID)
			if (got.State == ledger.JobFailed) != (c.exit != 0) || got.ExitCode == nil || *got.ExitCode != c.exit || strings.Contains(got.Error, "has no .git") != c.want {
				t.Errorf("%+v", got)
			}
		})
	}
}

func TestAFailedJobCarriesItsExitCodeAndLogTail(t *testing.T) {
	t.Parallel()
	f, _, _ := jobFleet(t, nil)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make fail"}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()
	got := jobState(t, f, j.ID)
	if got.State != ledger.JobFailed || got.ExitCode == nil || *got.ExitCode != 3 || !strings.Contains(got.Error, "building "+j.ID) {
		t.Fatalf("failed job: %+v", got)
	}
}

func TestAJobThatFindsNoRoomFailsAfterTheQueueTimeout(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	hosts.down = true
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Hour))
	if got := jobState(t, f, j.ID); got.State != ledger.JobQueued {
		t.Fatalf("after an hour: %+v", got)
	}
	f.tickJobs(context.Background(), t0.Add(2*time.Hour))
	got := jobState(t, f, j.ID)
	if got.State != ledger.JobFailed || !strings.Contains(got.Error, "no build host had room") {
		t.Fatalf("after the queue timeout: %+v", got)
	}
	if hosts.did("ship") != 0 {
		t.Errorf("a job was shipped to a host that does not answer: %v", hosts.calls)
	}
}

func TestTheOperatorIsToldOnceWhenAJobWaitsForCapacity(t *testing.T) {
	t.Parallel()
	f, hosts, out := jobFleet(t, nil)
	hosts.down = true
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make", CPU: 6}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Minute))
	if len(out.alerts) != 0 {
		t.Fatalf("alerted before alert_after: %v", out.alerts)
	}
	for _, m := range []time.Duration{10, 11, 20, 40, 90} {
		f.tickJobs(context.Background(), t0.Add(m*time.Minute))
	}
	if len(out.alerts) != 1 {
		t.Fatalf("alerts: %v", out.alerts)
	}
	if a := out.alerts[0]; !strings.Contains(a, j.ID) || !strings.Contains(a, "add a VM") {
		t.Errorf("alert: %q", a)
	}
}

func TestContainersOfJobsFleetdDoesNotKnowAreReaped(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	hosts.containers["build-1"] = []sched.Container{{ID: "c-ghost", Job: "j-ghost", State: "running", Owner: f.schedConfig().OwnerOn("build-1")}}
	f.tickJobs(context.Background(), t0)
	if hosts.did("kill c-ghost") != 1 {
		t.Fatalf("calls: %v", hosts.calls)
	}
	if cs, _ := hosts.Containers(context.Background(), sched.Host{Name: "build-1"}); len(cs) != 0 {
		t.Errorf("left: %v", cs)
	}
}

func TestAnAgentRunsNoMoreJobsAtOnceThanPerAgent(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, func(c *config.Config) { c.Compute.PerAgent = 1 })
	hosts.hold = make(chan struct{})
	a := submit(t, f, fleetapi.JobRequest{Cmd: "make a", CPU: 1}, t0)
	b := submit(t, f, fleetapi.JobRequest{Cmd: "make b", CPU: 1}, t0.Add(time.Second))

	f.tickJobs(context.Background(), t0.Add(time.Minute))
	if s := jobState(t, f, b.ID).State; s != ledger.JobQueued {
		t.Fatalf("second job is %s while the first runs", s)
	}
	if s := jobState(t, f, a.ID).State; s == ledger.JobQueued {
		t.Fatalf("first job was not placed")
	}
	close(hosts.hold)
	f.sched.wg.Wait()
	f.tickJobs(context.Background(), t0.Add(2*time.Minute))
	f.sched.wg.Wait()
	if s := jobState(t, f, b.ID).State; s != ledger.JobDone {
		t.Fatalf("second job after the first ended: %s", s)
	}
}

func TestAJobsArtifactsAreBroughtBackAndRecorded(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, func(c *config.Config) { c.Compute.MaxArtifactBytes = 16 })
	hosts.files = map[string]string{"out/app.bin": "binary", "out/huge.bin": strings.Repeat("x", 64)}
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make", Artifacts: []string{"out/**"}}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()

	if hosts.did("start "+j.ID+" bash -O globstar") != 1 {
		t.Errorf("the job does not collect its globs: %v", hosts.calls)
	}
	as, err := f.ArtifactList("", "T1")
	if err != nil || len(as) != 1 || as[0].Name != "out/app.bin" || as[0].Job != j.ID || as[0].Size != 6 {
		t.Fatalf("artifacts: %+v %v", as, err)
	}
	if want := filepath.Join(f.cfg.Compute.ArtifactsDir, "_", "T1", j.ID, "out", "app.bin"); as[0].Path != want {
		t.Errorf("path %s, want %s", as[0].Path, want)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(as[0].Path), "huge.bin")); !os.IsNotExist(err) {
		t.Errorf("an artifact past max_artifact_bytes was kept: %v", err)
	}
	if got := jobState(t, f, j.ID); len(got.Artifacts) != 1 || got.Artifacts[0] != as[0].ID {
		t.Errorf("job's artifacts: %v", got.Artifacts)
	}
}

func TestAnAgentAddsAnArtifactByHand(t *testing.T) {
	t.Parallel()
	f, _, _ := jobFleet(t, nil)
	a, err := f.PutArtifact(context.Background(), "agent-03", "../shot.png", ledger.ArtifactScreenshot, strings.NewReader("png"), t0)
	if err != nil || a.Name != "shot.png" || a.Task != "T1" || a.Kind != ledger.ArtifactScreenshot || a.Mime != "image/png" {
		t.Fatalf("artifact: %+v %v", a, err)
	}
	if b, _ := os.ReadFile(a.Path); string(b) != "png" {
		t.Errorf("file: %q", b)
	}
	if _, err := f.PutArtifact(context.Background(), "agent-03", "big", "", strings.NewReader(strings.Repeat("x", 2<<20)), t0); err == nil {
		t.Error("a file past max_artifact_bytes was taken")
	}
	if _, err := f.PutArtifact(context.Background(), "agent-05", "x.txt", "", strings.NewReader("x"), t0); err == nil {
		t.Error("an agent with no task added an artifact")
	}
}

func TestACancelledJobStopsAndIsCleanedUp(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	hosts.hold = make(chan struct{})
	j := submit(t, f, fleetapi.JobRequest{Cmd: "sleep 100"}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	if err := f.CancelJob(context.Background(), j.ID, "agent-05", t0); !errors.Is(err, ErrForbidden) {
		t.Fatalf("another agent cancelled it: %v", err)
	}
	if err := f.CancelJob(context.Background(), j.ID, "agent-03", t0); err != nil {
		t.Fatal(err)
	}
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.State != ledger.JobCancelled {
		t.Fatalf("cancelled job: %+v", got)
	}
	if hosts.did("cleanup "+j.ID) != 1 {
		t.Errorf("calls: %v", hosts.calls)
	}

	q := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	hosts.down = true
	if err := f.CancelJob(context.Background(), q.ID, "operator", t0); err != nil {
		t.Fatal(err)
	}
	if got := jobState(t, f, q.ID); got.State != ledger.JobCancelled {
		t.Fatalf("cancelled queued job: %+v", got)
	}
}

func TestAJobPastItsTimeoutIsStopped(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	hosts.hold = make(chan struct{})
	j := submit(t, f, fleetapi.JobRequest{Cmd: "sleep 100", TimeoutS: 1}, t0)
	f.sched.clock = time.Now
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.State != ledger.JobTimeout {
		t.Fatalf("job: %+v", got)
	}
}

func TestASubmitIsRefusedPastItsLimits(t *testing.T) {
	t.Parallel()
	f, _, _ := jobFleet(t, nil)
	for name, r := range map[string]fleetapi.JobRequest{
		"no task":           {From: "agent-05", Cmd: "make", Dir: "/w"},
		"too big":           {Cmd: "make", CPU: 9},
		"too long":          {Cmd: "make", TimeoutS: int64((7 * time.Hour).Seconds())},
		"no command":        {Cmd: " "},
		"bad kind":          {Cmd: "make", Kind: "deploy"},
		"escaping glob":     {Cmd: "make", Artifacts: []string{"../etc/*"}},
		"ungranted secret":  {Cmd: "make", Secrets: []string{"TOKEN=npm"}},
		"outside worktrees": {Cmd: "make", Dir: "/etc"},
		"a worktree root":   {Cmd: "make", Dir: "/work/wt"},
		"escaping dir":      {Cmd: "make", Dir: "/work/wt/../../etc"},
	} {
		if r.From == "" {
			r.From = "agent-03"
		}
		if r.Dir == "" {
			r.Dir = "/work/wt/shop"
		}
		if _, err := f.SubmitJob(context.Background(), r, t0); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func TestAJobOfAnEarlierFleetdIsFollowedOrLost(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	running, starting, host := ledger.JobRunning, ledger.JobStarting, "build-1"
	for id, st := range map[string]*string{"j-run": &running, "j-start": &starting} {
		if err := f.db.AddJob(ledger.Job{ID: id, Task: "T1", Agent: "agent-03", Kind: "build", Cmd: "make", Queued: t0}); err != nil {
			t.Fatal(err)
		}
		if err := f.db.UpdateJob(id, ledger.JobUpdate{State: st, Host: &host, Started: &t0}); err != nil {
			t.Fatal(err)
		}
	}
	hosts.containers["build-1"] = []sched.Container{{ID: "c-j-run", Job: "j-run", State: "running"}}
	f.tickJobs(context.Background(), t0.Add(time.Minute))
	f.sched.wg.Wait()
	if s := jobState(t, f, "j-run").State; s != ledger.JobDone {
		t.Errorf("followed job: %s", s)
	}
	if s := jobState(t, f, "j-start"); s.State != ledger.JobLost || !strings.Contains(s.Error, "may have run") {
		t.Errorf("job that may have run: %+v", s)
	}
}
