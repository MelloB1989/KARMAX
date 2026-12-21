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
	hosts := []Host{host("build-1", 8, 16000, 100000), func() Host { h := host("build-2", 64, 1, 1); h.Disabled = true; return h }()}
	cases := []struct {
		name   string
		active []Job
		queue  []Job
		want   string
	}{
		{name: "quiet", queue: []Job{job("a", 1, 100, time.Minute)}},
		{name: "empty queue"},
		{name: "stuck", queue: []Job{job("a", 1, 100, 11*time.Minute), job("b", 1, 100, 20*time.Minute)}, want: "stuck"},
		{name: "overloaded", queue: []Job{job("a", 6, 100, 0), job("b", 6, 100, 0)}, want: "overloaded"},
		{name: "busy hosts count", active: []Job{{ID: "r", Host: "build-1", State: Running, Ask: Ask{CPU: 8}}},
			queue: []Job{job("a", 1, 100, 0)}, want: "overloaded"},
		{name: "never fits", queue: []Job{job("huge", 32, 100, time.Hour)}, want: "never_fits"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			as, _ := Pressure(Config{}, hosts, c.active, c.queue, t0, nil)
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

func TestPressureEpisodes(t *testing.T) {
	hosts := []Host{host("build-1", 4, 8000, 100000)}
	cfg := Config{StuckAfter: 5 * time.Minute}
	q := []Job{job("a", 1, 100, 6*time.Minute)}

	a1, ep := Pressure(cfg, hosts, nil, q, t0, nil)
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
	a2, ep := Pressure(cfg, hosts, nil, q2, t0.Add(time.Minute), back)
	if len(a2) != 1 || a2[0].Key != a1[0].Key {
		t.Fatalf("second tick %+v, want key %s", a2, a1[0].Key)
	}
	// The episode ends, and a new one gets a new key.
	_, ep = Pressure(cfg, hosts, nil, nil, t0.Add(2*time.Minute), ep)
	if len(ep) != 0 {
		t.Fatalf("episodes left open: %v", ep)
	}
	a4, _ := Pressure(cfg, hosts, nil, q2, t0.Add(3*time.Minute), ep)
	if len(a4) != 1 || a4[0].Key == a1[0].Key {
		t.Fatalf("new episode %+v reused key %s", a4, a1[0].Key)
	}
}
