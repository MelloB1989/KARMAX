package sched

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// arrival is a job of the simulated queue and how long it really takes.
type arrival struct {
	Job
	takes time.Duration
}

func arrive(id, project string, cpu float64, at, takes, usual time.Duration) arrival {
	return arrival{Job{ID: id, Task: "t-" + id, Project: project, Agent: "agent-" + id, State: Queued, Usual: usual, Queued: t0.Add(at),
		Ask: Ask{CPU: cpu, MemMB: 1000, DiskMB: 100, Timeout: time.Hour}}, takes}
}

// simulate runs the queue on a made-up clock, a round every 5 seconds, and says when each job started. away takes hosts
// away. Every host is checked against its processors in every round, and no job may start twice.
func simulate(t *testing.T, cfg Config, hosts []Host, js []arrival, lasts time.Duration, away func(host string, at time.Duration) bool) (map[string]time.Duration, map[string][]Keep) {
	t.Helper()
	started, kept := map[string]time.Duration{}, map[string][]Keep{}
	past := Past{Served: map[string]time.Time{}}
	var running []arrival
	for at := time.Duration(0); at <= lasts; at += 5 * time.Second {
		now := t0.Add(at)
		hs := slices.Clone(hosts)
		for i := range hs {
			hs[i].Disabled = away != nil && away(hs[i].Name, at)
		}
		running = slices.DeleteFunc(running, func(a arrival) bool { return !now.Before(a.Started.Add(a.takes)) })
		var active, queue []Job
		for _, a := range running {
			active = append(active, a.Job)
		}
		byID := map[string]arrival{}
		for _, a := range js {
			if _, ok := started[a.ID]; !ok && !a.Queued.After(now) {
				byID[a.ID] = a
				queue = append(queue, a.Job)
			}
		}
		plan := Place(cfg, hs, active, queue, past, now)
		for _, p := range plan.Placed {
			a, ok := byID[p.Job]
			if _, twice := started[p.Job]; twice || !ok {
				t.Fatalf("%s at %s: started twice, or never queued", p.Job, at)
			}
			a.Host, a.State, a.Started = p.Host, Running, now
			started[a.ID] = at
			running = append(running, a)
			if a.Project != "" {
				past.Served[a.Project] = now
			}
		}
		past.Keeps = plan.Keeps
		for _, k := range plan.Keeps {
			if ks := kept[k.Job]; len(ks) == 0 || ks[len(ks)-1] != k {
				kept[k.Job] = append(ks, k)
			}
		}
		for _, h := range hs {
			var cpu float64
			for _, a := range running {
				if a.Host == h.Name {
					cpu += a.Ask.CPU
				}
			}
			if cpu > h.CPU {
				t.Fatalf("%s at %s: %g of %g processors", h.Name, at, cpu, h.CPU)
			}
		}
	}
	return started, kept
}

func twoHosts() []Host {
	return []Host{host("build-1", 7, 28000, 250000), host("build-2", 7, 28000, 250000)}
}

// A day on which a job that asks for 6 of 7 processors stood first, and 12 small ones of other projects behind it.
func TestTheQueueGoesOnBehindAJobThatNeedsNearlyAWholeHost(t *testing.T) {
	js := []arrival{
		arrive("long-1", "shop", 4, 0, 50*time.Minute, 50*time.Minute),
		arrive("long-2", "shop", 4, 0, 40*time.Minute, 40*time.Minute),
		arrive("big", "maps", 6, time.Minute, 10*time.Minute, 10*time.Minute),
	}
	for i := range 12 {
		js = append(js, arrive(fmt.Sprintf("small-%02d", i), []string{"blog", "mail", "wiki"}[i%3], 3, 2*time.Minute, 6*time.Minute, 6*time.Minute))
	}
	started, kept := simulate(t, Config{StarveAfter: 10 * time.Minute}, twoHosts(), js, 2*time.Hour, nil)
	if len(started) != len(js) {
		t.Fatalf("started %d of %d: %v", len(started), len(js), started)
	}
	if ks := kept["big"]; len(ks) != 1 || ks[0].Host != "build-2" || !ks[0].Since.Equal(t0.Add(11*time.Minute)) {
		t.Errorf("kept for the big job: %v, want build-2, free first, from 12:11", ks)
	}
	if started["big"] != 40*time.Minute {
		t.Errorf("the big job started at %s, want when build-2 is free", started["big"])
	}
	for id, at := range started {
		if strings.HasPrefix(id, "small-") && at >= started["big"] {
			t.Errorf("%s started at %s, not before the big job", id, at)
		}
	}
}

