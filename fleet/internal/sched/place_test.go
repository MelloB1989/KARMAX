package sched

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

func host(name string, cpu float64, mem, disk int64) Host {
	return Host{Name: name, Exec: []string{"docker", "--context", name}, CPU: cpu, MemMB: mem, DiskMB: disk}
}

func job(id string, cpu float64, mem int64, age time.Duration) Job {
	return Job{ID: id, Task: "t-" + id, Agent: "agent-01", Kind: KindBuild, State: Queued,
		Ask: Ask{CPU: cpu, MemMB: mem, DiskMB: 100}, Queued: t0.Add(-age), Cmd: []string{"make"}}
}

func placed(p Plan) string {
	var s []string
	for _, x := range p.Placed {
		s = append(s, x.Job+"@"+x.Host)
	}
	return strings.Join(s, " ")
}

func TestPlace(t *testing.T) {
	big, small := host("build-1", 16, 32000, 100000), host("build-2", 4, 8000, 100000)
	cases := []struct {
		name    string
		cfg     Config
		hosts   []Host
		active  []Job
		queue   []Job
		want    string
		waiting []string
		never   []string
	}{
		{name: "best fit picks the tighter host", hosts: []Host{big, small},
			queue: []Job{job("a", 2, 2000, time.Minute)}, want: "a@build-2"},
		{name: "spills to the next host when full", hosts: []Host{big, small},
			queue: []Job{job("a", 4, 2000, 3*time.Minute), job("b", 4, 2000, 2*time.Minute)}, want: "a@build-2 b@build-1"},
		{name: "priority before age", hosts: []Host{small},
			queue: []Job{job("old", 4, 1000, 2*time.Minute), func() Job { j := job("hi", 4, 1000, time.Minute); j.Priority = 5; return j }()},
			want:  "hi@build-2", waiting: []string{"old"}},
		{name: "aging beats priority", hosts: []Host{small},
			queue: []Job{job("old", 4, 1000, 40*time.Minute), func() Job { j := job("hi", 4, 1000, time.Minute); j.Priority = 5; return j }()},
			want:  "old@build-2", waiting: []string{"hi"}},
		{name: "never fits", hosts: []Host{big, small},
			queue: []Job{job("huge", 64, 1000, 0)}, never: []string{"huge"}},
		{name: "disabled host is skipped but could fit", hosts: []Host{func() Host { h := big; h.Disabled = true; return h }(), small},
			queue: []Job{job("a", 8, 1000, 0), job("b", 1, 100, 0)}, want: "b@build-2", waiting: []string{"a"}},
		{name: "too big even for a disabled host", hosts: []Host{func() Host { h := big; h.Disabled = true; return h }()},
			queue: []Job{job("a", 64, 1000, 0)}, never: []string{"a"}},
		{name: "zero capacity is untracked", hosts: []Host{host("build-u", 0, 0, 0)},
			queue: []Job{job("a", 64, 1<<20, time.Minute), job("b", 64, 1<<20, 0)}, want: "a@build-u b@build-u"},
		{name: "zero disk is untracked, cpu still counts", hosts: []Host{host("build-d", 4, 8000, 0)},
			queue: []Job{func() Job { j := job("a", 4, 100, time.Minute); j.Ask.DiskMB = 1 << 30; return j }(), job("b", 1, 100, 0)},
			want:  "a@build-d", waiting: []string{"b"}},
		{name: "labels must match", hosts: []Host{big, func() Host { h := small; h.Labels = map[string]string{"arch": "arm64"}; return h }()},
			queue: []Job{func() Job { j := job("a", 1, 100, 0); j.Ask.Labels = map[string]string{"arch": "arm64"}; return j }()},
			want:  "a@build-2"},
		{name: "label nobody has", hosts: []Host{big},
			queue: []Job{func() Job { j := job("a", 1, 100, 0); j.Ask.Labels = map[string]string{"gpu": "yes"}; return j }()},
			never: []string{"a"}},
		{name: "active jobs reserve", hosts: []Host{small},
			active: []Job{{ID: "r", Host: "build-2", State: Running, Ask: Ask{CPU: 3, MemMB: 1000}}},
			queue:  []Job{job("a", 2, 1000, 0)}, waiting: []string{"a"}},
		{name: "overcommit fraction", cfg: Config{Overcommit: 0.5}, hosts: []Host{small},
			queue: []Job{job("a", 2, 1000, time.Minute), job("b", 1, 1000, 0)}, want: "a@build-2", waiting: []string{"b"}},
		{name: "overcommit above one", cfg: Config{Overcommit: 2}, hosts: []Host{small},
			queue: []Job{job("a", 6, 1000, 0)}, want: "a@build-2"},
		{name: "memory caps too", hosts: []Host{small},
			queue: []Job{job("a", 1, 6000, time.Minute), job("b", 1, 6000, 0)}, want: "a@build-2", waiting: []string{"b"}},
		{name: "task cap", cfg: Config{MaxPerTask: 1}, hosts: []Host{big},
			active: []Job{{ID: "r", Task: "t-a", Host: "build-1", State: Running}},
			queue:  []Job{job("a", 1, 100, 0)}, waiting: []string{"a"}},
		{name: "agent cap", cfg: Config{MaxPerAgent: 2}, hosts: []Host{big},
			queue: []Job{job("a", 1, 100, 3*time.Minute), job("b", 1, 100, 2*time.Minute), job("c", 1, 100, time.Minute)},
			want:  "a@build-1 b@build-1", waiting: []string{"c"}},
		{name: "starving job holds its hosts", hosts: []Host{small},
			active: []Job{{ID: "r", Host: "build-2", State: Running, Ask: Ask{CPU: 2}}},
			queue:  []Job{job("starved", 4, 1000, time.Hour), job("tiny", 1, 100, 0)}, waiting: []string{"starved", "tiny"}},
		{name: "young job lets smaller ones backfill", hosts: []Host{small},
			active: []Job{{ID: "r", Host: "build-2", State: Running, Ask: Ask{CPU: 2}}},
			queue:  []Job{job("big", 4, 1000, time.Minute), job("tiny", 1, 100, 0)}, want: "tiny@build-2", waiting: []string{"big"}},
		{name: "starving job holds only hosts it could use", hosts: []Host{small, func() Host { h := host("build-3", 2, 8000, 1000); return h }()},
			active: []Job{{ID: "r", Host: "build-2", State: Running, Ask: Ask{CPU: 2}}},
			queue:  []Job{job("starved", 4, 1000, time.Hour), job("tiny", 1, 100, 0)}, want: "tiny@build-3", waiting: []string{"starved"}},
		{name: "ties go to the first name", hosts: []Host{host("build-b", 4, 4000, 1000), host("build-a", 4, 4000, 1000)},
			queue: []Job{job("a", 1, 100, 0)}, want: "a@build-a"},
		{name: "no hosts", queue: []Job{job("a", 1, 100, 0)}, never: []string{"a"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := Place(c.cfg, c.hosts, c.active, c.queue, Past{}, t0)
			if got := placed(p); got != c.want {
				t.Errorf("placed %q, want %q", got, c.want)
			}
			if got := ids(p.Waiting); got != strings.Join(c.waiting, " ") {
				t.Errorf("waiting %q, want %q (%v)", got, c.waiting, p.Waiting)
			}
			if got := ids(p.NeverFits); got != strings.Join(c.never, " ") {
				t.Errorf("never %q, want %q", got, c.never)
			}
			for _, u := range append(p.Waiting, p.NeverFits...) {
				if u.Reason == "" {
					t.Errorf("%s has no reason", u.Job)
				}
			}
		})
	}
}

