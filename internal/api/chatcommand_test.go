package api

import (
	"net/http"
	"strings"
	"testing"
)

// What the operator writes in the app may be a command read in code. A turn on
// behalf of a member is not the operator's, so it never is.
func TestChatCommandIsTheOperatorsOnly(t *testing.T) {
	srv := newScopeTestServer(t, fullTok, "")
	var got []string
	srv.SetChatCommand(func(message string) (string, bool) {
		got = append(got, message)
		return "done", strings.HasPrefix(message, "confirm ")
	})
	w, _ := do(t, srv, "POST", "/api/chat", fullTok, map[string]any{"message": "confirm 0123456789ab"})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"done"`) || len(got) != 1 {
		t.Fatalf("%d %s, read %v", w.Code, w.Body.String(), got)
	}
	if w, _ := do(t, srv, "POST", "/api/chat", fullTok, map[string]any{"message": "confirm 0123456789ab", "as": "asha"}); strings.Contains(w.Body.String(), `"done"`) || len(got) != 1 {
		t.Errorf("a member's turn was read as the operator's command: %s", w.Body.String())
	}
	if w, _ := do(t, srv, "POST", "/api/chat", "wrong", map[string]any{"message": "confirm 0123456789ab"}); w.Code == http.StatusOK || len(got) != 1 {
		t.Errorf("without a token: %d", w.Code)
	}
}
