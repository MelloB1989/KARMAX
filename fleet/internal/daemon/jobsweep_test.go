package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// leftHosts is fakeHosts whose job folders stay listed until they are removed; those in foreign cannot be.
type leftHosts struct {
	*fakeHosts
	foreign []string
}

func (h *leftHosts) Cleanup(ctx context.Context, host sched.Host, sc sched.Config, id string) error {
	_ = h.fakeHosts.Cleanup(ctx, host, sc, id)
	if slices.Contains(h.foreign, id) {
		return errors.New("docker: exit status 1: rm: cannot remove '" + id + "': Permission denied")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.jobFiles = slices.DeleteFunc(slices.Clone(h.jobFiles), func(s string) bool { return s == id })
	return nil
}

func TestTheSweepClearsAFewFoldersAtATimeAndNamesAStuckOneOnceADay(t *testing.T) {
	t.Parallel()
	f, fake, _ := jobFleet(t, nil)
	hosts := &leftHosts{fakeHosts: fake, foreign: []string{"j-foreign"}}
	f.sched.hosts = hosts
	now := t0
	f.sched.clock = func() time.Time { return now }
	var mu sync.Mutex
	var logs []string
	f.Log = func(format string, a ...any) {
		mu.Lock()
		defer mu.Unlock()
		if l := fmt.Sprintf(format, a...); strings.Contains(l, "cleanup on") {
			logs = append(logs, l)
		}
	}
	add := func(id, state string) {
		t.Helper()
		if err := f.db.AddJob(ledger.Job{ID: id, Agent: "agent-03", Kind: "build", Cmd: "make", Queued: t0}); err != nil {
			t.Fatal(err)
		}
		host := "build-1"
		if err := f.db.UpdateJob(id, ledger.JobUpdate{State: &state, Host: &host, Started: &t0}); err != nil {
			t.Fatal(err)
		}
		fake.jobFiles = append(fake.jobFiles, id)
	}
	add("j-foreign", ledger.JobDone)
	add("j-running", ledger.JobRunning)
	for i := range 6 {
		add(fmt.Sprintf("j-old-%d", i), ledger.JobDone)
	}
	fake.jobFiles = append(fake.jobFiles, "j-of-another-fleet")
	f.schedInit()
	// at sweeps at t0+d, waits for it, and checks how often folders were tried and a stuck one was named so far.
	at := func(d time.Duration, tried, named int) {
		t.Helper()
		now = t0.Add(d)
		f.sweepBuildHosts(map[string][]sched.Container{"build-1": nil})
		f.sched.wg.Wait()
		if n := fake.did("cleanup "); n != tried || len(logs) != named {
			t.Fatalf("after %s: %d tried, want %d; %d named, want %d: %q", d, n, tried, len(logs), named, logs)
		}
	}
	at(0, 3, 1)
	at(5*time.Second, 3, 1)
	at(time.Minute, 6, 1)
	at(2*time.Minute, 7, 1)
	at(2*time.Hour, 7, 1)
	at(23*time.Hour, 7, 1)
	at(25*time.Hour, 8, 2)
	if !strings.Contains(logs[0], "j-foreign") || !strings.Contains(logs[0], "Permission denied") {
		t.Errorf("logged %q", logs[0])
	}
	if want := []string{"j-foreign", "j-running", "j-of-another-fleet"}; !slices.Equal(fake.jobFiles, want) {
		t.Errorf("left %q, want %q", fake.jobFiles, want)
	}

	// A job that ended whose runner still cleans up is its runner's.
	add("j-ending", ledger.JobDone)
	f.sched.live["j-ending"] = func(error) {}
	at(27*time.Hour, 8, 2)
	delete(f.sched.live, "j-ending")
	at(29*time.Hour, 9, 2)
}

// hungList is fakeHosts whose list of job files does not come while hang is set.
type hungList struct {
	*fakeHosts
	hang  bool
	lists int
}

func (h *hungList) JobFiles(ctx context.Context, _ sched.Host, _ sched.Config) ([]string, error) {
	h.lists++
	if h.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return nil, nil
}

func TestAListOfJobFilesThatHangsDoesNotHoldTheTick(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, fake, _ := jobFleet(t, nil)
		hosts := &hungList{fakeHosts: fake}
		f.sched.hosts = hosts
		f.sched.clock = time.Now
		f.schedInit()
		// sweep sweeps after d, checks that it did not wait, and how many lists were begun so far.
		sweep := func(d time.Duration, lists int) {
			t.Helper()
			time.Sleep(d)
			start := time.Now()
			f.sweepBuildHosts(map[string][]sched.Container{"build-1": nil})
			if held := time.Since(start); held != 0 {
				t.Errorf("the tick was held for %s", held)
			}
			synctest.Wait()
			if hosts.lists != lists {
				t.Errorf("%d lists begun, want %d", hosts.lists, lists)
			}
		}
		sweep(0, 1)
		hosts.hang = true
		sweep(sweepEvery, 2)
		sweep(time.Minute, 2)               // the list still hangs
		sweep(time.Minute+5*time.Second, 2) // it failed 5 seconds ago
		sweep(sweepPause-10*time.Second, 2) // just before the pause ends
		hosts.hang = false
		sweep(10*time.Second, 3)
		sweep(sweepPause, 3) // a good list is good for an hour
		f.sched.wg.Wait()
	})
}
