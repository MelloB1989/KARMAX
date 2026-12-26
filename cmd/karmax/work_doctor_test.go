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
	if answer = map[string]any{"mode": "off"}; !strings.Contains(doctor(), "OFF") {
		t.Errorf("daemon off: %q", doctor())
	}
	// Each problem, and whether it fails the doctor in shadow and with the
	// record on. In shadow an old GitLoom and nobody to approve lose nothing.
	for _, c := range []struct {
		says           string
		problem        map[string]any
		inShadow, inOn bool
	}{
		{"", map[string]any{"pending": 3}, false, false},
		{"has no secret", map[string]any{"no_approvals": "the webhook has no secret"}, false, true},
		{"too old", map[string]any{"copy_waits": true}, false, true},
		{"karmax work install take", map[string]any{"other_install": "abc"}, true, true},
		{"disk full", map[string]any{"degraded": true, "reason": "disk full"}, true, true},
		{"7 rows wait", map[string]any{"stuck_since": 1700000000, "pending": 7}, true, true},
		{"value too large", map[string]any{"quarantined": 1, "quarantine": []string{"value too large"}}, true, true},
	} {
		for mode, fails := range map[string]bool{"shadow": c.inShadow, "on": c.inOn} {
			t.Setenv("KARMAX_WORK", mode)
			answer = map[string]any{"mode": mode}
			for k, v := range c.problem {
				answer[k] = v
			}
			out := doctor()
			head := "Work items:  OK (" + mode + ")\n"
			if fails {
				head = "Work items:  FAIL (" + mode + ")\n"
			}
			if !strings.HasPrefix(out, head) || !strings.Contains(out, c.says) || strings.Count(out, "FAIL") != strings.Count(head, "FAIL") {
				t.Errorf("%s, %v: %q", mode, c.problem, out)
			}
		}
	}
	srv.Close()
	if out := doctor(); !strings.Contains(out, "FAIL") {
		t.Errorf("no daemon: %q", out)
	}
}