// A stream of small jobs for two hours never holds a large one longer than 30 minutes and the longest running job, with
// their usual times known or not.
func TestAStreamOfSmallJobsDoesNotStarveALargeOne(t *testing.T) {
	const longest = 9 * time.Minute
	for _, known := range []bool{true, false} {
		t.Run(fmt.Sprintf("usual times known %v", known), func(t *testing.T) {
			js := []arrival{arrive("big", "maps", 6, 5*time.Minute, 5*time.Minute, 0)}
			for i := range 360 {
				takes := time.Duration(3+i%7) * time.Minute
				a := arrive(fmt.Sprintf("s%03d", i), []string{"blog", "mail"}[i%2], 2, time.Duration(i)*20*time.Second, takes, 0)
				if known {
					a.Usual = takes
				}
				js = append(js, a)
			}
			started, _ := simulate(t, Config{}, twoHosts(), js, 8*time.Hour, nil)
			at, ok := started["big"]
			if waited := at - 5*time.Minute; !ok || waited > 30*time.Minute+longest {
				t.Errorf("the big job waited %s (%v), want at most %s", waited, ok, 30*time.Minute+longest)
			}
			if len(started) != len(js) {
				t.Errorf("started %d of %d", len(started), len(js))
			}
		})
	}
}

func TestAHostThatGoesAwayWhileKeptGivesWayToAnother(t *testing.T) {
	js := []arrival{
		arrive("a", "shop", 4, 0, 40*time.Minute, 40*time.Minute),
		arrive("b", "shop", 4, 0, 30*time.Minute, 30*time.Minute),
		arrive("big", "maps", 6, 0, 5*time.Minute, 5*time.Minute),
	}
	js[2].Queued = t0.Add(time.Second)
	started, kept := simulate(t, Config{StarveAfter: 10 * time.Minute}, twoHosts(), js, time.Hour, func(h string, at time.Duration) bool {
		return h == "build-2" && at >= 15*time.Minute
	})
	ks := kept["big"]
	if len(ks) != 2 || ks[0].Host != "build-2" || ks[1].Host != "build-1" || !ks[1].Since.Equal(t0.Add(15*time.Minute)) {
		t.Fatalf("kept: %v", ks)
	}
	if started["big"] != 40*time.Minute {
		t.Errorf("started at %s, want when build-1 is free", started["big"])
	}
}

func TestAKeptHostTakesOnlyWhatEndsInTime(t *testing.T) {
	hosts := twoHosts()[:1]
	run := Job{ID: "r", Host: "build-1", State: Running, Started: t0.Add(-10 * time.Minute), Usual: 20 * time.Minute, Ask: Ask{CPU: 4, Timeout: time.Hour}}
	big := arrive("big", "maps", 6, -12*time.Minute, 0, 0).Job
	past := Past{Keeps: []Keep{{"big", "build-1", t0.Add(-2 * time.Minute)}}}
	for _, c := range []struct {
		name   string
		usual  time.Duration
		edit   func(r *Job)
		starts bool
	}{
		{"ends in time", 10 * time.Minute, nil, true},
		{"ends too late", 11 * time.Minute, nil, false},
		{"no usual time", 0, nil, false},
		{"the running job has no usual time", time.Minute, func(r *Job) { r.Usual = 0 }, false},
		{"the running job is late", time.Minute, func(r *Job) { r.Usual = 5 * time.Minute }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := run
			if c.edit != nil {
				c.edit(&r)
			}
			p := Place(Config{StarveAfter: 10 * time.Minute}, hosts, []Job{r}, []Job{big, arrive("small", "blog", 2, 0, 0, c.usual).Job}, past, t0)
			if got := placed(p) == "small@build-1"; got != c.starts {
				t.Errorf("placed %q, waiting %v", placed(p), p.Waiting)
			}
			if w := p.Waiting[0]; w.Job != "big" || w.Reason != "needs 6 of 7 processors, build-1 is kept for it from 11:58" {
				t.Errorf("reason: %+v", w)
			}
			if !c.starts && !strings.HasPrefix(p.Waiting[1].Reason, "build-1 is kept for job big") {
				t.Errorf("reason: %+v", p.Waiting[1])
			}
		})
	}
}

