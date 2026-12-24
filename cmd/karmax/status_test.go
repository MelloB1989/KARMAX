package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func statusText(t *testing.T, body string) string {
	t.Helper()
	var res map[string]any
	if err := json.Unmarshal([]byte(body), &res); err != nil {
		t.Fatal(err)
	}
	return renderStatus(res)
}

const cleanSystem = `"system":{"since":"2026-08-10T09:00:00Z","failed_runs":[],"failed_turns":[],"dead_letters":[],"log_errors":[],"log_errors_since":"2026-08-10T09:00:00Z","finished_one_shots":[]}`

func TestAllHealthyOnlyWhenItIs(t *testing.T) {
	loops := `"loops":[{"name":"watch"},{"name":"recipe:digest"}]`
	if out := statusText(t, `{`+loops+`,`+cleanSystem+`}`); !strings.Contains(out, "\n2 loops, all healthy\n") {
		t.Errorf("clean status:\n%s", out)
	}
	one := `[{"name":"main","count":3,"last_error":"boom","last_at":"2026-08-10T10:00:00Z"}]`
	for _, key := range []string{"failed_runs", "failed_turns", "dead_letters"} {
		out := statusText(t, `{`+loops+`,`+strings.Replace(cleanSystem, `"`+key+`":[]`, `"`+key+`":`+one, 1)+`}`)
		if strings.Contains(out, "all healthy") || !strings.Contains(out, "\n0 of 2 loops need attention\n") || !strings.Contains(out, "boom") {
			t.Errorf("%s:\n%s", key, out)
		}
	}
	out := statusText(t, `{`+loops+`,`+strings.Replace(cleanSystem, `"log_errors":[]`,
		`"log_errors":[{"file":"bus/bus.go","count":4,"last":"no reader","last_at":"2026-08-10T10:00:00Z"}]`, 1)+`}`)
	if strings.Contains(out, "all healthy") || !strings.Contains(out, "bus/bus.go") || !strings.Contains(out, "no reader") {
		t.Errorf("log errors:\n%s", out)
	}
}

func TestStatusSaysWhenItCannotTell(t *testing.T) {
	for _, body := range []string{`{"loops":[{"name":"watch"}]}`, `{"loops":[{"name":"watch"}],"system_error":"database is locked"}`} {
		out := statusText(t, body)
		if strings.Contains(out, "all healthy") || !strings.Contains(out, "could not be read") {
			t.Errorf("status:\n%s", out)
		}
	}
}

func TestABrokenRecipeNeedsAttention(t *testing.T) {
	out := statusText(t, `{"loops":[{"name":"recipe:torn","broken":true,"last_error":"line 2: bad"}],`+cleanSystem+`}`)
	if !strings.Contains(out, "broken") || !strings.Contains(out, "\n1 of 1 loops need attention\n") {
		t.Errorf("status:\n%s", out)
	}
}

func TestStatusKeepsItsTableFormat(t *testing.T) {
	out := statusText(t, `{"loops":[{"name":"watch","consecutive_failures":2,"last_error":"boom"}],`+cleanSystem+`}`)
	for _, want := range []string{
		"LOOP                 STATE     LAST SUCCESS     FAILS    NOTE\n",
		"watch                failing   never            2        boom\n",
		"\n1 of 1 loops need attention\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestStatusTellsOfMemoryWritesOnlyWhenThereIsSomethingToTell(t *testing.T) {
	loops := `"loops":[{"name":"watch"}],`
	if out := statusText(t, `{`+loops+cleanSystem+`}`); strings.Contains(out, "memory") {
		t.Errorf("status:\n%s", out)
	}
	if out := statusText(t, `{`+loops+`"memory_capture":"today 3 of at most 30 facts",`+cleanSystem+`}`); !strings.Contains(out, "\nmemory capture: today 3 of at most 30 facts\n") {
		t.Errorf("status:\n%s", out)
	}
	if out := statusText(t, `{`+loops+`"memory_marks":"2 outdated",`+cleanSystem+`}`); !strings.Contains(out, "\nmemory marks: 2 outdated\n") {
		t.Errorf("status:\n%s", out)
	}
	out := statusText(t, `{`+loops+`"memory_writes":"3 on their way, failing for 1h0m0s",`+cleanSystem+`}`)
	if !strings.Contains(out, "\nmemory writes: 3 on their way, failing for 1h0m0s\n") || !strings.Contains(out, "\n1 loops, all healthy\n") {
		t.Errorf("status:\n%s", out)
	}
}

// A webhook channel without a token is named in status and stops "all healthy".
func TestAChannelSetUpUnsafelyNeedsAttention(t *testing.T) {
	loops := `"loops":[{"name":"watch"}]`
	sys := strings.Replace(cleanSystem, `"finished_one_shots":[]`,
		`"finished_one_shots":[],"channel_warnings":["bridge: no inbound_token: anyone who finds its address can post as anyone; set one"]`, 1)
	out := statusText(t, `{`+loops+`,`+sys+`}`)
	if strings.Contains(out, "all healthy") || !strings.Contains(out, "bridge: no inbound_token") {
		t.Errorf("status:\n%s", out)
	}
}
