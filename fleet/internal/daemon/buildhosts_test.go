package daemon

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// comeAndGo is fakeHosts where one host can die: its probes and everything else there then fail.
type comeAndGo struct {
	*fakeHosts
	dmu     sync.Mutex
	dead    map[string]bool
	startOn []string       // job@host of each start
	exit    map[string]int // a host's jobs end by themselves with this code
}

func (h *comeAndGo) die(name string, dead bool) { h.dmu.Lock(); h.dead[name] = dead; h.dmu.Unlock() }
func (h *comeAndGo) gone(name string) error {
	h.dmu.Lock()
	defer h.dmu.Unlock()
	if h.dead[name] {
		return errors.New("ssh: connection refused")
	}
	return nil
}

func (h *comeAndGo) Containers(ctx context.Context, host sched.Host) ([]sched.Container, error) {
	if err := h.gone(host.Name); err != nil {
		return nil, err
	}
	return h.fakeHosts.Containers(ctx, host)
}

func (h *comeAndGo) Cleanup(ctx context.Context, host sched.Host, sc sched.Config, id string) error {
	if err := h.gone(host.Name); err != nil {
		return err
	}
	return h.fakeHosts.Cleanup(ctx, host, sc, id)
}

func (h *comeAndGo) Start(ctx context.Context, host sched.Host, sc sched.Config, j sched.Job, image string, ms []sched.CacheMount, env []byte) error {
	if err := h.gone(host.Name); err != nil {
		return err
	}
	h.dmu.Lock()
	h.startOn = append(h.startOn, j.ID+"@"+host.Name)
	h.dmu.Unlock()
	return h.fakeHosts.Start(ctx, host, sc, j, image, ms, env)
}

func (h *comeAndGo) Follow(ctx context.Context, host sched.Host, sc sched.Config, id string, w, e io.Writer) (int, error) {
	h.dmu.Lock()
	code, ends := h.exit[host.Name]
	h.dmu.Unlock()
	if ends {
		return code, nil
	}
	return h.fakeHosts.Follow(ctx, host, sc, id, w, e)
}

func (h *comeAndGo) starts() []string {
	h.dmu.Lock()
	defer h.dmu.Unlock()
	return slices.Clone(h.startOn)
}

const spotSpec = `{"exec":["docker","--context","spot-1"],"ssh":"ubuntu@spot-1","host_key":"ssh-ed25519 AAAA",
	"capacity":{"cpu":32,"mem_gb":64,"disk_gb":200},"job_root":"/var/tmp/jobs","cache_dir":"/var/cache/deps"%s}`

func spec(more string) json.RawMessage { return json.RawMessage(fmt.Sprintf(spotSpec, more)) }

// spotFleet is jobFleet whose own build-1 takes no jobs until opened, so all go to temporary hosts.
func spotFleet(t *testing.T) (*Fleet, *comeAndGo) {
	t.Helper()
	f, fake, _ := jobFleet(t, func(c *config.Config) {
		b := c.BuildHosts["build-1"]
		b.Disabled = true
		c.BuildHosts["build-1"] = b
	})
	h := &comeAndGo{fakeHosts: fake, dead: map[string]bool{}, exit: map[string]int{}}
	f.sched.hosts = h
	f.hostPoll, f.hostLook = 5*time.Millisecond, time.Millisecond
	t.Cleanup(func() {
		f.schedInit()
		f.sched.mu.Lock()
		for _, cancel := range f.sched.live {
			cancel(errJobCancelled)
		}
		f.sched.mu.Unlock()
		f.sched.wg.Wait()
	})
	return f, h
}

func addSpot(t *testing.T, f *Fleet, name, more string, until, now time.Time) {
	t.Helper()
	if _, err := f.AddHost(context.Background(), fleetapi.HostRequest{Name: name, Spec: spec(more), Until: until}, now); err != nil {
		t.Fatal(err)
	}
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(2 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never: %s", what)
		}
	}
}

func running(t *testing.T, f *Fleet, id, host string) {
	t.Helper()
	waitUntil(t, id+" runs on "+host, func() bool {
		j := jobState(t, f, id)
		f.sched.mu.Lock()
		defer f.sched.mu.Unlock()
		return j.State == ledger.JobRunning && j.Host == host && f.sched.follow[id]
	})
}