func TestPlaceCauses(t *testing.T) {
	dis := host("build-9", 64, 64000, 100000)
	dis.Disabled = true
	hosts := []Host{host("build-1", 4, 8000, 100000), dis}
	cfg := Config{MaxPerTask: 1, MaxPerAgent: 1}
	act := []Job{{ID: "r", Task: "t-r", Agent: "agent-01", Host: "build-1", State: Running, Ask: Ask{CPU: 3}}}
	q := []Job{job("room", 2, 100, 4*time.Minute), job("dis", 32, 100, 3*time.Minute), job("huge", 128, 100, 2*time.Minute)}
	q[0].Agent, q[1].Agent, q[2].Agent = "agent-02", "agent-03", "agent-04"
	capped := job("cap", 1, 100, time.Minute)
	capped.Task = "t-r"
	capped.Agent = "agent-05"
	agentCapped := job("acap", 1, 100, 0)
	p := Place(cfg, hosts, act, append(q, capped, agentCapped), Past{}, t0)
	got := map[string]string{}
	for _, u := range append(p.Waiting, p.NeverFits...) {
		got[u.Job] = u.Cause
	}
	want := map[string]string{"room": CauseRoom, "dis": CauseDisabled, "huge": CauseTooBig, "cap": CauseTaskCap, "acap": CauseAgentCap}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("causes %v, want %v", got, want)
	}
	for _, u := range p.Waiting {
		if u.Capacity() != (u.Cause == CauseRoom || u.Cause == CauseDisabled) {
			t.Errorf("%s: capacity %v", u.Job, u.Capacity())
		}
	}
}

