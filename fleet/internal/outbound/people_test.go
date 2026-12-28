package outbound

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPeopleSaysWhatIsForGood(t *testing.T) {
	code := 0
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/people/send" || r.Header.Get("Authorization") != "Bearer t" {
			t.Errorf("%s %s", r.URL.Path, r.Header.Get("Authorization"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"state":"x","error":"why"}`))
	}))
	defer srv.Close()
	k := KarmaxPeople{URL: srv.URL + "/", Token: "t"}
	for c, want := range map[int]string{200: "", 202: "later", 400: "never", 409: "never", 422: "never", 403: "later", 500: "later", 503: "later"} {
		code = c
		err := k.Send(context.Background(), PersonMessage{Email: "ada@example.com", Text: "x", Key: "req:1:ada", CallbackToken: "s"})
		is := map[bool]string{true: "never", false: "later"}[errors.Is(err, ErrNoChat)]
		if err == nil {
			is = ""
		}
		if is != want {
			t.Errorf("%d: %v", c, err)
		}
	}
	if got["email"] != "ada@example.com" || got["callback_token"] != "s" || got["key"] != "req:1:ada" {
		t.Errorf("sent %v", got)
	}
}