// A job at its agent's limit has no use for a host, so none is kept for it.
func TestNoHostIsKeptForAJobAtALimit(t *testing.T) {
	run := Job{ID: "r", Agent: "agent-big", Host: "build-1", State: Running, Started: t0, Ask: Ask{CPU: 4, Timeout: time.Hour}}
	big := arrive("big", "maps", 6, -time.Hour, 0, 0).Job
	past := Past{Keeps: []Keep{{"big", "build-1", t0.Add(-time.Minute)}}}
	p := Place(Config{MaxPerAgent: 1}, twoHosts()[:1], []Job{run}, []Job{big, arrive("small", "blog", 2, 0, 0, 0).Job}, past, t0)
	if placed(p) != "small@build-1" || len(p.Keeps) != 0 {
		t.Errorf("placed %q, keeps %v", placed(p), p.Keeps)
	}
}

func TestPlaceKnowsHowManyJobsAHostTakes(t *testing.T) {
	hosts := twoHosts()
	hosts[0].MaxJobs = 1
	run := Job{ID: "r", Host: "build-1", State: Running, Started: t0, Ask: Ask{CPU: 4, Timeout: time.Hour}}
	q := []Job{arrive("a", "", 3, 0, 0, 0).Job}
	if p := Place(Config{}, hosts, []Job{run}, q, Past{}, t0); placed(p) != "a@build-2" {
		t.Errorf("placed %q: build-1 is the tighter fit, but takes no second job", placed(p))
	}
	if p := Place(Config{}, hosts[:1], []Job{run}, q, Past{}, t0); len(p.Waiting) != 1 || p.Waiting[0].Reason != "needs 1 of 1 places for jobs, no host has that free now" {
		t.Errorf("waiting %v", p.Waiting)
	}
}

func TestProjectsTakeTurns(t *testing.T) {
	q := func(id, project string, age time.Duration) Job { return arrive(id, project, 7, -age, 0, 0).Job }
	order := func(served map[string]time.Time, js ...Job) string {
		var s []string
		for _, j := range turns(Order(Config{}, js, t0), served, t0) {
			s = append(s, j.ID)
		}
		return strings.Join(s, " ")
	}
	m := time.Minute
	many := []Job{q("a1", "a", 9*m), q("a2", "a", 8*m), q("a3", "a", 7*m), q("b1", "b", 3*m), q("b2", "b", 2*m)}
	if got := order(nil, many...); got != "a1 b1 a2 b2 a3" {
		t.Errorf("turns: %s", got)
	}
	if got := order(map[string]time.Time{"a": t0.Add(-m), "b": t0.Add(-2 * m)}, many...); got != "b1 a1 b2 a2 a3" {
		t.Errorf("after a's turn: %s", got)
	}
	if got := order(nil, q("tool", "", 5*m+30*time.Second), q("a1", "a", 5*m), q("b1", "b", 5*m)); got != "a1 b1 tool" {
		t.Errorf("a task without a project, as old: %s", got)
	}
	if got := order(nil, q("tool", "", 5*m), q("a1", "a", 6*m), q("b1", "b", 3*m)); got != "a1 tool b1" {
		t.Errorf("a task without a project, older than one: %s", got)
	}

	// One place that comes free at a time, and the turns still alternate.
	var js []arrival
	for i := range 4 {
		js = append(js, arrive(fmt.Sprintf("a%d", i), "a", 7, 0, 5*m, 5*m), arrive(fmt.Sprintf("b%d", i), "b", 7, m, 5*m, 5*m))
	}
	started, _ := simulate(t, Config{}, twoHosts()[:1], js, time.Hour, nil)
	ids := make([]string, 0, len(started))
	for id := range started {
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(x, y string) int { return int(started[x] - started[y]) })
	if got := strings.Join(ids, " "); got != "a0 b0 a1 b1 a2 b2 a3 b3" {
		t.Errorf("one at a time: %s", got)
	}
}
