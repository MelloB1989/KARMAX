package sched

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestReconcile(t *testing.T) {
	running := func(id, h string, started time.Duration) Job {
		return Job{ID: id, Host: h, State: Running, Started: t0.Add(-started)}
	}
	ctr := func(id string) Container { return Container{ID: "c-" + id, Job: id, State: "running"} }
	cases := []struct {
		name string
		jobs []Job
		obs  map[string][]Container
		want string
	}{
		{name: "all good", jobs: []Job{running("a", "build-1", time.Minute)},
			obs: map[string][]Container{"build-1": {ctr("a")}}, want: "[]"},
		{name: "lost job", jobs: []Job{running("a", "build-1", time.Minute)},
			obs: map[string][]Container{"build-1": nil}, want: "[orphaned:a@build-1]"},
		{name: "exited container is not alive", jobs: []Job{running("a", "build-1", time.Minute)},
			obs: map[string][]Container{"build-1": {{ID: "c-a", Job: "a", State: "exited"}}}, want: "[orphaned:a@build-1]"},
		{name: "dead container is not alive", jobs: []Job{running("a", "build-1", time.Minute)},
			obs: map[string][]Container{"build-1": {{ID: "c-a", Job: "a", State: "dead"}}}, want: "[orphaned:a@build-1]"},
		{name: "unreached host leaves jobs alone", jobs: []Job{running("a", "build-1", time.Minute)},
			obs: map[string][]Container{"build-2": nil}, want: "[]"},
		{name: "container without a job", obs: map[string][]Container{"build-1": {ctr("x")}},
			want: "[kill:x@build-1 c-x]"},
		{name: "container of a finished job", jobs: []Job{{ID: "a", Host: "build-1", State: Done}},
			obs: map[string][]Container{"build-1": {ctr("a")}}, want: "[kill:a@build-1 c-a]"},
		{name: "container on the wrong host", jobs: []Job{running("a", "build-1", time.Minute)},
			obs:  map[string][]Container{"build-1": {ctr("a")}, "build-2": {ctr("a")}},
			want: "[kill:a@build-2 c-a]"},
		{name: "timeout", jobs: []Job{func() Job { j := running("a", "build-1", time.Hour); j.Ask.Timeout = 30 * time.Minute; return j }()},
			obs: map[string][]Container{"build-1": {ctr("a")}}, want: "[timeout:a@build-1 c-a]"},
		{name: "timeout on an unreached host", jobs: []Job{func() Job { j := running("a", "build-1", time.Hour); j.Ask.Timeout = time.Minute; return j }()},
			want: "[timeout:a@build-1 ]"},
		{name: "placing within grace", jobs: []Job{{ID: "a", Host: "build-1", State: Placing, Started: t0.Add(-time.Minute)}},
			obs: map[string][]Container{"build-1": nil}, want: "[]"},
		{name: "placing past grace", jobs: []Job{{ID: "a", Host: "build-1", State: Placing, Started: t0.Add(-time.Hour)}},
			obs: map[string][]Container{"build-1": nil}, want: "[orphaned:a@build-1]"},
		{name: "placing with a container times out", jobs: []Job{{ID: "a", Host: "build-1", State: Placing, Started: t0.Add(-time.Hour), Ask: Ask{Timeout: time.Minute}}},
			obs: map[string][]Container{"build-1": {ctr("a")}}, want: "[timeout:a@build-1 c-a]"},
		{name: "placing without a container waits for its grace", jobs: []Job{{ID: "a", Host: "build-1", State: Placing, Started: t0.Add(-5 * time.Minute), Ask: Ask{Timeout: time.Minute}}},
			obs: map[string][]Container{"build-1": nil}, want: "[]"},
		{name: "queued jobs are ignored", jobs: []Job{{ID: "a", State: Queued}},
			obs: map[string][]Container{"build-1": nil}, want: "[]"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// The second miss in a row orphans; the first only counts.
			first, misses := Reconcile(Config{}, c.jobs, c.obs, t0, nil)
			for _, a := range first {
				if a.Kind == ActOrphaned {
					t.Errorf("orphaned on the first miss: %+v", a)
				}
			}
			acts, _ := Reconcile(Config{}, c.jobs, c.obs, t0, misses)
			var got []string
			for _, a := range acts {
				s := a.Kind + ":" + a.Job + "@" + a.Host
				if a.Kind != ActOrphaned {
					s += " " + a.Container
				}
				if a.Reason == "" {
					t.Errorf("%s has no reason", s)
				}
				got = append(got, s)
			}
			if g := fmt.Sprint(got); g != c.want && !(g == "[]" && c.want == "[]") {
				t.Errorf("got %s, want %s", g, c.want)
			}
		})
	}
}

func TestReconcileMisses(t *testing.T) {
	jobs := []Job{{ID: "a", Host: "build-1", State: Running, Started: t0}}
	exited := map[string][]Container{"build-1": {{ID: "c-a", Job: "a", State: "exited"}}}
	live := map[string][]Container{"build-1": {{ID: "c-a", Job: "a", State: "running"}}}
	cfg := Config{OrphanAfter: 3}

	acts, m := Reconcile(cfg, jobs, exited, t0, nil)
	if len(acts) != 0 || m["a"] != 1 {
		t.Fatalf("tick 1: %v %v", acts, m)
	}
	// An unreached host neither counts nor forgets.
	acts, m = Reconcile(cfg, jobs, map[string][]Container{}, t0, m)
	if len(acts) != 0 || m["a"] != 1 {
		t.Fatalf("unreached: %v %v", acts, m)
	}
	acts, m = Reconcile(cfg, jobs, exited, t0, m)
	if len(acts) != 0 || m["a"] != 2 {
		t.Fatalf("tick 2: %v %v", acts, m)
	}
	// A live container resets the count.
	if acts, m2 := Reconcile(cfg, jobs, live, t0, m); len(acts) != 0 || len(m2) != 0 {
		t.Fatalf("live: %v %v", acts, m2)
	}
	acts, m = Reconcile(cfg, jobs, exited, t0, m)
	if len(acts) != 1 || acts[0].Kind != ActOrphaned || acts[0].Container != "c-a" || !strings.Contains(acts[0].Reason, "exited") || len(m) != 0 {
		t.Fatalf("tick 3: %+v %v", acts, m)
	}
	// A job that ended drops out.
	if _, m := Reconcile(cfg, nil, exited, t0, Misses{"a": 2}); len(m) != 0 {
		t.Errorf("ended job kept: %v", m)
	}
	// A live duplicate wins over an exited one.
	both := map[string][]Container{"build-1": {{ID: "c-old", Job: "a", State: "exited"}, {ID: "c-a", Job: "a", State: "running"}}}
	if acts, m := Reconcile(Config{}, jobs, both, t0, Misses{"a": 1}); len(acts) != 0 || len(m) != 0 {
		t.Errorf("duplicate: %v %v", acts, m)
	}
}
