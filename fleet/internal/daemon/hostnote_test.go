package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// brokenHosts is fakeHosts whose probe and job file listing fail as set.
type brokenHosts struct {
	*fakeHosts
	probe, files error
}

func (h *brokenHosts) Containers(ctx context.Context, host sched.Host) ([]sched.Container, error) {
	if h.probe != nil {
		return nil, h.probe
	}
	return h.fakeHosts.Containers(ctx, host)
}

func (h *brokenHosts) JobFiles(context.Context, sched.Host, sched.Config) ([]string, error) {
	return nil, h.files
}

func TestABuildHostsStateAndErrors(t *testing.T) {
	t.Parallel()
	timeout := fmt.Errorf("docker: %w", noAnswer{probeTimeout})
	noImage := errors.New("docker: exit status 125: Unable to find image 'fleet-image' locally")
	for _, tc := range []struct {
		name         string
		wake, busy   bool
		failed       bool // its last wake failed
		hosted       bool // build-1 is under hosts too
		probe, files error
		asleep       bool
		want         string // the error shown; "" for none
		log          string // the one line logged; "" for none
	}{
		{name: "healthy", wake: true},
		{name: "asleep", wake: true, probe: timeout, asleep: true, log: "build host build-1 is asleep: it wakes on demand"},
		{name: "asleep, ssh gave up first", wake: true, probe: errors.New("docker: exit status 255: ssh: connect to host build-1 port 22: Connection timed out"),
			asleep: true, log: "build host build-1 is asleep: it wakes on demand"},
		{name: "timeout with a job on it", wake: true, busy: true, probe: timeout, want: "no answer in 30s", log: "build host build-1: no answer in 30s"},
		{name: "timeout and no wake", probe: timeout, want: "no answer in 30s", log: "build host build-1: no answer in 30s"},
		{name: "its wake failed", wake: true, failed: true, probe: timeout, want: "no answer in 30s and its last wake failed: check its wake command",
			log: "build host build-1: no answer in 30s and its last wake failed: check its wake command"},
		{name: "image missing", wake: true, files: noImage, want: "image fleet-image not on build-1: docker save fleet-image | docker --context build-1 load",
			log: "build host build-1: list job files: image fleet-image not on build-1: docker save fleet-image | docker --context build-1 load"},
		{name: "image missing on a host image ship knows", hosted: true, files: noImage, want: "image fleet-image not on build-1: fleetctl image ship build-1 --tag fleet-image",
			log: "build host build-1: list job files: image fleet-image not on build-1: fleetctl image ship build-1 --tag fleet-image"},
		{name: "docker refused", wake: true, probe: errors.New("docker: exit status 1: Cannot connect to the Docker daemon at tcp://192.0.2.7:2375"),
			want: "docker refused: check `docker --context build-1 version`", log: "build host build-1: docker refused: check `docker --context build-1 version`"},
		{name: "ssh auth", wake: true, probe: errors.New("docker: exit status 255: fleetbuild@build-1: Permission denied (publickey)."),
			want: "ssh to build-1 was refused: check its key and host key", log: "build host build-1: ssh to build-1 was refused: check its key and host key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, hosts, _ := jobFleet(t, func(c *config.Config) {
				if tc.wake {
					bh := c.BuildHosts["build-1"]
					bh.Wake = []string{"/bin/true"}
					c.BuildHosts["build-1"] = bh
				}
				if tc.hosted {
					c.Hosts["build-1"] = config.Host{Exec: []string{"docker", "--context", "build-1"}}
				}
			})
			f.sched.hosts = &brokenHosts{hosts, tc.probe, tc.files}
			if tc.failed {
				f.wake.hosts = map[string]*wakeHost{"build-1": {fails: 1, last: time.Now()}}
			}
			if tc.busy {
				j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
				st, host := ledger.JobRunning, "build-1"
				if err := f.db.UpdateJob(j.ID, ledger.JobUpdate{State: &st, Host: &host, Started: &t0}); err != nil {
					t.Fatal(err)
				}
			}
			var mu sync.Mutex
			var logs []string
			f.Log = func(format string, args ...any) {
				mu.Lock()
				defer mu.Unlock()
				if l := fmt.Sprintf(format, args...); strings.HasPrefix(l, "build host") {
					logs = append(logs, l)
				}
			}
			f.schedInit()
			for i := range 4 {
				at := t0.Add(time.Duration(i) * 10 * time.Second)
				f.tickStarted()
				f.observeSweep(at)
				f.tickEnded(at, 0)
			}
			var want []string
			if tc.log != "" {
				want = []string{tc.log}
			}
			if strings.Join(logs, "\n") != strings.Join(want, "\n") {
				t.Errorf("logged %q, want %q", logs, want)
			}
			s := f.Snapshot(t0, true, nil, fleetapi.Me{})
			if len(s.BuildHosts) != 1 || s.BuildHosts[0].Asleep != tc.asleep || s.BuildHosts[0].Error != tc.want || tc.asleep && s.BuildHosts[0].Reachable {
				t.Errorf("snapshot shows %+v", s.BuildHosts)
			}
			var errs []string
			if tc.want != "" {
				errs = []string{"build host build-1: " + tc.want}
			}
			if strings.Join(s.Fleetd.TickErrors, "\n") != strings.Join(errs, "\n") {
				t.Errorf("tick errors %q, want %q", s.Fleetd.TickErrors, errs)
			}
			if tc.asleep && strings.Contains(strings.Join(s.Fleetd.Warnings, " "), "build-1") {
				t.Errorf("the banner names a sleeping host: %q", s.Fleetd.Warnings)
			}
			b, err := f.JobBoard(fleetapi.JobQuery{})
			if err != nil || b.Hosts[0].Asleep != tc.asleep || b.Hosts[0].Error != tc.want {
				t.Errorf("board shows %+v, %v", b.Hosts, err)
			}
			if g := f.Snapshot(t0, false, []string{"agent-03"}, fleetapi.Me{Role: fleetapi.RoleGuest}); len(g.BuildHosts) != 0 {
				t.Errorf("a guest sees build hosts: %+v", g.BuildHosts)
			}
		})
	}
}

