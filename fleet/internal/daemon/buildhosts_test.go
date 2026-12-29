package daemon

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

func (h *comeAndGo) Start(ctx context.Context, host sched.Host, sc sched.Config, j sched.Job, image string, ms []sched.CacheMount, env []byte, handed func() error) error {
	if err := h.gone(host.Name); err != nil {
		return err
	}
	h.dmu.Lock()
	h.startOn = append(h.startOn, j.ID+"@"+host.Name)
	h.dmu.Unlock()
	return h.fakeHosts.Start(ctx, host, sc, j, image, ms, env, handed)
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

// specOf is spec for the machine called name.
func specOf(name, more string) json.RawMessage {
	return json.RawMessage(strings.ReplaceAll(string(spec(more)), "spot-1", name))
}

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
	f.dockerEndpoint = func(_ context.Context, exec []string) (string, error) {
		if len(exec) == 1 {
			return "unix:///var/run/docker.sock", nil
		}
		if exec[1] == "-H" {
			return exec[2], nil
		}
		return "ssh://ubuntu@" + strings.TrimPrefix(exec[2], "alias-of-"), nil
	}
	f.sshAddr = func(_ context.Context, target string) string {
		return target[strings.LastIndex(target, "@")+1:] + ":22"
	}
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
	if _, err := f.AddHost(context.Background(), fleetapi.HostRequest{Name: name, Spec: specOf(name, more), Until: until}, now); err != nil {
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
	ok := string(specOf("spot-2", ""))
	for name, r := range map[string]fleetapi.HostRequest{
		"taken":               {Name: "spot-1", Spec: spec(""), Until: t0.Add(time.Hour)},
		"fleet.yaml's":        {Name: "build-1", Spec: spec(""), Until: t0.Add(time.Hour)},
		"an agent host":       {Name: slices.Sorted(maps.Keys(f.cfg.Hosts))[0], Spec: spec(""), Until: t0.Add(time.Hour)},
		"no until":            {Name: "spot-2", Spec: specOf("spot-2", "")},
		"until is past":       {Name: "spot-2", Spec: specOf("spot-2", ""), Until: t0},
		"no host_key":         {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, "ssh-ed25519 AAAA", "", 1)), Until: t0.Add(time.Hour)},
		"a shell in exec":     {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, `["docker","--context","spot-2"]`, `["sh","-c","id"]`, 1)), Until: t0.Add(time.Hour)},
		"an option in exec":   {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, `"--context","spot-2"`, `"-H","ssh://-oProxyCommand=id"`, 1)), Until: t0.Add(time.Hour)},
		"another transport":   {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, `"--context","spot-2"`, `"-H","tcp://192.0.2.1:2375"`, 1)), Until: t0.Add(time.Hour)},
		"wake":                {Name: "spot-2", Spec: specOf("spot-2", `,"wake":["id"]`), Until: t0.Add(time.Hour)},
		"trust on first use":  {Name: "spot-2", Spec: specOf("spot-2", `,"trust_first_use":true`), Until: t0.Add(time.Hour)},
		"an unknown key":      {Name: "spot-2", Spec: specOf("spot-2", `,"privat":true`), Until: t0.Add(time.Hour)},
		"it does not answer":  {Name: "spot-9", Spec: specOf("spot-9", ""), Until: t0.Add(time.Hour)},
		"the default context": {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, `"--context","spot-2"`, `"--context","default"`, 1)), Until: t0.Add(time.Hour)},

		"a permanent host's context": {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, `"--context","spot-2"`, `"--context","build-1"`, 1)), Until: t0.Add(time.Hour)},

		"its machine under an alias": {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, `"--context","spot-2"`, `"--context","alias-of-build-1"`, 1)), Until: t0.Add(time.Hour)},

		"its machine by -H": {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, `"--context","spot-2"`, `"-H","ssh://other@build-1"`, 1)), Until: t0.Add(time.Hour)},

		"its ssh target": {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, `ubuntu@spot-2`, `ubuntu@build-1`, 1)), Until: t0.Add(time.Hour)},

		"another temporary host's machine": {Name: "spot-2", Spec: spec(""), Until: t0.Add(time.Hour)},

		"fleetd's own machine": {Name: "spot-2", Spec: json.RawMessage(strings.Replace(ok, `"--context","spot-2"`, `"-H","ssh://ram@localhost"`, 1)), Until: t0.Add(time.Hour)},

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
			if _, err := f.AddHost(ctx, fleetapi.HostRequest{Name: name, Spec: specOf(name, private), Until: now.Add(8 * time.Hour)}, now); err != nil {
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
	for name, tc := range map[string]struct {
		edit func(dir string)
		want bool
	}{
		"the commit's":        {func(string) {}, true},
		"held back":           {func(d string) { os.Remove(filepath.Join(d, ".env.example")) }, false},
		"changed":             {func(d string) { write(d, "main.go", "package other\n", 0o644) }, false},
		"one more":            {func(d string) { write(d, "new.go", "", 0o644) }, false},
		"one less":            {func(d string) { os.Remove(filepath.Join(d, "main.go")) }, false},
		"another mode":        {func(d string) { os.Chmod(filepath.Join(d, "bin/run"), 0o644) }, false},
		"another link target": {func(d string) { os.Remove(filepath.Join(d, "link")); os.Symlink("bin/run", filepath.Join(d, "link")) }, false},
	} {
		dir := t.TempDir()
		fill(dir)
		tc.edit(dir)
		out, err := sameTree(context.Background(), dir, tree, nil, nil)
		if missing := name == "held back" || name == "one less"; err != nil || out.Clean == nil || *out.Clean != tc.want || out.Only != (tc.want || missing) {
			t.Errorf("%s: %+v, %v", name, out, err)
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
		if out, err := sameTree(context.Background(), dir, tree, nil, nil); err != nil || out.Clean == nil || *out.Clean != want {
			t.Errorf("%s: %+v, %v", name, out, err)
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

// shipFleet is spotFleet with the real way of a worktree to host spot-1, a directory here: git and tar in the agent's
// place, rsync to the host. Its repos shop (public) and bank have a worktree each, of agent-03.
type shipFleet struct {
	*Fleet
	host, shop, bank string // the host's directory, and the worktrees
	head             string // shop's commit
	h                sched.Host
	real             *dockerHosts
}

func (s *shipFleet) git(t *testing.T, dir string, args ...string) {
	t.Helper()
	linkGit(t, dir, args...)
}

func putFile(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func newShipFleet(t *testing.T) *shipFleet {
	t.Helper()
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
	f.cfg.Compute.ShipDeny, f.cfg.Compute.PublicRepos = config.DefaultShipDeny, []string{"shop"}
	f.git = func(ctx context.Context, dir string, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...).Output()
		return string(out), err
	}
	f.box = func(string) Box { return localBox{} }
	s := &shipFleet{Fleet: f, host: real(t.TempDir()), real: &dockerHosts{f}}
	docker := filepath.Join(s.host, "docker")
	if err := os.WriteFile(docker, []byte(shipDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	s.h = sched.Host{Name: "spot-1", Exec: []string{docker}}
	tree := func(name, body string) (wt, head string) {
		repo := filepath.Join(f.cfg.Code, name)
		putFile(t, repo, "cmd/main.go", body)
		putFile(t, repo, "bad_test.go", "package cmd // fails\n")
		putFile(t, repo, ".gitignore", "out\n")
		linkGit(t, repo, "init", "-q")
		linkGit(t, repo, "config", "user.name", "ram")
		linkGit(t, repo, "config", "user.email", "ram@example.com")
		linkGit(t, repo, "add", "-A")
		head = linkCommit(t, repo, "one")
		wt = filepath.Join(f.cfg.Code, ".worktrees/agent-03", name+".x")
		linkGit(t, repo, "worktree", "add", "-q", "-b", "x", wt)
		putFile(t, wt, "out", "ignored")
		return wt, head
	}
	s.shop, s.head = tree("shop", "package main\n")
	s.bank, _ = tree("bank", "package secret\n")
	return s
}

// ship ships dir as a job's, and returns where its code is on the host.
func (s *shipFleet) ship(t *testing.T, id, dir string) (shipped, string, error) {
	t.Helper()
	if err := s.db.AddJob(ledger.Job{ID: id, Task: "T1", Agent: "agent-03", Kind: "build", Cmd: "make", Queued: t0, Dir: dir}); err != nil {
		t.Fatal(err)
	}
	sc := s.schedConfig()
	sc.JobRoot, sc.CacheRoot = filepath.Join(s.host, "jobs"), filepath.Join(s.host, "cache")
	sh, err := s.real.Ship(context.Background(), "agent-03", dir, s.h, sc, id, "fleet-image")
	return sh, filepath.Join(sc.JobDir(id), "src"), err
}

func TestShipSaysWhatItSent(t *testing.T) {
	t.Parallel()
	f := newShipFleet(t)
	addSpot(t, f.Fleet, "spot-1", private, t0.Add(8*time.Hour), t0)
	ship := func(id string) shippedFrom {
		t.Helper()
		sh, src, err := f.ship(t, id, f.shop)
		if err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(filepath.Join(src, "cmd/main.go")); err != nil || string(b) != "package main\n" {
			t.Fatalf("on the host: %q, %v", b, err)
		}
		return sh.From
	}
	if got := ship("j-1"); !reflect.DeepEqual(got, shippedFrom{"shop", f.head, ptr(true), true, nil, ""}) {
		t.Errorf("a clean worktree: %+v", got)
	}
	putFile(t, f.shop, "new.go", "package shop\n")
	if got := ship("j-2"); !reflect.DeepEqual(got, shippedFrom{"shop", f.head, ptr(false), false, nil, ""}) {
		t.Errorf("with a file more: %+v", got)
	}
}

// Most repos commit a file or two whose names are denied. The job is of that commit all the same, and says what it lacks.
func TestCommittedFilesHeldBackByNameAreNamedAndClean(t *testing.T) {
	t.Parallel()
	f := newShipFleet(t)
	addSpot(t, f.Fleet, "spot-1", "", t0.Add(8*time.Hour), t0)
	putFile(t, f.shop, ".npmrc", "engine-strict=true\n")
	putFile(t, f.shop, ".env.example", "TOKEN=\n")
	putFile(t, f.shop, "testdata/server.pem", "not a real key\n")
	f.git(t, f.shop, "add", "-f", ".npmrc", ".env.example", "testdata/server.pem")
	head := linkCommit(t, f.shop, "two")
	putFile(t, f.shop, ".env", "TOKEN=x\n") // never committed: kept back, and none of the commit's
	held := []string{".npmrc", "testdata/server.pem"}
	sh, src, err := f.ship(t, "j-1", f.shop)
	if err != nil {
		t.Fatal(err)
	}
	if want := (shippedFrom{"shop", head, ptr(true), true, held, ""}); !reflect.DeepEqual(sh.From, want) {
		t.Errorf("shipped %+v, want %+v", sh.From, want)
	}
	for name, there := range map[string]bool{".env.example": true, ".npmrc": false, "testdata/server.pem": false, ".env": false} {
		if _, err := os.Lstat(filepath.Join(src, name)); (err == nil) != there {
			t.Errorf("%s on the host: %v", name, err)
		}
	}
	// The other files still count.
	if err := os.Remove(filepath.Join(f.shop, "bad_test.go")); err != nil {
		t.Fatal(err)
	}
	sh, _, err = f.ship(t, "j-2", f.shop)
	if err != nil {
		t.Fatal(err)
	}
	if want := (shippedFrom{"shop", head, ptr(false), true, held, ""}); !reflect.DeepEqual(sh.From, want) {
		t.Errorf("without a test: %+v, want %+v", sh.From, want)
	}
}

// What the commit has and the job lacks may hide a failing test: clean holds only when Held names all of it and none is code.
func TestATestCannotHideInWhatIsHeldBack(t *testing.T) {
	t.Parallel()
	const fails = "package cmd // fails\n"
	env := func(n int) (names []string) {
		for i := range n {
			names = append(names, fmt.Sprintf(".env%02d", i))
		}
		return names
	}
	for name, tc := range map[string]struct {
		files []string
		sub   bool // the commit has a submodule
		clean bool
	}{
		"as many as are named":      {files: env(20), clean: true},
		"one more than are named":   {files: env(21)},
		"a test after 30 others":    {files: append(env(30), "id_rsa_test.go")},
		"a test of a denied name":   {files: []string{"id_rsa_test.go"}},
		"a test in a denied folder": {files: []string{"x.key/bad_test.py"}},
		"a helper, in capitals":     {files: []string{".env.TS"}},
		"a key and its settings":    {files: []string{"testdata/server.pem", ".npmrc", "credentials.json"}, clean: true},
		"a submodule":               {sub: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newShipFleet(t)
			addSpot(t, f.Fleet, "spot-1", private, t0.Add(8*time.Hour), t0)
			for _, n := range tc.files {
				putFile(t, f.shop, n, fails)
				f.git(t, f.shop, "add", "-f", n)
			}
			if tc.sub {
				lib := filepath.Join(f.shop, "lib")
				putFile(t, lib, "bad_test.go", fails)
				f.git(t, lib, "init", "-q")
				f.git(t, lib, "config", "user.name", "ram")
				f.git(t, lib, "config", "user.email", "ram@example.com")
				f.git(t, lib, "add", "-A")
				linkCommit(t, lib, "lib")
				f.git(t, f.shop, "add", "lib")
			}
			head := linkCommit(t, f.shop, "two")
			sh, src, err := f.ship(t, "j-1", f.shop)
			if err != nil {
				t.Fatal(err)
			}
			if sh.From.Commit != head || sh.From.Clean == nil || *sh.From.Clean != tc.clean || !sh.From.Only || len(sh.From.Held) != len(tc.files) {
				t.Errorf("shipped %+v, clean %v", sh.From, sh.From.Clean != nil && *sh.From.Clean)
			}
			for _, n := range append(tc.files, "lib/bad_test.go") {
				if _, err := os.Lstat(filepath.Join(src, n)); !os.IsNotExist(err) {
					t.Errorf("%s is on the host: %v", n, err)
				}
			}
		})
	}
}

// What git status can be told to hide, clean still sees: it goes by the files shipped, not by what git says of them.
func TestWhatGitStatusHidesIsNotClean(t *testing.T) {
	t.Parallel()
	const passes = "package cmd // passes\n"
	for name, hide := range map[string]func(t *testing.T, f *shipFleet) (file string){
		"skip-worktree": func(t *testing.T, f *shipFleet) string {
			f.git(t, f.shop, "update-index", "--skip-worktree", "bad_test.go")
			putFile(t, f.shop, "bad_test.go", passes)
			return "bad_test.go"
		},
		"assume-unchanged": func(t *testing.T, f *shipFleet) string {
			f.git(t, f.shop, "update-index", "--assume-unchanged", "bad_test.go")
			putFile(t, f.shop, "bad_test.go", passes)
			return "bad_test.go"
		},
		"showUntrackedFiles=no": func(t *testing.T, f *shipFleet) string {
			f.git(t, f.shop, "config", "status.showUntrackedFiles", "no")
			putFile(t, f.shop, "extra_test.go", passes)
			return "extra_test.go"
		},
		"skip-worktree, and the file taken away": func(t *testing.T, f *shipFleet) string {
			f.git(t, f.shop, "update-index", "--skip-worktree", "bad_test.go")
			if err := os.Remove(filepath.Join(f.shop, "bad_test.go")); err != nil {
				t.Fatal(err)
			}
			return ""
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newShipFleet(t)
			addSpot(t, f.Fleet, "spot-1", private, t0.Add(8*time.Hour), t0)
			file := hide(t, f)
			if out, err := exec.Command("git", "-C", f.shop, "status", "--porcelain").Output(); err != nil || len(out) != 0 {
				t.Fatalf("git status sees it, so this proves nothing: %q, %v", out, err)
			}
			sh, src, err := f.ship(t, "j-1", f.shop)
			if err != nil {
				t.Fatal(err)
			}
			if file != "" {
				if b, err := os.ReadFile(filepath.Join(src, file)); err != nil || string(b) != passes {
					t.Fatalf("on the host: %q, %v", b, err)
				}
			}
			if sh.From.Commit != f.head || sh.From.Clean == nil || *sh.From.Clean {
				t.Errorf("shipped %+v", sh.From)
			}
		})
	}
}

// What git itself changes in a file on checkout is not a change of it, and what a filter program writes is not known.
func TestAFileThatGitChangesOnCheckoutIsTheCommits(t *testing.T) {
	t.Parallel()
	const pointer = "version https://git-lfs.github.com/spec/v1\noid sha256:" +
		"5891b5b522d5df086d0ff0b110fbd9d21bb4fc7163af34d08286a2e846f6be03\nsize 6\n"
	yes, no := ptr(true), ptr(false)
	for name, tc := range map[string]struct {
		attrs string
		blob  string            // a.txt in the commit
		file  string            // and in the worktree
		more  map[string]string // other files written after the commit
		clean *bool
		why   string // what NotCompared starts with
	}{
		"eol=crlf":                  {attrs: "*.txt text eol=crlf\n", blob: "a\nb\n", file: "a\r\nb\r\n", clean: yes},
		"eol=crlf, changed":         {attrs: "*.txt text eol=crlf\n", blob: "a\nb\n", file: "a\r\nc\r\n", clean: no},
		"eol=crlf, another changed": {attrs: "*.txt text eol=crlf\n", blob: "a\n", file: "a\r\n", more: map[string]string{"bad_test.go": "package cmd // passes\n"}, clean: no},
		"no attribute":              {attrs: "*.md text eol=crlf\n", blob: "a\n", file: "a\r\n", clean: no},
		"an attribute not committed": {attrs: "", blob: "a\n", file: "a\r\n",
			more: map[string]string{".gitattributes": "*.txt text eol=crlf\n"}, clean: no},
		"ident":                 {attrs: "*.txt ident\n", blob: "$Id$\n", file: "$Id: 055c8729cdcc372500a08db659c045e16c4409fb $\n", clean: yes},
		"ident, changed":        {attrs: "*.txt ident\n", blob: "$Id$\nb\n", file: "$Id: 8b25302e75788555c06597ac70d0a79d670478ad $\nc\n", clean: no},
		"ident, with a text":    {attrs: "*.txt ident\n", blob: "$Id$\n", file: "$Id: what git would drop $\n", clean: no},
		"working-tree-encoding": {attrs: "*.txt text working-tree-encoding=UTF-16LE\n", blob: "ab\n", file: "a\x00b\x00\n\x00", clean: yes},
		// Git would store each of these as the commit's blob, and writes another file.
		"text=auto, line ends changed": {attrs: "* text=auto\n", blob: "a\nb\n", file: "a\r\nb\r\n", clean: no},
		"text, line ends changed":      {attrs: "*.txt text\n", blob: "a\nb\n", file: "a\r\nb\r\n", clean: no},
		"eol=lf, line ends changed":    {attrs: "*.txt text eol=lf\n", blob: "a\nb\n", file: "a\r\nb\r\n", clean: no},
		"eol=crlf, one line end":       {attrs: "*.txt text eol=crlf\n", blob: "a\nb\n", file: "a\r\nb\n", clean: no},
		"working-tree-encoding, line ends changed": {attrs: "*.txt text working-tree-encoding=UTF-16LE\n", blob: "ab\n",
			file: "a\x00b\x00\r\x00\n\x00", clean: no},
		"ident, of another blob": {attrs: "*.txt ident\n", blob: "$Id$\n", file: "$Id: " + strings.Repeat("a", 40) + " $\n", clean: no},
		"ident and eol=crlf":     {attrs: "*.txt ident text eol=crlf\n", blob: "$Id$\n", file: "$Id: 055c8729cdcc372500a08db659c045e16c4409fb $\r\n", clean: yes},
		"longer than git's":      {attrs: "*.txt text eol=crlf\n", blob: "a\n", file: "a\r\nb\r\n", clean: no},
		"shorter than git's":     {attrs: "*.txt text eol=crlf\n", blob: "a\nb\n", file: "a\r\n", clean: no},
		"LFS":                    {attrs: "*.txt filter=lfs diff=lfs merge=lfs -text\n", blob: pointer, file: "hello\n", why: "a.txt: git's filter lfs "},
		"LFS, the pointer":       {attrs: "*.txt filter=lfs diff=lfs merge=lfs -text\n", blob: pointer, file: pointer, clean: yes},
		"LFS, another changed": {attrs: "*.txt filter=lfs diff=lfs merge=lfs -text\n", blob: pointer, file: "hello\n",
			more: map[string]string{"bad_test.go": "package cmd // passes\n"}, clean: no},
		"another encoding": {attrs: "*.txt text working-tree-encoding=ISO-8859-1\n", blob: "\u00e9\n", file: "\xe9\n",
			why: "a.txt: its working-tree-encoding is ISO-8859-1 "},
		"a filter of the repo's": {attrs: "*.txt filter=mine\n", blob: "a\n", file: "b\n", why: "a.txt: git's filter mine "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newShipFleet(t)
			addSpot(t, f.Fleet, "spot-1", private, t0.Add(8*time.Hour), t0)
			// The commit is made with no attributes in the way, so that its blob is exactly this.
			putFile(t, f.shop, "a.txt", tc.blob)
			f.git(t, f.shop, "add", "a.txt")
			if tc.attrs != "" {
				putFile(t, f.shop, ".gitattributes", tc.attrs)
				f.git(t, f.shop, "add", ".gitattributes")
			}
			head := linkCommit(t, f.shop, "two")
			putFile(t, f.shop, "a.txt", tc.file)
			for n, body := range tc.more {
				putFile(t, f.shop, n, body)
			}
			ran := filepath.Join(t.TempDir(), "ran")
			if strings.Contains(tc.attrs, "filter=") { // safegit refuses a repo with such a program, once its blobs are read
				for _, k := range []string{"filter.mine.clean", "filter.mine.smudge", "filter.lfs.clean", "filter.lfs.smudge"} {
					f.git(t, f.shop, "config", k, "touch "+ran+"; cat")
				}
			}
			sh, src, err := f.ship(t, "j-1", f.shop)
			if err != nil {
				t.Fatal(err)
			}
			got := sh.From
			if got.Commit != head || !reflect.DeepEqual(got.Clean, tc.clean) || !strings.HasPrefix(got.NotCompared, tc.why) || (got.NotCompared == "") != (tc.why == "") {
				t.Errorf("shipped %+v, clean %v", got, got.Clean != nil && *got.Clean)
			}
			if got.Only != (tc.clean != nil && *tc.clean) {
				t.Errorf("only the commit's files: %v", got.Only)
			}
			if b, err := os.ReadFile(filepath.Join(src, "a.txt")); err != nil || string(b) != tc.file {
				t.Errorf("on the host: %q, %v", b, err)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("a filter program of the repo's ran")
			}
			if left, _ := filepath.Glob(filepath.Join(f.cfg.StateDir, "jobs", "*")); len(left) != 0 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

// onHost are the files and links in src, sorted.
func onHost(t *testing.T, src string) (names []string) {
	t.Helper()
	if err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(src, p)
			names = append(names, rel)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(names)
	return names
}

// One judge: what shipDenied lets through is on the host, and what it does not is held, for any list and any name.
func TestTheHostGetsWhatShipDeniedLetsThrough(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		deny        []string
		there, held []string
	}{
		"a folder excepted by a trailing slash": {deny: []string{"*fixtures*", "!fixtures/"}, there: []string{"t/fixtures", "fixtures/a.txt"}, held: []string{"my-fixtures"}},
		"certificates of fixtures": {deny: append(slices.Clone(config.DefaultShipDeny), "!.npmrc", "!__fixtures__/*.pem", "!__fixtures__/*/*.pem"),
			there: []string{".npmrc", "web/.npmrc", "__fixtures__/a.pem", "x/__fixtures__/a.pem", "x/__fixtures__/tls/a.pem"},
			held:  []string{"x.pem", "x/__fixtures__/a.key", "x/__fixtures__/tls/deep/a.pem", "x/b.pem"}},
		"odd names": {deny: config.DefaultShipDeny,
			there: []string{"a\nb.txt", "-rf", "--delete", "d/-n", " lead", "back\\slash", "[a]*?.txt", "+ x", "- y", "# z", "caf\u00e9", "node_modules.md"},
			held:  []string{"a\nb.pem", "-x.pem"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newShipFleet(t)
			f.cfg.Compute.ShipDeny = tc.deny
			addSpot(t, f.Fleet, "spot-1", private, t0.Add(8*time.Hour), t0)
			for _, n := range slices.Concat(tc.there, tc.held) {
				putFile(t, f.shop, n, "x\n")
			}
			f.git(t, f.shop, "add", "-f", "-A", "--", ".", ":!out")
			head := linkCommit(t, f.shop, "two")
			putFile(t, f.shop, "web/node_modules/a.js", "x\n") // not the commit's, and never shipped
			sh, src, err := f.ship(t, "j-1", f.shop)
			if err != nil {
				t.Fatal(err)
			}
			slices.Sort(sh.From.Held)
			slices.Sort(tc.held)
			if want := (shippedFrom{"shop", head, ptr(true), true, tc.held, ""}); !reflect.DeepEqual(sh.From, want) {
				t.Errorf("shipped %+v, want %+v", sh.From, want)
			}
			want := append([]string{".gitignore", "bad_test.go", "cmd/main.go"}, tc.there...)
			slices.Sort(want)
			if got := onHost(t, src); !slices.Equal(got, want) {
				t.Errorf("on the host %q, want %q", got, want)
			}
		})
	}
}

func TestAFileDeletedSinceTheLastPackLeavesTheHost(t *testing.T) {
	t.Parallel()
	f := newShipFleet(t)
	addSpot(t, f.Fleet, "spot-1", private, t0.Add(8*time.Hour), t0)
	_, src, err := f.ship(t, "j-1", f.shop)
	if err != nil {
		t.Fatal(err)
	}
	f.git(t, f.shop, "rm", "-q", "bad_test.go")
	head := linkCommit(t, f.shop, "two")
	want := []string{".gitignore", "cmd/main.go"}
	// The same job again, as after its host died, and then the next job.
	sc := f.schedConfig()
	sc.JobRoot, sc.CacheRoot = filepath.Join(f.host, "jobs"), filepath.Join(f.host, "cache")
	sh, err := f.real.Ship(context.Background(), "agent-03", f.shop, f.h, sc, "j-1", "fleet-image")
	if err != nil {
		t.Fatal(err)
	}
	next, src2, err := f.ship(t, "j-2", f.shop)
	if err != nil {
		t.Fatal(err)
	}
	for dir, got := range map[string]shippedFrom{src: sh.From, src2: next.From} {
		if got.Commit != head || got.Clean == nil || !*got.Clean || !slices.Equal(onHost(t, dir), want) {
			t.Errorf("shipped %+v, on the host %q", got, onHost(t, dir))
		}
	}
}

// What one job installed lies beside the tree, in the cache, so the next job finds it.
func TestTheNextJobFindsTheLastOnesDependencies(t *testing.T) {
	t.Parallel()
	f := newShipFleet(t)
	f.cfg.Cache.Enabled = ptr(true)
	addSpot(t, f.Fleet, "spot-1", private, t0.Add(8*time.Hour), t0)
	putFile(t, f.shop, "package-lock.json", "{}\n")
	f.git(t, f.shop, "add", "package-lock.json")
	linkCommit(t, f.shop, "two")
	first, src, err := f.ship(t, "j-1", f.shop)
	if err != nil || len(first.Mounts) != 1 || !strings.HasSuffix(first.Mounts[0].Target, "/node_modules") {
		t.Fatalf("%+v, %v", first.Mounts, err)
	}
	putFile(t, first.Mounts[0].Work, "a/index.js", "x\n") // as npm ci does, through the mount
	putFile(t, filepath.Dir(src), "exit", "0\n")
	sc := f.schedConfig()
	sc.JobRoot, sc.CacheRoot = filepath.Join(f.host, "jobs"), filepath.Join(f.host, "cache")
	if _, err := f.real.SaveCache(context.Background(), f.h, sc, "j-1", first.Mounts[0]); err != nil {
		t.Fatal(err)
	}
	next, _, err := f.ship(t, "j-2", f.shop)
	if err != nil || len(next.Mounts) != 1 {
		t.Fatalf("%+v, %v", next.Mounts, err)
	}
	if got := onHost(t, next.Mounts[0].Work); !slices.Equal(got, []string{"a/index.js"}) || next.From.Clean == nil || !*next.From.Clean {
		t.Errorf("the next job has %q, %+v", got, next.From)
	}
}

// A transfer that says it went well and left a file out, or one too many, proves nothing, and is not the change's fault.
func TestAFileLostOnTheWayIsNotProven(t *testing.T) {
	t.Parallel()
	for does, why := range map[string]string{
		`rm "$src/bad_test.go"`: "the host has 2 files, and 3 were sent",
		`touch "$src/more"`:     "the host has 4 files, and 3 were sent",
		`:`:                     "",
	} {
		f := newShipFleet(t)
		addSpot(t, f.Fleet, "spot-1", private, t0.Add(8*time.Hour), t0)
		src := filepath.Join(f.host, "jobs/j-1/src")
		script := "#!/bin/sh\nsrc='" + src + "'\nwhile [ \"$1\" != fleet-image ]; do shift; done\nshift\n" +
			"case \"$*\" in *' rsync --server '*j-1b*) src=${src%j-1/src}j-1b/src;; esac\n" +
			"case \"$*\" in *' rsync --server '*) \"$@\"; rc=$?; " + does + "; exit $rc;; esac\nexec \"$@\"\n"
		if err := os.WriteFile(filepath.Join(f.host, "docker"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		sh, _, err := f.ship(t, "j-1", f.shop)
		if err != nil {
			t.Fatal(err)
		}
		if got := sh.From; got.Commit != f.head || (got.Clean == nil) != (why != "") || got.NotCompared != why {
			t.Errorf("%s: shipped %+v, want %q", does, got, why)
		}
		if why == "" {
			continue
		}
		putFile(t, f.shop, "cmd/main.go", "package changed\n")
		if sh, _, err = f.ship(t, "j-1b", f.shop); err != nil || sh.From.Clean == nil || *sh.From.Clean || sh.From.NotCompared != "" {
			t.Errorf("%s, and a change: %+v, %v", does, sh.From, err)
		}
	}
}

// What git itself checks out is clean, whatever its attributes; and then one file of many is changed.
func TestARealCheckoutIsClean(t *testing.T) {
	t.Parallel()
	f := newShipFleet(t)
	addSpot(t, f.Fleet, "spot-1", private, t0.Add(8*time.Hour), t0)
	putFile(t, f.shop, ".gitattributes", "* text=auto\n*.bat text eol=crlf\n*.id ident\n*.u16 text working-tree-encoding=UTF-16\n")
	putFile(t, f.shop, "sub/.gitattributes", "*.bat text eol=lf\n*.cr text eol=crlf\n")
	for _, n := range []string{"a.bat", "b c.bat", "\u00e9.bat", `"q".bat`, "sub/a.bat", "sub/a.cr", "same.bat", "x.id", "check.sh"} {
		putFile(t, f.shop, n, "echo "+path.Ext(n)+" $Id$\nexit 1\n")
	}
	putFile(t, f.shop, "empty.bat", "")
	putFile(t, f.shop, "big.bat", strings.Repeat("a line of a large file\n", 20000))
	f.git(t, f.shop, "add", "-A")
	putFile(t, f.shop, "w.u16", "\xff\xfea\x00\n\x00")
	f.git(t, f.shop, "add", "w.u16")
	linkCommit(t, f.shop, "two")
	f.git(t, f.shop, "rm", "-rq", "--cached", ".")
	f.git(t, f.shop, "reset", "-q", "--hard")
	for _, n := range []string{"a.bat", "x.id", "sub/a.bat"} { // written anew
		if err := os.Remove(filepath.Join(f.shop, n)); err != nil {
			t.Fatal(err)
		}
	}
	f.git(t, f.shop, "checkout", "--", ".")
	if b, err := os.ReadFile(filepath.Join(f.shop, "a.bat")); err != nil || !strings.HasSuffix(string(b), "exit 1\r\n") {
		t.Fatalf("a.bat is %q, %v", b, err)
	}
	if sh, _, err := f.ship(t, "j-1", f.shop); err != nil || sh.From.Clean == nil || !*sh.From.Clean {
		t.Errorf("a checkout: %+v, %v", sh.From, err)
	}
	putFile(t, f.shop, "check.sh", "echo .sh $Id$\r\nexit 1\r\n")
	if sh, _, err := f.ship(t, "j-2", f.shop); err != nil || sh.From.Clean == nil || *sh.From.Clean {
		t.Errorf("check.sh with other line ends: %+v, %v", sh.From, err)
	}
}

// saysHeld is a host whose Ship kept back files of the commit.
type saysHeld struct {
	*comeAndGo
	from shippedFrom
}

func (h *saysHeld) Ship(ctx context.Context, agent, dir string, host sched.Host, sc sched.Config, id, image string) (shipped, error) {
	sh, err := h.comeAndGo.Ship(ctx, agent, dir, host, sc, id, image)
	sh.From = h.from
	return sh, err
}

func TestAJobsRecordNamesWhatWasHeldBack(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	var held []string
	for i := range 23 {
		held = append(held, fmt.Sprintf("testdata/%02d\n.pem", i))
	}
	head := strings.Repeat("a", 40)
	f.sched.hosts = &saysHeld{h, shippedFrom{"shop", head, ptr(false), true, held, ""}}
	addSpot(t, f, "spot-1", private, t0.Add(8*time.Hour), t0)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()
	b, err := f.JobBoard(fleetapi.JobQuery{})
	if err != nil || len(b.Jobs) != 1 {
		t.Fatalf("%+v, %v", b, err)
	}
	for _, got := range []*fleetapi.Job{jobState(t, f, j.ID), &b.Jobs[0]} {
		if got.Commit != head || got.Clean == nil || *got.Clean || got.HeldCount != 23 || !slices.Equal(got.Held, held[:20]) {
			t.Errorf("%+v", got)
		}
	}
}

// A file that could not be compared leaves clean out, which an older reader takes as not proven, and says why beside it.
func TestAJobsRecordSaysWhatWasNotCompared(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	f.sched.hosts = &saysHeld{h, shippedFrom{Repo: "shop", Commit: strings.Repeat("a", 40), NotCompared: "a.bin: why"}}
	addSpot(t, f, "spot-1", private, t0.Add(8*time.Hour), t0)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()
	b, err := json.Marshal(jobState(t, f, j.ID))
	if err != nil || !strings.Contains(string(b), `"not_compared":"a.bin: why"`) || strings.Contains(string(b), `"clean"`) {
		t.Errorf("%s, %v", b, err)
	}
}

// A job says which stored secrets it ran with, by name; one that did not run was given none.
func TestAJobsRecordNamesItsSecretsAndNoValue(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	putSecret(t, f, "uat-admin", "hunter2-value")
	putSecret(t, f, "npm", "npm-token-value")
	for _, n := range []string{"uat-admin", "npm"} {
		if err := f.SecretGrant(n, "T1", "", "operator", 0, t0); err != nil {
			t.Fatal(err)
		}
	}
	addSpot(t, f, "spot-1", private, t0.Add(8*time.Hour), t0)
	ctx := context.Background()
	names := []string{"LOGIN=uat-admin", "NPM_TOKEN=npm", "NODE_TOKEN=npm"}
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make", Secrets: names}, t0)
	plain := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	if got := jobState(t, f, j.ID); len(got.Secrets) != 0 {
		t.Errorf("queued, and given %v", got.Secrets)
	}
	f.tickJobs(ctx, t0.Add(time.Second))
	f.sched.wg.Wait()
	h.die("spot-1", true) // the next one never starts
	late := submit(t, f, fleetapi.JobRequest{Cmd: "make", Secrets: names}, t0)
	if err := f.CancelJob(ctx, late.ID, "operator", t0); err != nil {
		t.Fatal(err)
	}
	board, err := f.JobBoard(fleetapi.JobQuery{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{j.ID: {"uat-admin", "npm"}, plain.ID: nil, late.ID: nil}
	for _, b := range board.Jobs {
		for _, got := range []*fleetapi.Job{&b, jobState(t, f, b.ID)} {
			if !slices.Equal(got.Secrets, want[b.ID]) {
				t.Errorf("job %s (%s): %v, want %v", b.ID, b.State, got.Secrets, want[b.ID])
			}
			if out, _ := json.Marshal(got); strings.Contains(string(out), "-value") || len(want[b.ID]) == 0 && !strings.Contains(string(out), `"secrets":[]`) {
				t.Errorf("a value, or no list, in %s", out)
			}
		}
	}
	if len(board.Jobs) != 3 {
		t.Errorf("%d jobs", len(board.Jobs))
	}
}

// A committed test made a hard link to a denied file is kept back, so the job runs without it: that is not the commit.
func TestAFileHeldBackByAHardLinkIsNotClean(t *testing.T) {
	t.Parallel()
	f := newShipFleet(t)
	addSpot(t, f.Fleet, "spot-1", private, t0.Add(8*time.Hour), t0)
	putFile(t, f.shop, ".env", "x\n")
	f.git(t, f.shop, "add", "-f", ".env")
	if err := os.Remove(filepath.Join(f.shop, "bad_test.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(f.shop, ".env"), filepath.Join(f.shop, "bad_test.go")); err != nil {
		t.Fatal(err)
	}
	sh, src, err := f.ship(t, "j-1", f.shop)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(src, "bad_test.go")); !os.IsNotExist(err) {
		t.Fatalf("the test is there: %v", err)
	}
	if sh.From.Commit != f.head || sh.From.Clean == nil || *sh.From.Clean || !slices.Contains(sh.Skipped, "bad_test.go") {
		t.Errorf("shipped %+v", sh.From)
	}
}

// To a host not marked private goes only what is a public repo's commit, by fleetd's own copy of it.
func TestOnlyAPublicCommitShipsToAHostNotMarkedPrivate(t *testing.T) {
	t.Parallel()
	f := newShipFleet(t)
	addSpot(t, f.Fleet, "spot-1", "", t0.Add(8*time.Hour), t0)
	if _, _, err := f.ship(t, "j-public", f.shop); err != nil {
		t.Fatalf("a public commit: %v", err)
	}
	if _, src, err := f.ship(t, "j-bank", f.bank); !errors.Is(err, errPrivateCode) {
		t.Errorf("a private repo: %v", err)
	} else if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Errorf("a private repo left something on the host: %v", err)
	}
	// An agent that keeps swapping what the job's directory is.
	dir := filepath.Join(f.cfg.Code, ".worktrees/agent-03/swap")
	if err := os.Symlink(f.shop, dir); err != nil {
		t.Fatal(err)
	}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			to := []string{f.shop, f.bank}[i%2]
			_ = os.Symlink(to, dir+".new")
			_ = os.Rename(dir+".new", dir)
			time.Sleep(time.Duration(i%7) * time.Millisecond)
		}
	}()
	shippedN := 0
	for i := range 25 {
		_, src, err := f.ship(t, fmt.Sprint("j-swap-", i), dir)
		b, _ := os.ReadFile(filepath.Join(src, "cmd/main.go"))
		if strings.Contains(string(b), "secret") {
			t.Errorf("try %d: private code on the host (%v)", i, err)
		}
		if err == nil {
			shippedN++
		}
	}
	close(stop)
	<-done
	t.Logf("%d of 25 shipped", shippedN)
	// Private files copied into the public worktree.
	putFile(t, f.shop, "copied.go", "package secret\n")
	if _, _, err := f.ship(t, "j-copied", f.shop); !errors.Is(err, errPrivateCode) {
		t.Errorf("a private file in a public worktree: %v", err)
	}
}

// A public job whose code turned out private, or whose repo is no longer listed, waits for a host that may have it.
func TestAJobThatTurnedPrivateGoesToAPermanentHost(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	f.cfg.Code, f.cfg.Compute.PublicRepos = "/code", []string{"shop"}
	box := f.box
	f.box = func(n string) Box { return gitBox{box(n), "/code/shop/.git\n" + strings.Repeat("a", 40)} }
	addSpot(t, f, "spot-1", "", t0.Add(8*time.Hour), t0)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.sched.hosts = &refusesPrivate{h}
	ctx := context.Background()
	f.tickJobs(ctx, t0.Add(time.Second))
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.State != ledger.JobQueued || got.Host != "" || len(h.starts()) != 0 {
		t.Fatalf("%+v, starts %v", got, h.starts())
	}
	b := f.cfg.BuildHosts["build-1"]
	b.Disabled = false
	f.cfg.BuildHosts["build-1"] = b
	f.tickJobs(ctx, t0.Add(10*time.Second))
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.State != ledger.JobDone || got.Host != "build-1" {
		t.Fatalf("%+v", got)
	}
}

type refusesPrivate struct{ *comeAndGo }

func (h *refusesPrivate) Ship(ctx context.Context, agent, dir string, host sched.Host, sc sched.Config, id, image string) (shipped, error) {
	if host.Name != "build-1" {
		return shipped{}, errPrivateCode
	}
	return h.comeAndGo.Ship(ctx, agent, dir, host, sc, id, image)
}

// sameMachine answers for spot-1 with what runs on build-1.
type sameMachine struct {
	*comeAndGo
	on atomic.Bool
}

func (h *sameMachine) Containers(ctx context.Context, host sched.Host) ([]sched.Container, error) {
	if h.on.Load() && host.Name == "spot-1" {
		host.Name = "build-1"
	}
	return h.comeAndGo.Containers(ctx, host)
}

// However a second name of a machine got in, its tick stops nothing there.
func TestATickStopsNothingItDidNotStartOnThatHost(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	b := f.cfg.BuildHosts["build-1"]
	b.Disabled = false
	f.cfg.BuildHosts["build-1"] = b
	h.hold = make(chan struct{})
	same := &sameMachine{comeAndGo: h}
	f.sched.hosts = same // from the start: a runner reads it
	ctx := context.Background()
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(ctx, t0.Add(time.Second))
	running(t, f, j.ID, "build-1")
	h.mu.Lock()
	h.containers["build-1"] = append(h.containers["build-1"], sched.Container{ID: "c-other", Job: "j-other", State: "running", Owner: "another/build-1"},
		sched.Container{ID: "c-unsaid", Job: "j-unsaid", State: "running"})
	h.mu.Unlock()
	addSpot(t, f, "spot-1", private, t0.Add(8*time.Hour), t0)
	same.on.Store(true)
	for i := range 5 {
		f.tickJobs(ctx, t0.Add(time.Duration(i+1)*10*time.Second))
	}
	if h.did("kill") != 0 || h.did("cleanup") != 0 || jobState(t, f, j.ID).State != ledger.JobRunning {
		t.Errorf("job %+v, calls %v", jobState(t, f, j.ID), h.calls)
	}
}

// fleetd stopped after it had stopped the job of a host being taken away, and before it said so.
func TestAJobStoppedWithItsHostBeforeARestartIsQueuedAgain(t *testing.T) {
	t.Parallel()
	f, h := spotFleet(t)
	ctx := context.Background()
	addSpot(t, f, "spot-1", private, t0.Add(8*time.Hour), t0)
	if err := f.db.AddJob(ledger.Job{ID: "j-left", Task: "T1", Agent: "agent-03", Kind: "build", Cmd: "make", CPU: 1, MemGB: 1, DiskGB: 1,
		Timeout: time.Hour, Queued: t0, Dir: "/work/wt/shop"}); err != nil {
		t.Fatal(err)
	}
	st, host := ledger.JobRunning, "spot-1"
	if err := f.db.UpdateJob("j-left", ledger.JobUpdate{State: &st, Host: &host, Started: &t0}); err != nil {
		t.Fatal(err)
	}
	if err := f.drainHost("spot-1"); err != nil {
		t.Fatal(err)
	}
	f.tickJobs(ctx, t0.Add(time.Second))
	if got := jobState(t, f, "j-left"); got.State != ledger.JobQueued {
		t.Fatalf("%+v", got)
	}
	addSpot(t, f, "spot-2", private, t0.Add(8*time.Hour), t0)
	f.tickJobs(ctx, t0.Add(10*time.Second))
	f.sched.wg.Wait()
	if got := jobState(t, f, "j-left"); got.State != ledger.JobDone || got.Host != "spot-2" || len(h.starts()) != 1 {
		t.Fatalf("%+v, starts %v", got, h.starts())
	}
}

// hangs is comeAndGo whose dead hosts hang until the probe gives up.
type hangs struct {
	*comeAndGo
	out map[string]*atomic.Int32
}

func (h *hangs) Containers(ctx context.Context, host sched.Host) ([]sched.Container, error) {
	if h.gone(host.Name) != nil {
		if n := h.out[host.Name]; n.Add(1) > 1 {
			return nil, errors.New("two probes at once")
		}
		defer h.out[host.Name].Add(-1)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return h.fakeHosts.Containers(ctx, host)
}

func TestHostsThatHangDoNotHoldEveryTick(t *testing.T) {
	t.Parallel()
	f, fake := spotFleet(t)
	f.downWait = 100 * time.Millisecond
	h := &hangs{fake, map[string]*atomic.Int32{}}
	f.sched.hosts = h
	for _, n := range []string{"spot-1", "spot-2", "spot-3", "spot-4"} {
		addSpot(t, f, n, private, t0.Add(8*time.Hour), t0)
		h.out[n] = &atomic.Int32{}
	}
	f.schedInit()
	f.sched.mu.Lock()
	for _, n := range []string{"spot-1", "spot-2", "spot-3"} { // the first tick after they went found it out
		f.sched.down[n] = true
	}
	f.sched.mu.Unlock()
	for _, n := range []string{"spot-1", "spot-2", "spot-3"} {
		h.die(n, true)
	}
	t.Cleanup(func() { f.bgCtx(); f.bg.cancel() })
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	start := time.Now()
	for i := range 3 {
		ctx, cancel := context.WithCancel(context.Background()) // as fleetd's ticks: each has its own
		f.tickJobs(ctx, t0.Add(time.Duration(i+1)*5*time.Second))
		cancel()
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("3 ticks took %s", took)
	}
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.State != ledger.JobDone || got.Host != "spot-4" {
		t.Errorf("%+v", got)
	}
	for n, c := range h.out {
		if c.Load() > 1 {
			t.Errorf("%s: %d probes at once", n, c.Load())
		}
	}
}

// The real docker CLI and ssh are asked where a host is; here stand-ins say it as they do.
func TestDockerEndpoint(t *testing.T) {
	t.Parallel()
	docker := filepath.Join(t.TempDir(), "docker")
	if err := os.WriteFile(docker, []byte("#!/bin/sh\n[ \"$3 $4\" = 'context inspect' ] && [ \"$1\" = --context ] && echo ssh://ubuntu@$2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for want, exec := range map[string][]string{"ssh://ubuntu@spot-1": {docker, "--context", "spot-1"}, "ssh://a@b": {"docker", "-H", "ssh://a@b"}} {
		if got, err := dockerEndpoint(context.Background(), exec); got != want || err != nil {
			t.Errorf("%v: %q, %v", exec, got, err)
		}
	}
	if _, err := dockerEndpoint(context.Background(), []string{"ssh", "h", "docker"}); err == nil {
		t.Error("a wrapper has an endpoint")
	}
	if _, err := exec.LookPath("ssh"); err != nil {
		return
	}
	for target, want := range map[string]string{"ram@192.0.2.7": "192.0.2.7:22", "192.0.2.7:2222": "192.0.2.7:2222"} {
		if got := sshAddr(context.Background(), target); got != want {
			t.Errorf("%s: %s, want %s", target, got, want)
		}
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
		"/code/shop/.git\n" + good:                    {"shop", good, ptr(true), true, nil, ""},
		"/code/shop/.git\n" + other:                   {"shop", other, ptr(false), false, nil, ""},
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
