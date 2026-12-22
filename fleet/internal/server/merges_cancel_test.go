package server

import "testing"

// Cancelling a merge is the full scope's: a lead's token, an agent's and the console's are refused.
func TestOnlyTheFullScopeCancelsAMerge(t *testing.T) {
	t.Parallel()
	h := Handler(&fake{}, Tokens{Full: "full", Relay: "relay", Console: "console",
		Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
	for _, tok := range []string{"lead-token", "relay", "console"} {
		if rec := do(t, h, "POST", "/v1/merges/cancel", tok, `{"task":"cart"}`); rec.Code != 403 {
			t.Errorf("%s cancelled a merge: %d %s", tok, rec.Code, rec.Body)
		}
	}
	if rec := do(t, h, "POST", "/v1/merges/cancel", "full", `{"task":"cart"}`); rec.Code == 403 || rec.Code == 401 {
		t.Errorf("the full scope was refused: %d %s", rec.Code, rec.Body)
	}
}