// TestPlaceStarvingHoldsOneHost: a starving job keeps only the host free first
// from the small jobs; the other 19 hosts take them.
func TestPlaceStarvingHoldsOneHost(t *testing.T) {
	var hosts []Host
	var active []Job
	for i := range 20 {
		h := host(fmt.Sprintf("build-%02d", i), 8, 16000, 100000)
		hosts = append(hosts, h)
		usual := 40 * time.Minute
		if i == 7 {
			usual = 20 * time.Minute // free for the big job first
		}
		active = append(active, Job{ID: fmt.Sprintf("r%02d", i), Task: "t-r", Host: h.Name, State: Running, Started: t0, Usual: usual, Ask: Ask{CPU: 4}})
	}
	queue := []Job{job("big", 8, 1000, time.Hour)}
	for i := range 80 {
		queue = append(queue, job(fmt.Sprintf("s%02d", i), 1, 100, 0))
	}
	// 19 hosts with 4 free cpus each take 76 of the 80; build-07 takes none.
	p := Place(Config{}, hosts, active, queue, Past{}, t0)
	used := map[string]int{}
	for _, x := range p.Placed {
		used[x.Host]++
	}
	if len(p.Placed) != 76 || len(used) != 19 || used["build-07"] != 0 {
		t.Fatalf("placed %d on %d hosts: %v", len(p.Placed), len(used), used)
	}
	if p.Waiting[0].Job != "big" || p.Waiting[0].Cause != CauseRoom || len(p.Waiting) != 5 {
		t.Errorf("waiting %v", p.Waiting)
	}

	// A second starving job waits for the first: it keeps no other host.
	queue = append(queue, job("big2", 8, 1000, 50*time.Minute))
	p = Place(Config{}, hosts, active, queue, Past{}, t0)
	clear(used)
	for _, x := range p.Placed {
		used[x.Host]++
	}
	if len(p.Placed) != 76 || len(used) != 19 || used["build-07"] != 0 {
		t.Errorf("placed %d on %d hosts: %v", len(p.Placed), len(used), used)
	}
}

func ids(us []Unplaced) string {
	var s []string
	for _, u := range us {
		s = append(s, u.Job)
	}
	return strings.Join(s, " ")
}

func TestPlaceReasons(t *testing.T) {
	cfg := Config{MaxPerTask: 1, MaxPerAgent: 1}
	j := job("a", 64, 100, 0)
	j.Ask.Labels = map[string]string{"gpu": "yes", "arch": "amd64"}
	p := Place(cfg, []Host{host("build-1", 4, 1000, 1000)}, nil, []Job{j}, Past{}, t0)
	if r := p.NeverFits[0].Reason; !strings.Contains(r, "cpu=64") || !strings.Contains(r, "labels=arch=amd64,gpu=yes") {
		t.Errorf("reason %q", r)
	}
	act := []Job{{ID: "r", Task: "t-a", Agent: "agent-09", State: Running}}
	p = Place(cfg, []Host{host("build-1", 4, 1000, 1000)}, act, []Job{job("a", 1, 1, 0)}, Past{}, t0)
	if r := p.Waiting[0].Reason; !strings.Contains(r, "task t-a") {
		t.Errorf("reason %q", r)
	}
	act[0].Task = "other"
	act[0].Agent = "agent-01"
	p = Place(cfg, []Host{host("build-1", 4, 1000, 1000)}, act, []Job{job("a", 1, 1, 0)}, Past{}, t0)
	if r := p.Waiting[0].Reason; !strings.Contains(r, "agent agent-01") {
		t.Errorf("reason %q", r)
	}
}

func TestPlaceDeterministic(t *testing.T) {
	hosts, queue := benchInput()
	a := Place(Config{}, hosts, nil, queue, Past{}, t0)
	for range 5 {
		if b := Place(Config{}, hosts, nil, queue, Past{}, t0); fmt.Sprint(a) != fmt.Sprint(b) {
			t.Fatal("placement differs between runs")
		}
	}
	if len(a.Placed) == 0 || len(a.Waiting) == 0 {
		t.Fatalf("placed %d waiting %d", len(a.Placed), len(a.Waiting))
	}
}

func TestOrderTiesByID(t *testing.T) {
	q := []Job{job("b", 1, 1, 0), job("a", 1, 1, 0), {ID: "z"}}
	got := Order(Config{}, q, t0)
	if got[0].ID != "z" || got[1].ID != "a" || got[2].ID != "b" {
		t.Errorf("order %v %v %v", got[0].ID, got[1].ID, got[2].ID)
	}
}

func benchInput() ([]Host, []Job) {
	var hosts []Host
	for i := range 20 {
		hosts = append(hosts, host(fmt.Sprintf("build-%02d", i), float64(8+i%3*8), int64(16000+i%4*16000), 200000))
	}
	var queue []Job
	for i := range 500 {
		j := job(fmt.Sprintf("j%03d", i), float64(1+i%8), int64(500+i%7*1500), time.Duration(i%60)*time.Minute)
		j.Task, j.Priority = fmt.Sprintf("task-%d", i%40), i%3
		queue = append(queue, j)
	}
	return hosts, queue
}

func BenchmarkPlace(b *testing.B) {
	hosts, queue := benchInput()
	cfg := Config{MaxPerTask: 4}
	b.ReportAllocs()
	for b.Loop() {
		Place(cfg, hosts, nil, queue, Past{}, t0)
	}
}
