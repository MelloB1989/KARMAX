package outbound

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMemoryIsReadForSomebodyOrNotAtAll(t *testing.T) {
	var asked []map[string]any
	status, answer := 200, `{"asker_applied":true,"memories":[{"content":"Kestrel."}]}`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		json.NewDecoder(r.Body).Decode(&in)
		asked = append(asked, in)
		w.WriteHeader(status)
		w.Write([]byte(answer))
	}))
	defer s.Close()
	k, ada := Karmax{APIURL: s.URL}, MemoryAsker{Login: "ada@example.com", Reach: "own"}
	for _, who := range []MemoryAsker{{}, {Login: " ", Reach: "all"}, {Email: "ada@example.com", Reach: "all"}, {Login: "ada@example.com"}} {
		if _, err := k.RecallFor(context.Background(), "q", 5, who); !errors.Is(err, ErrNoAsker) {
			t.Errorf("%+v: %v", who, err)
		}
	}
	if len(asked) != 0 {
		t.Fatalf("asked without an asker: %v", asked)
	}
	got, err := k.RecallFor(context.Background(), "q", 5, ada)
	if err != nil || len(got.Notes) != 1 || asked[0]["asker"].(map[string]any)["login"] != ada.Login {
		t.Fatal(got, err, asked)
	}
	for _, x := range []struct {
		status int
		answer string
	}{{404, `404 page not found`}, {405, ``}, {200, `{"memories":[{"content":"Kestrel."}]}`}, {200, `<html>`}} {
		status, answer = x.status, x.answer
		if got, err := k.RecallFor(context.Background(), "q", 5, ada); !errors.Is(err, ErrOldKarmax) || len(got.Notes) != 0 {
			t.Errorf("%d %s: %v %v", x.status, x.answer, got, err)
		}
	}
}

// A session is told no address, and the log has it.
func TestNoAddressIsToldWhenKarmaxIsAway(t *testing.T) {
	k := Karmax{APIURL: "http://127.0.0.1:1"}
	_, err := k.RecallFor(context.Background(), "x", 1, MemoryAsker{Login: "ada@example.com", Reach: "shared", Boundary: "acme"})
	kept := k.KeepFor(context.Background(), MemoryAsker{Login: "ada@example.com"}, "x", "s")
	for _, err := range []error{err, kept} {
		if err == nil || strings.Contains(err.Error(), "127.0.0.1") || !strings.Contains(Detail(err), "127.0.0.1") {
			t.Errorf("told %v", err)
		}
	}
}
