package github

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A 4xx is GitHub's refusal; a 5xx or a dropped connection may come after the
// comment was posted.
func TestWhatGitHubRefusesWasNotSent(t *testing.T) {
	status := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status == 0 {
			panic(http.ErrAbortHandler)
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	for _, c := range []struct {
		status int
		want   bool
	}{{401, true}, {404, true}, {422, true}, {408, false}, {500, false}, {502, false}, {0, false}} {
		status = c.status
		_, err := callAt(context.Background(), srv.URL, "t", "POST", "/x", "", []byte("{}"), nil)
		var says interface{ NotSent() bool }
		if err == nil || (errors.As(err, &says) && says.NotSent()) != c.want {
			t.Errorf("status %d: %v; refused should be %v", c.status, err, c.want)
		}
	}
}
