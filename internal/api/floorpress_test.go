package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
)

// The operator's own press, with the operator's token, approves what is on the
// hard floor without a code: the app shows the whole text, and no code is
// shown there.
func TestTheOperatorsPressApprovesTheFloor(t *testing.T) {
	srv := newDeviceTestServer(t)
	ran := make(chan string, 3)
	srv.runApproved = func(_ context.Context, prompt string) (string, error) {
		ran <- prompt
		return "ok", nil
	}
	for id, floor := range map[string]string{"p-named": "payments", "p-classified": store.FloorClassified, "p-unknown": ""} {
		pendingProposal(t, srv, id, "Settle "+id, "do "+id, floor)
		if w, _ := do(t, srv, "POST", "/api/proposals/"+id+"/decision", fullTok, map[string]any{"decision": "approve"}); w.Code != http.StatusOK {
			t.Errorf("the operator's press on %s: %d, want 200", id, w.Code)
		}
		if p := approvalNow(t, srv, id, func(p store.StoredProposal) bool { return p.RunState == store.RunDone }); p.Status != "executed" {
			t.Errorf("%s is %s", id, p.Status)
		}
	}
}