// observeSweep is tickJobs up to its errors, without the jobs.
func (f *Fleet) observeSweep(now time.Time) {
	f.sweepBuildHosts(context.Background(), f.observeBuildHosts(context.Background(), now))
	f.tickHostErrs(now)
}

// A sleeping build host that is under hosts too is not asked for its docker stats, which would hold the tick to its deadline.
func TestDockerStatsLeavesASleepingBuildHostAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		host  string
		down  map[string]bool
		err   error
		calls int
		want  string
	}{
		{"asleep", "build-1", map[string]bool{"build-1": true}, nil, 0, ""},
		{"not probed yet", "build-1", nil, nil, 0, ""},
		{"stopped since its last probe", "build-1", map[string]bool{"build-1": false}, context.DeadlineExceeded, 1, ""},
		{"up, stats broken", "build-1", map[string]bool{"build-1": false}, errors.New("no stats"), 1, "no stats"},
		{"an agents' host that is silent", "pc2", nil, context.DeadlineExceeded, 1, "no answer in 0s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _, _ := jobFleet(t, func(c *config.Config) {
				bh := c.BuildHosts["build-1"]
				bh.Wake = []string{"/bin/true"}
				c.BuildHosts["build-1"] = bh
			})
			f.sched.down = tc.down
			calls := 0
			f.HostStats = func(context.Context, string) ([]ledger.HostSample, error) { calls++; return nil, tc.err }
			_, err := f.hostStats(context.Background(), tc.host)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tc.want || calls != tc.calls {
				t.Errorf("error %q after %d calls, want %q after %d", got, calls, tc.want, tc.calls)
			}
		})
	}
}

func TestRunNamesATimeoutAndLeavesNoEmptyReason(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := run(ctx, []string{"sleep", "10"}, nil); err == nil || err.Error() != "sleep: no answer in 0s" || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a timeout reads %v", err)
	}
	if _, err := run(context.Background(), []string{"false"}, nil); err == nil || err.Error() != "false: exit status 1" {
		t.Errorf("a silent failure reads %v", err)
	}
}

// A tick between two probes still has the error the last one found.
func TestABuildHostsErrorStaysBetweenProbes(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, func(c *config.Config) { c.Compute.Every = time.Minute })
	f.sched.hosts = &brokenHosts{fakeHosts: hosts, probe: noAnswer{probeTimeout}}
	for i := range 2 {
		at := t0.Add(time.Duration(i) * 30 * time.Second)
		f.tickStarted()
		f.tickJobs(context.Background(), at)
		f.tickEnded(at, 0)
		if e := f.Snapshot(at, true, nil, fleetapi.Me{}).Fleetd.TickErrors; len(e) != 1 || e[0] != "build host build-1: no answer in 30s" {
			t.Errorf("tick %d: errors %q", i, e)
		}
	}
}
