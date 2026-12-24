package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/jevgate"
	"github.com/MelloB1989/karmax/internal/store"
)

func TestTheSpendIsShownByDayAndInDoctor(t *testing.T) {
	answer := jevgate.Status{Limits: jevgate.Limits{Calls: 5000}, Spend: []store.JevSpend{
		{Day: "2026-01-02", Use: "routing", Calls: 40, Failed: 2, Tokens: 900}, {Day: "2026-01-02", Use: "screening", Calls: 300, Tokens: 5000}}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/jev" {
			t.Errorf("asked %s", r.URL)
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	defer srv.Close()
	t.Setenv("KARMAX_API_URL", srv.URL)
	t.Setenv("KARMAX_API_TOKEN", "test")
	has := func(out string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("no %q in\n%s", w, out)
			}
		}
	}
	doctor := func() string {
		var b bytes.Buffer
		jevDoctor(&b)
		return b.String()
	}
	var b bytes.Buffer
	cmd := jevCmd()
	cmd.SetOut(&b)
	cmd.SetArgs(nil)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	has(b.String(), "limit 5000 calls a day", "2026-01-02  routing", "40 calls", "5000 tokens")
	has(doctor(), "OK, 340 today, 2 failed, 5900 tokens", "routing 40, screening 300")
	answer.Outage = &jevgate.Outage{Since: time.Now(), Reason: jevgate.NoCredits}
	answer.Limits = jevgate.Limits{}
	has(doctor(), "FAIL, down since", jevgate.NoCredits, "no daily limit")
	t.Setenv("KARMAX_JEV_DAILY", "lots")
	// switches-same: an unread value is no limit, and never shown.
	if got := doctor(); strings.Contains(got, "lots") {
		t.Errorf("the doctor shows the value: %s", got)
	}
	has(doctor(), "KARMAX_JEV_DAILY is set to a value it does not know", "no daily limit until then")
	srv.Close()
	has(doctor(), "not known")
}