const private = `,"private":true`

func TestAHostAddedWhileRunningTakesJobsAndSurvivesARestart(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	addSpot(t, f, "spot-1", private, t0.Add(8*time.Hour), t0)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.State != ledger.JobDone || got.Host != "spot-1" {
		t.Fatalf("job %+v", got)
	}

	if err := f.loadTempHosts(); err != nil { // what the next fleetd does as it starts
		t.Fatal(err)
	}
	hosts, err := f.BuildHostList(t0.Add(time.Minute))
	if err != nil || len(hosts) != 2 {
		t.Fatalf("hosts %+v, %v", hosts, err)
	}
	if hosts[0].Name != "build-1" || hosts[0].Temporary || hosts[0].Until != nil {
		t.Errorf("fleet.yaml's host: %+v", hosts[0])
	}
	if s := hosts[1]; s.Name != "spot-1" || !s.Temporary || s.Until == nil || !s.Until.Equal(t0.Add(8*time.Hour)) || s.Jobs != 0 || s.IdleSince == nil || !s.Reachable {
		t.Errorf("the added host: %+v", s)
	}
	if n := len(h.starts()); n != 1 {
		t.Errorf("%d starts", n)
	}
}

func TestAddHostRefusals(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	addSpot(t, f, "spot-1", "", t0.Add(time.Hour), t0)
	h.die("spot-9", true)
	ok := string(spec(""))
	for name, r := range map[string]fleetapi.HostRequest{
		"taken":               {Name: "spot-1", Spec: spec(""), Until: t0.Add(time.Hour)},
		"fleet.yaml's":        {Name: "build-1", Spec: spec(""), Until: t0.Add(time.Hour)},
		"an agent host":       {Name: slices.Sorted(maps.Keys(f.cfg.Hosts))[0], Spec: spec(""), Until: t0.Add(time.Hour)},
		"no until":            {Name: "spot-2", Spec: spec("")},
		"until is past":       {Name: "spot-2", Spec: spec(""), Until: t0},
		"no host_key":         {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, "ssh-ed25519 AAAA", "", 1)), Until: t0.Add(time.Hour)},
		"a shell in exec":     {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, `["docker","--context","spot-1"]`, `["sh","-c","id"]`, 1)), Until: t0.Add(time.Hour)},
		"an option in exec":   {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, `"--context","spot-1"`, `"-H","ssh://-oProxyCommand=id"`, 1)), Until: t0.Add(time.Hour)},
		"another transport":   {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, `"--context","spot-1"`, `"-H","tcp://192.0.2.1:2375"`, 1)), Until: t0.Add(time.Hour)},
		"wake":                {Name: "spot-2", Spec: spec(`,"wake":["id"]`), Until: t0.Add(time.Hour)},
		"trust on first use":  {Name: "spot-2", Spec: spec(`,"trust_first_use":true`), Until: t0.Add(time.Hour)},
		"an unknown key":      {Name: "spot-2", Spec: spec(`,"privat":true`), Until: t0.Add(time.Hour)},
		"it does not answer":  {Name: "spot-9", Spec: spec(""), Until: t0.Add(time.Hour)},
		"a name with a slash": {Name: "a/b", Spec: spec(""), Until: t0.Add(time.Hour)},
	} {
		if _, err := f.AddHost(context.Background(), r, t0); err == nil {
			t.Errorf("%s: added", name)
		}
	}
	if got := f.buildHostNames(); !slices.Equal(got, []string{"build-1", "spot-1"}) {
		t.Errorf("hosts %v", got)
	}
}

