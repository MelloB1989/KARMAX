package sched

import (
	"fmt"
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
		{name: "queued jobs are ignored", jobs: []Job{{ID: "a", State: Queued}},
			obs: map[string][]Container{"build-1": nil}, want: "[]"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			acts := Reconcile(Config{}, c.jobs, c.obs, t0)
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
