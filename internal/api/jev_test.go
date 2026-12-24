package api

import (
	"net/http"
	"testing"

	"github.com/MelloB1989/karmax/internal/jevgate"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
)

func TestTheSpendIsServed(t *testing.T) {
	h, _, srv := workServer(t, work.Off)
	if code, _ := askCall(t, h, "op-token", "GET", "/api/jev", ""); code != http.StatusServiceUnavailable {
		t.Errorf("not wired: %d", code)
	}
	asked := 0
	srv.SetJev(func(days int) (jevgate.Status, error) {
		asked = days
		return jevgate.Status{Spend: []store.JevSpend{{Day: "2026-01-02", Use: "routing", Calls: 4}}}, nil
	})
	if code, _ := askCall(t, h, "", "GET", "/api/jev", ""); code == http.StatusOK || asked != 0 {
		t.Errorf("served without a token: %d", code)
	}
	code, out := askCall(t, h, "op-token", "GET", "/api/jev?days=3", "")
	if rows, _ := out["spend"].([]any); code != http.StatusOK || asked != 3 || len(rows) != 1 {
		t.Errorf("%d %d %v", code, asked, out)
	}
}
