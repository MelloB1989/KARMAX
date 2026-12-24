package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDoctorSaysWhatIsWrongWithWorkItems(t *testing.T) {
	var answer map[string]any
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(answer)
	}))
	defer srv.Close()
	t.Setenv("KARMAX_API_URL", srv.URL)
	t.Setenv("KARMAX_API_TOKEN", "test")
	doctor := func() string {
		var b bytes.Buffer
		workDoctor(&b)
		return b.String()
	}

	t.Setenv("KARMAX_WORK", "")
	if out := doctor(); out != "" || calls != 0 {
		t.Fatalf("switched off, and it said %q after %d calls", out, calls)
	}
	t.Setenv("KARMAX_WORK", "shadow")
	for want, a := range map[string]map[string]any{
		"OK (shadow)":     {"mode": "shadow", "pending": 3},
		"OFF":             {"mode": "off"},
		"has no secret":   {"mode": "shadow", "no_approvals": "the webhook has no secret"},
		"disk full":       {"mode": "shadow", "degraded": true, "reason": "disk full"},
		"7 rows wait":     {"mode": "shadow", "stuck_since": 1700000000, "pending": 7},
		"too old":         {"mode": "shadow", "copy_waits": true},
		"value too large": {"mode": "shadow", "quarantined": 1, "quarantine": []string{"value too large"}},
	} {
		answer = a
		if out := doctor(); !strings.Contains(out, want) || strings.Contains(want, "OK") != strings.Contains(out, "OK") {
			t.Errorf("%v: %q", a, out)
		}
	}
	srv.Close()
	if out := doctor(); !strings.Contains(out, "FAIL") {
		t.Errorf("no daemon: %q", out)
	}
}
