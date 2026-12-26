package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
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
		{"7 rows wait", map[string]any{"copy_waits": true, "stuck_since": 1700000000, "pending": 7}, false, true},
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

// In shadow a GitLoom without a state table loses nothing, so neither does an
// outage before or after it is found to be old.
func TestDoctorInShadowWithAnOldGitLoom(t *testing.T) {
	ctx := t.Context()
	clock := worktest.NewClock()
	loom := worktest.NewStateServer(t, clock.Now)
	e := work.New(worktest.Store(t, ":memory:"), work.Options{Mode: work.Shadow, Now: clock.Now, Install: "test-install"})
	if _, err := e.SetMapping(ctx, work.OwnerKey("github.com", "some-org"), "alpha"); err != nil {
		t.Fatal(err)
	}
	cp := work.NewCopier(e, work.NewStateClient(loom.URL, worktest.StateNamespace, worktest.StateKey))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(e.Status())
	}))
	defer srv.Close()
	t.Setenv("KARMAX_API_URL", srv.URL)
	t.Setenv("KARMAX_API_TOKEN", "test")
	t.Setenv("KARMAX_WORK", "shadow")

	const stuck, old = "nothing has reached GitLoom", "too old"
	for _, step := range []struct {
		name      string
		down, old bool
		verdict   string
		says, not []string
	}{
		{"down", true, true, "FAIL", []string{stuck}, []string{old}},
		{"down, then old", false, true, "OK", []string{old}, []string{stuck}},
		{"old, then down", true, true, "OK", []string{old, stuck}, nil},
		{"old, then down, then old", false, true, "OK", []string{old}, []string{stuck}},
		{"old, then upgraded", false, false, "OK", nil, []string{old, stuck}},
	} {
		loom.Down(step.down)
		loom.Old(step.old)
		clock.Add(61 * time.Minute)
		if _, err := cp.Step(ctx); (err != nil) != step.down {
			t.Fatalf("%s: %v", step.name, err)
		}
		var b bytes.Buffer
		workDoctor(&b)
		out := b.String()
		if !strings.HasPrefix(out, "Work items:  "+step.verdict+" (shadow)\n") {
			t.Errorf("%s: %q", step.name, out)
		}
		for _, s := range step.says {
			if !strings.Contains(out, s) {
				t.Errorf("%s: %q does not say %q", step.name, out, s)
			}
		}
		for _, s := range step.not {
			if strings.Contains(out, s) {
				t.Errorf("%s: %q says %q", step.name, out, s)
			}
		}
	}
	if s := e.Status(); s.Pending != 0 || len(loom.Rows()) == 0 {
		t.Errorf("not copied after the upgrade: %+v", s)
	}
}
