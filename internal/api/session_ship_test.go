package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/selfcare"
	"github.com/MelloB1989/karmax/internal/store"
)

// The sessions KARMAX starts hold the browser token or the worker's. Neither
// decides anything or speaks as the operator, whether or not KARMAX may ship
// itself.
func TestASessionCannotApproveItsOwnShip(t *testing.T) {
	for _, on := range []string{"", "1"} {
		t.Setenv("KARMAX_SELFSHIP", on)
		srv := newScopeTestServer(t, "full-tok", "browser-tok")
		srv.SetWorkerToken("worker-tok")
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
			for _, token := range []string{"browser-tok", "worker-tok"} {
				if got := call(token, "POST", path, "{}"); got != http.StatusForbidden {
					t.Errorf("KARMAX_SELFSHIP=%q: %s with %s: %d", on, path, token, got)
				}
			}
		}
		if got := call("full-tok", "POST", "/api/proposals/p/decision", "{}"); got != http.StatusBadRequest {
			t.Errorf("KARMAX_SELFSHIP=%q: the operator's token: %d", on, got)
		}
	}
}