func TestAJobThatMayOutliveTheHostIsNotPlacedThere(t *testing.T) {
	t.Parallel()
	f, _ := spotFleet(t)
	addSpot(t, f, "spot-1", private, t0.Add(30*time.Minute), t0)
	long := submit(t, f, fleetapi.JobRequest{Cmd: "make long", TimeoutS: 3600}, t0)
	short := submit(t, f, fleetapi.JobRequest{Cmd: "make short", TimeoutS: 600}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()
	if a, b := jobState(t, f, long.ID).State, jobState(t, f, short.ID).State; a != ledger.JobQueued || b != ledger.JobDone {
		t.Fatalf("long %s, short %s", a, b)
	}
}

func TestRemoveWithoutDrainRunsTheJobAgainElsewhereOnce(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	h.hold = make(chan struct{})
	ctx := context.Background()
	addSpot(t, f, "spot-1", private, t0.Add(8*time.Hour), t0)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(ctx, t0.Add(time.Second))
	running(t, f, j.ID, "spot-1")
	addSpot(t, f, "spot-2", private, t0.Add(8*time.Hour), t0)

	if err := f.RemoveHost(ctx, "spot-1", 0); err != nil {
		t.Fatal(err)
	}
	if got := jobState(t, f, j.ID); got.State != ledger.JobQueued || got.Host != "" {
		t.Fatalf("after the removal: %+v", got)
	}
	if h.did("kill "+sched.ContainerName(j.ID)) != 1 {
		t.Errorf("its container was not killed: %v", h.calls)
	}
	f.sched.wg.Wait()
	f.tickJobs(ctx, t0.Add(10*time.Second))
	running(t, f, j.ID, "spot-2")
	if err := f.RemoveHost(ctx, "spot-2", 0); err != nil {
		t.Fatal(err)
	}
	if got := jobState(t, f, j.ID); got.State != ledger.JobLost {
		t.Fatalf("its second host left too: %+v", got)
	}
	if got := h.starts(); !slices.Equal(got, []string{j.ID + "@spot-1", j.ID + "@spot-2"}) {
		t.Errorf("starts %v", got)
	}
	if err := f.RemoveHost(ctx, "spot-2", 0); err != nil {
		t.Errorf("a host that is gone: %v", err)
	}
	if err := f.RemoveHost(ctx, "build-1", 0); !errors.Is(err, ErrRefused) {
		t.Errorf("fleet.yaml's host: %v", err)
	}
}

func TestDrainWaitsAndKeepsTheHostClosed(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	h.hold = make(chan struct{})
	ctx := context.Background()
	addSpot(t, f, "spot-1", private, t0.Add(8*time.Hour), t0)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(ctx, t0.Add(time.Second))
	running(t, f, j.ID, "spot-1")
	if err := f.RemoveHost(ctx, "spot-1", 20*time.Millisecond); !errors.Is(err, ErrHostBusy) || !errors.Is(err, ErrConflict) {
		t.Fatalf("with a job running: %v", err)
	}
	if err := f.loadTempHosts(); err != nil { // the drain outlives a restart
		t.Fatal(err)
	}
	late := submit(t, f, fleetapi.JobRequest{Cmd: "make late"}, t0)
	f.tickJobs(ctx, t0.Add(10*time.Second))
	if got := jobState(t, f, late.ID); got.State != ledger.JobQueued {
		t.Fatalf("placed on a draining host: %+v", got)
	}
	time.AfterFunc(30*time.Millisecond, func() { close(h.hold) })
	if err := f.RemoveHost(ctx, "spot-1", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if got := jobState(t, f, j.ID); got.State != ledger.JobDone {
		t.Fatalf("the drained job: %+v", got)
	}
	if _, ok := f.buildHostCfg("spot-1"); ok {
		t.Error("the host is still there")
	}
}

func TestADeadHostIsRemovedAndItsJobQueuedAgain(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	h.hold = make(chan struct{})
	ctx := context.Background()
	addSpot(t, f, "spot-1", private, t0.Add(8*time.Hour), t0)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(ctx, t0.Add(time.Second))
	running(t, f, j.ID, "spot-1")
	h.die("spot-1", true)
	at := t0.Add(time.Minute)
	f.tickJobs(ctx, at)
	f.tickJobs(ctx, at.Add(4*time.Minute))
	if got := jobState(t, f, j.ID); got.State != ledger.JobRunning {
		t.Fatalf("given up too early: %+v", got)
	}
	h.die("spot-1", false) // a short outage starts the count again
	f.tickJobs(ctx, at.Add(270*time.Second))
	h.die("spot-1", true)
	f.tickJobs(ctx, at.Add(5*time.Minute))
	f.tickJobs(ctx, at.Add(9*time.Minute))
	if got := jobState(t, f, j.ID); got.State != ledger.JobRunning {
		t.Fatalf("the outage before counted: %+v", got)
	}
	f.tickJobs(ctx, at.Add(10*time.Minute))
	f.sched.wg.Wait()
	if _, ok := f.buildHostCfg("spot-1"); ok {
		t.Error("the dead host is still there")
	}
	if got := jobState(t, f, j.ID); got.State != ledger.JobQueued {
		t.Fatalf("its job: %+v", got)
	}
}

// A fleetd that stopped between forgetting a host and putting its jobs back finds them on a host it does not know.
func TestAJobOnAHostNobodyKnowsIsQueuedAgain(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	if err := f.db.AddJob(ledger.Job{ID: "j-left", Task: "T1", Agent: "agent-03", Kind: "build", Cmd: "make", CPU: 1, MemGB: 1, DiskGB: 1,
		Timeout: time.Hour, Queued: t0, Dir: "/work/wt/shop"}); err != nil {
		t.Fatal(err)
	}
	st, host := ledger.JobRunning, "spot-0"
	if err := f.db.UpdateJob("j-left", ledger.JobUpdate{State: &st, Host: &host, Started: &t0}); err != nil {
		t.Fatal(err)
	}
	addSpot(t, f, "spot-1", private, t0.Add(8*time.Hour), t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()
	if got := jobState(t, f, "j-left"); got.State != ledger.JobDone || got.Host != "spot-1" || len(h.starts()) != 1 {
		t.Fatalf("%+v, starts %v", got, h.starts())
	}
}

func TestAHostLeavesAtItsTime(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	h.hold = make(chan struct{})
	ctx := context.Background()
	addSpot(t, f, "spot-1", private, t0.Add(time.Hour), t0)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make", TimeoutS: 3000}, t0)
	f.tickJobs(ctx, t0.Add(time.Second))
	running(t, f, j.ID, "spot-1")
	f.tickJobs(ctx, t0.Add(time.Hour))
	f.sched.wg.Wait()
	f.tickJobs(ctx, t0.Add(time.Hour+5*time.Second))
	if _, ok := f.buildHostCfg("spot-1"); ok {
		t.Error("still there after its time")
	}
	if got := jobState(t, f, j.ID); got.State != ledger.JobQueued {
		t.Fatalf("its job: %+v", got)
	}
}

// A machine taken back kills its containers as it goes down: that is no failed job.
func TestAJobKilledByItsHostGoingDownIsQueuedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code int
		dies bool
		want string
	}{{143, true, ledger.JobQueued}, {143, false, ledger.JobFailed}, {1, false, ledger.JobFailed}, {0, true, ledger.JobDone}} {
		t.Run(fmt.Sprint(tc.code, tc.dies), func(t *testing.T) {
			f, h := spotFleet(t)
			addSpot(t, f, "spot-1", private, t0.Add(8*time.Hour), t0)
			h.exit["spot-1"] = tc.code
			f.sched.hosts = &diesAtFollow{comeAndGo: h, dies: tc.dies}
			j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
			f.tickJobs(context.Background(), t0.Add(time.Second))
			f.sched.wg.Wait()
			if got := jobState(t, f, j.ID); got.State != tc.want {
				t.Fatalf("%+v, want %s", got, tc.want)
			}
		})
	}
}

type diesAtFollow struct {
	*comeAndGo
	dies bool
}

func (h *diesAtFollow) Follow(ctx context.Context, host sched.Host, sc sched.Config, id string, w, e io.Writer) (int, error) {
	if h.dies {
		h.die(host.Name, true)
	}
	return h.comeAndGo.Follow(ctx, host, sc, id, w, e)
}

func TestACancelDuringARemovalIsNotRunAgain(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	h.hold = make(chan struct{})
	slow := &slowKill{comeAndGo: h, at: make(chan struct{}), go_: make(chan struct{})}
	f.sched.hosts = slow
	ctx := context.Background()
	addSpot(t, f, "spot-1", private, t0.Add(8*time.Hour), t0)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(ctx, t0.Add(time.Second))
	running(t, f, j.ID, "spot-1")
	f.stopJobsOn("spot-1")
	<-slow.at // told its host leaves, and not yet back in the queue
	if err := f.CancelJob(ctx, j.ID, "operator", t0); err != nil {
		t.Fatal(err)
	}
	close(slow.go_)
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.State != ledger.JobCancelled {
		t.Fatalf("%+v", got)
	}
}

type slowKill struct {
	*comeAndGo
	at, go_ chan struct{}
}

func (h *slowKill) Kill(ctx context.Context, host sched.Host, c string) error {
	close(h.at)
	<-h.go_
	return h.comeAndGo.Kill(ctx, host, c)
}

// gitBox answers what git says of a worktree, or fails.
type gitBox struct {
	Box
	out string
}

func (b gitBox) Rsh(_ context.Context, _ []string, _ io.Reader, w io.Writer) (target.Result, error) {
	if b.out == "" {
		return target.Result{Exit: 128}, nil
	}
	io.WriteString(w, b.out)
	return target.Result{}, nil
}

func TestPrivateCodeGoesOnlyToHostsMarkedForIt(t *testing.T) {
	t.Parallel()
	head := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name, host, git string
		public          []string
		repo            string // what the agent says
		want            string
	}{
		{"nothing is public by default", "", "/code/shop/.git\n" + head, nil, "shop", ledger.JobQueued},
		{"a private repo", "", "/code/bank/.git\n" + head, []string{"shop"}, "shop", ledger.JobQueued},
		{"git does not say", "", "", []string{"shop"}, "shop", ledger.JobQueued},
		{"a repo elsewhere of the same name", "", "/work/shop/.git\n" + head, []string{"shop"}, "shop", ledger.JobQueued},
		{"a public repo", "", "/code/shop/.git\n" + head, []string{"shop"}, "", ledger.JobDone},
		{"a private repo on a marked host", private, "/code/bank/.git\n" + head, []string{"shop"}, "", ledger.JobDone},
		{"marked not private", `,"private":false`, "/code/bank/.git\n" + head, []string{"shop"}, "", ledger.JobQueued},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := spotFleet(t)
			f.cfg.Code, f.cfg.Compute.PublicRepos = "/code", tc.public
			box := f.box
			f.box = func(n string) Box { return gitBox{box(n), tc.git} }
			addSpot(t, f, "spot-1", tc.host, t0.Add(8*time.Hour), t0)
			j := submit(t, f, fleetapi.JobRequest{Cmd: "make", Repo: tc.repo}, t0)
			f.tickJobs(context.Background(), t0.Add(time.Second))
			f.sched.wg.Wait()
			if got := jobState(t, f, j.ID); got.State != tc.want {
				t.Fatalf("%+v, want %s", got, tc.want)
			}
		})
	}
}

