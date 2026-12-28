package api

import (
	"net/http"
	"testing"
)

func TestOnlyTheOperatorsTokenAnswersSuggestions(t *testing.T) {
	stubTailnet(t)
	srv := newScopeTestServer(t, fullTok, "browser-secret")
	const path = "/api/memory/suggestions"
	for _, body := range []map[string]any{{"do": "list"}, {"do": "yes", "number": 1, "by": "op"}, {"do": "no", "number": 1, "by": "op"}} {
		for _, tok := range []string{"", "wrong", "browser-secret"} {
			if w, _ := do(t, srv, http.MethodPost, path, tok, body); w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
				t.Errorf("%v with %q: %d", body, tok, w.Code)
			}
		}
	}
	for _, body := range []map[string]any{nil, {}, {"do": "open"}} {
		if w, _ := do(t, srv, http.MethodPost, path, fullTok, body); w.Code != http.StatusBadRequest {
			t.Errorf("%v: %d", body, w.Code)
		}
	}
}
