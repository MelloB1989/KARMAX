package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/selfcare"
	"github.com/MelloB1989/karmax/internal/store"
)

// Every Claude session KARMAX starts holds the browser token. While KARMAX may
// ship itself, that token decides nothing and does not speak as the operator.
func TestASessionCannotApproveItsOwnShip(t *testing.T) {
	for _, on := range []string{"", "1"} {
		t.Setenv("KARMAX_SELFSHIP", on)
		srv := newScopeTestServer(t, "full-tok", "browser-tok")
		if err := srv.store.CreateProposal(store.StoredProposal{ID: "p", AgentID: "main", Kind: selfcare.ShipApproval, Title: "t", Status: "pending"}); err != nil {
			t.Fatal(err)
		}
		call := func(token, method, path, body string) int {
			r := httptest.NewRequest(method, path, strings.NewReader(body))
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			srv.Handler().ServeHTTP(w, r)
			return w.Code
		}
		for _, path := range []string{"/api/proposals/p/decision", "/api/chat", "/api/chat/stream", "/api/messages"} {
			// The body is no decision, so that nothing is carried out.
			if got := call("browser-tok", "POST", path, "{}"); (got == http.StatusForbidden) != (on == "1") {
				t.Errorf("KARMAX_SELFSHIP=%q: %s with the browser token: %d", on, path, got)
			}
		}
		if got := call("full-tok", "POST", "/api/proposals/p/decision", "{}"); got != http.StatusBadRequest {
			t.Errorf("KARMAX_SELFSHIP=%q: the operator's token: %d", on, got)
		}
	}
}