// The worktree of a queued public job is another repo's by the time it ships: it does not leave.
func TestAJobThatTurnedPrivateDoesNotShip(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	f.cfg.Code, f.cfg.Compute.PublicRepos = "/code", []string{"shop"}
	box, git := f.box, "/code/shop/.git\n"+strings.Repeat("a", 40)
	f.box = func(n string) Box { return gitBox{box(n), git} }
	addSpot(t, f, "spot-1", "", t0.Add(8*time.Hour), t0)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	git = strings.Replace(git, "shop", "bank", 1)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.State != ledger.JobFailed || h.did("ship") != 0 {
		t.Fatalf("%+v, calls %v", got, h.calls)
	}
}

// Placing, removing and dying at once, under the race detector: each job ends once and is started at most twice.
func TestHostsComeAndGoUnderLoad(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	f.cfg.Compute.PerAgent = 50
	ctx := context.Background()
	var ids []string
	for i := range 24 {
		ids = append(ids, submit(t, f, fleetapi.JobRequest{Cmd: fmt.Sprint("make ", i), CPU: 1, MemGB: 1, DiskGB: 1}, t0).ID)
	}
	h.hold = make(chan struct{})
	now := t0
	for i := range 6 {
		name := fmt.Sprint("spot-", i%2+1)
		if _, ok := f.buildHostCfg(name); !ok {
			if _, err := f.AddHost(ctx, fleetapi.HostRequest{Name: name, Spec: spec(private), Until: now.Add(8 * time.Hour)}, now); err != nil {
				t.Fatal(err)
			}
		}
		var wg sync.WaitGroup
		wg.Add(2)
		now = now.Add(10 * time.Second)
		go func() { defer wg.Done(); f.tickJobs(ctx, now) }()
		go func() {
			defer wg.Done()
			if err := f.RemoveHost(ctx, name, 0); err != nil {
				t.Error(err)
			}
		}()
		wg.Wait()
	}
	close(h.hold)
	addSpot(t, f, "spot-9", private, now.Add(8*time.Hour), now)
	for range 40 {
		f.sched.wg.Wait()
		now = now.Add(10 * time.Second)
		f.tickJobs(ctx, now)
	}
	f.sched.wg.Wait()
	n := map[string]int{}
	for _, s := range h.starts() {
		id, _, _ := strings.Cut(s, "@")
		n[id]++
	}
	for _, id := range ids {
		if got := jobState(t, f, id); got.State != ledger.JobDone && got.State != ledger.JobLost || n[id] > 2 {
			t.Errorf("job %s: %s after %d starts", id, got.State, n[id])
		}
	}
}

