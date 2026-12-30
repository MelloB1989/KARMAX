package sched

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func kindsOf(as []Alert) string {
	var s []string
	for _, a := range as {
		s = append(s, a.Kind)
	}
	return strings.Join(s, " ")
}

func TestPressure(t *testing.T) {
	hosts := []Host{host("build-1", 8, 16000, 100000), func() Host { h := host("build-2", 64, 64000, 100000); h.Disabled = true; return h }()}
	cases := []struct {
		name   string
		active []Job
		queue  []Job
		want   string
	}{
		{name: "quiet", queue: []Job{job("a", 1, 100, time.Minute)}},
		{name: "empty queue"},
		{name: "stuck", active: []Job{{ID: "r", Host: "build-1", State: Running, Ask: Ask{CPU: 7.5}}},
			queue: []Job{job("a", 1, 100, 11*time.Minute), job("b", 1, 100, 20*time.Minute)}, want: "stuck overloaded"},
		{name: "old job that places now is not stuck", queue: []Job{job("a", 1, 100, time.Hour)}},
		{name: "only the disabled host fits", queue: []Job{job("a", 16, 100, time.Hour)}, want: "stuck overloaded"},
		{name: "overloaded", queue: []Job{job("a", 6, 100, 0), job("b", 6, 100, 0)}, want: "overloaded"},
		{name: "busy hosts count", active: []Job{{ID: "r", Host: "build-1", State: Running, Ask: Ask{CPU: 8}}},
			queue: []Job{job("a", 1, 100, 0)}, want: "overloaded"},
		{name: "never fits", queue: []Job{job("huge", 128, 100, time.Hour)}, want: "never_fits"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			as, _ := Pressure(Config{}, hosts, c.active, c.queue, Past{}, t0, nil)
			if got := kindsOf(as); got != c.want {
				t.Errorf("alerts %q, want %q", got, c.want)
			}
			for _, a := range as {
				if a.Key == "" || a.Msg == "" {
					t.Errorf("alert %+v missing key or message", a)
				}
			}
		})
	}
}

func TestPressureCaps(t *testing.T) {
	hosts := []Host{host("build-1", 8, 16000, 100000)}
	cfg := Config{MaxPerTask: 1, MaxPerAgent: 2}
	act := []Job{{ID: "r", Task: "t-a", Agent: "agent-01", Host: "build-1", State: Running, Ask: Ask{CPU: 1}}}
	q := []Job{job("a", 6, 100, time.Hour), job("b", 6, 100, time.Hour), job("c", 6, 100, time.Hour)}
	q[0].Task = "t-a"
	// a is held by its task cap, c by the agent cap: only b, which places, is left.
	if as, _ := Pressure(cfg, hosts, act, q, Past{}, t0, nil); len(as) != 0 {
		t.Errorf("cap-held jobs raised %+v", as)
	}
}

func TestPressureUntracked(t *testing.T) {
	hosts := []Host{host("build-1", 4, 0, 0)}
	act := []Job{{ID: "r", Host: "build-1", State: Running, Ask: Ask{CPU: 2}}}
	q := []Job{job("a", 2, 1<<20, 0), job("b", 2, 1<<20, 0)}
	as, _ := Pressure(Config{}, hosts, act, q, Past{}, t0, nil)
	if kindsOf(as) != "overloaded" || !strings.Contains(as[0].Msg, "1 queued jobs") {
		t.Errorf("alerts %+v", as)
	}
	hosts[0].CPU = 0
	if as, _ := Pressure(Config{}, hosts, act, q, Past{}, t0, nil); len(as) != 0 {
		t.Errorf("untracked host alerted %+v", as)
	}
	if as, _ := Pressure(Config{}, nil, nil, []Job{job("a", 1, 1, time.Hour)}, Past{}, t0, nil); kindsOf(as) != "never_fits" {
		t.Errorf("no hosts: %+v", as)
	}
}

func TestPressureEpisodes(t *testing.T) {
	hosts := []Host{host("build-1", 4, 8000, 100000)}
	cfg := Config{StuckAfter: 5 * time.Minute}
	full := []Job{{ID: "r", Host: "build-1", State: Running, Ask: Ask{CPU: 4}}}
	q := []Job{job("a", 1, 100, 6*time.Minute)}

	a1, ep := Pressure(cfg, hosts, full, q, Past{}, t0, nil)
	if len(a1) == 2 {
		a1 = a1[:1] // stuck comes first; overloaded rides along
	}
	if len(a1) != 1 || a1[0].Job != "a" || !a1[0].Since.Equal(t0) {
		t.Fatalf("first tick %+v", a1)
	}
	b, err := json.Marshal(ep)
	if err != nil {
		t.Fatal(err)
	}
	var back Episodes
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	// A different oldest job in the same episode keeps the key.
	q2 := []Job{job("b", 1, 100, 7*time.Minute)}
	a2, ep := Pressure(cfg, hosts, full, q2, Past{}, t0.Add(time.Minute), back)
	if len(a2) != 2 || a2[0].Key != a1[0].Key {
		t.Fatalf("second tick %+v, want key %s", a2, a1[0].Key)
	}
	// The episode ends, and a new one gets a new key.
	_, ep = Pressure(cfg, hosts, full, nil, Past{}, t0.Add(2*time.Minute), ep)
	if len(ep) != 0 {
		t.Fatalf("episodes left open: %v", ep)
	}
	a4, _ := Pressure(cfg, hosts, full, q2, Past{}, t0.Add(3*time.Minute), ep)
	if len(a4) != 2 || a4[0].Key == a1[0].Key {
		t.Fatalf("new episode %+v reused key %s", a4, a1[0].Key)
	}
}