func TestSameTree(t *testing.T) {
	t.Parallel()
	repo := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=ram", "-c", "user.email=ram@example.com", "-c", "core.autocrlf=false"}, args...)...)
		out, err := c.Output()
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return string(out)
	}
	write := func(dir, name, body string, mode os.FileMode) {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	fill := func(dir string) {
		write(dir, "main.go", "package main\n", 0o644)
		write(dir, "bin/run", "#!/bin/sh\n", 0o755)
		write(dir, "a dir/naïve\tname", "x", 0o644)
		write(dir, ".env.example", "A=\n", 0o644)
		if err := os.Symlink("main.go", filepath.Join(dir, "link")); err != nil {
			t.Fatal(err)
		}
	}
	git("init", "-q")
	fill(repo)
	git("add", "-A")
	git("commit", "-qm", "x")
	tree := git("ls-tree", "-r", "-z", "--full-tree", "HEAD")
	held := []string{".env.example"}
	for name, tc := range map[string]struct {
		edit func(dir string)
		want bool
	}{
		"the commit's":        {func(string) {}, true},
		"held back":           {func(d string) { os.Remove(filepath.Join(d, ".env.example")) }, true},
		"changed":             {func(d string) { write(d, "main.go", "package other\n", 0o644) }, false},
		"one more":            {func(d string) { write(d, "new.go", "", 0o644) }, false},
		"one less":            {func(d string) { os.Remove(filepath.Join(d, "main.go")) }, false},
		"another mode":        {func(d string) { os.Chmod(filepath.Join(d, "bin/run"), 0o644) }, false},
		"another link target": {func(d string) { os.Remove(filepath.Join(d, "link")); os.Symlink("bin/run", filepath.Join(d, "link")) }, false},
	} {
		dir := t.TempDir()
		fill(dir)
		tc.edit(dir)
		h := held
		if name != "held back" {
			h = nil
		}
		if got, err := sameTree(context.Background(), dir, tree, h); err != nil || got != tc.want {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}

func TestACommittedDependencyDirIsNeverClean(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, want := range map[string]bool{"web/node_modules/a.js": false, ".venv/x": false, "node_modules.md": true} {
		os.RemoveAll(dir)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte("hi"), 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha1.Sum([]byte("blob 2\x00hi"))
		tree := "100644 blob " + hex.EncodeToString(sum[:]) + "\t" + name + "\x00"
		if got, err := sameTree(context.Background(), dir, tree, nil); err != nil || got != want {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}

// localBox runs a container's command here.
type localBox struct{ Box }

func (localBox) Rsh(ctx context.Context, argv []string, in io.Reader, out io.Writer) (target.Result, error) {
	c := exec.CommandContext(ctx, argv[0], argv[1:]...)
	c.Stdin, c.Stdout = in, out
	if err := c.Run(); err != nil {
		return target.Result{Exit: 1}, err
	}
	return target.Result{}, nil
}

// shipDocker is a docker whose `run … fleet-image <cmd>` runs cmd here.
const shipDocker = `#!/bin/sh
while [ "$1" != fleet-image ]; do shift; done
shift
exec "$@"
`

// The whole way of a worktree: git and tar in the agent's place, rsync to the host, and what fleetd says it sent.
func TestShipSaysWhatItSent(t *testing.T) {
	t.Parallel()
	for _, bin := range []string{"rsync", "git", "tar"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip("needs " + bin)
		}
	}
	f, _ := spotFleet(t)
	real := func(dir string) string {
		t.Helper()
		p, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	f.cfg.Code, f.cfg.StateDir = real(t.TempDir()), t.TempDir()
	f.cfg.Compute.ShipTimeout, f.cfg.Compute.ShipMBps = time.Minute, 10
	f.git = func(ctx context.Context, dir string, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
		return string(out), err
	}
	f.box = func(string) Box { return localBox{} }
	host := real(t.TempDir())
	docker := filepath.Join(host, "docker")
	if err := os.WriteFile(docker, []byte(shipDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(f.cfg.Code, "shop")
	if err := os.MkdirAll(filepath.Join(repo, "cmd"), 0o755); err != nil {
		t.Fatal(err)
	}
	put := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(repo, "cmd/main.go", "package main\n")
	put(repo, ".gitignore", "out\n")
	linkGit(t, repo, "init", "-q")
	linkGit(t, repo, "config", "user.name", "ram")
	linkGit(t, repo, "config", "user.email", "ram@example.com")
	linkGit(t, repo, "add", "-A")
	head := linkCommit(t, repo, "one")
	wt := filepath.Join(f.cfg.Code, ".worktrees/agent-03/shop.x")
	linkGit(t, repo, "worktree", "add", "-q", "-b", "x", wt)
	put(wt, "out", "ignored")

	h := sched.Host{Name: "spot-1", Exec: []string{docker}}
	ship := func(id, agent string) shippedFrom {
		t.Helper()
		sc := f.schedConfig()
		sc.JobRoot, sc.CacheRoot = filepath.Join(host, "jobs"), filepath.Join(host, "cache")
		sh, err := (&dockerHosts{f}).Ship(context.Background(), agent, wt, h, sc, id, "fleet-image")
		if err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(filepath.Join(sc.JobDir(id), "src/cmd/main.go")); err != nil || string(b) != "package main\n" {
			t.Fatalf("on the host: %q, %v", b, err)
		}
		return sh.From
	}
	if got := ship("j-1", "agent-03"); !reflect.DeepEqual(got, shippedFrom{"shop", head, ptr(true)}) {
		t.Errorf("a clean worktree: %+v", got)
	}
	put(wt, "new.go", "package shop\n")
	if got := ship("j-2", "agent-03"); !reflect.DeepEqual(got, shippedFrom{"shop", head, ptr(false)}) {
		t.Errorf("with a file more: %+v", got)
	}
}

// What fleetd records of a job is its own look: the container's word for the commit is checked against the files.
func TestShippedFromIsCheckedByFleetd(t *testing.T) {
	t.Parallel()
	f, _ := spotFleet(t)
	f.cfg.Code = "/code"
	stage := t.TempDir()
	if err := os.WriteFile(filepath.Join(stage, "a"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha1.Sum([]byte("blob 2\x00hi"))
	good, other := strings.Repeat("a", 40), strings.Repeat("b", 40)
	f.git = func(_ context.Context, dir string, args ...string) (string, error) {
		if dir != filepath.Join("/code", "shop") || args[0] != "ls-tree" {
			return "", fmt.Errorf("git %v in %s", args, dir)
		}
		switch args[len(args)-1] {
		case good:
			return "100644 blob " + hex.EncodeToString(sum[:]) + "\ta\x00", nil
		case other:
			return "100644 blob " + good + "\ta\x00", nil
		}
		return "", errors.New("no such commit")
	}
	box := f.box
	for said, want := range map[string]shippedFrom{
		"/code/shop/.git\n" + good:                    {"shop", good, ptr(true)},
		"/code/shop/.git\n" + other:                   {"shop", other, ptr(false)},
		"/code/shop/.git\n" + strings.Repeat("c", 40): {},
		"/code/shop/.git\n--output=/x":                {},
		"/work/shop/.git\n" + good:                    {},
		"":                                            {},
	} {
		f.box = func(n string) Box { return gitBox{box(n), said} }
		if got := f.shippedFrom(context.Background(), "agent-03", "/work/wt/shop", "", stage, nil); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %+v, want %+v", said, got, want)
		}
	}
}
