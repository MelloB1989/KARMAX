package quotaprobe

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReadsTheWindowsFromTheHeaders(t *testing.T) {
	var auth, beta string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, beta = r.Header.Get("Authorization"), r.Header.Get("anthropic-beta")
		h := w.Header()
		h.Set("anthropic-ratelimit-unified-5h-utilization", "0.07")
		h.Set("anthropic-ratelimit-unified-5h-reset", "1794413400")
		h.Set("anthropic-ratelimit-unified-7d-utilization", "0.77")
		h.Set("anthropic-ratelimit-unified-7d-reset", "1794517200")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	got, err := Prober{URL: srv.URL}.Read(context.Background(), "tok-fake")
	if err != nil {
		t.Fatal(err)
	}
	if got.FiveHour < 6.9 || got.FiveHour > 7.1 || got.SevenDay < 76.9 || got.SevenDay > 77.1 ||
		!got.SevenResets.Equal(time.Unix(1794517200, 0)) || !got.FiveResets.Equal(time.Unix(1794413400, 0)) {
		t.Errorf("reading %+v", got)
	}
	if auth != "Bearer tok-fake" || !strings.Contains(beta, "oauth") {
		t.Errorf("auth %q beta %q", auth, beta)
	}
}

func TestAnAnswerWithoutLimitsIsAnErrorThatNamesNoSecret(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"bad token tok-fake"}`))
	}))
	defer srv.Close()
	_, err := Prober{URL: srv.URL}.Read(context.Background(), "tok-fake")
	if err == nil || strings.Contains(err.Error(), "tok-fake") || !strings.Contains(err.Error(), "401") {
		t.Errorf("err = %v", err)
	}
}

func TestOnlyTheAPIsOwnRefusalIsDenied(t *testing.T) {
	const auth = `{"type":"error","error":{"type":"authentication_error","message":"OAuth token has expired"}}`
	for name, tc := range map[string]struct {
		status int
		body   string
		want   bool
	}{
		"401":                   {401, auth, true},
		"403":                   {403, `{"type":"error","error":{"type":"permission_error","message":"no"}}`, true},
		"a proxy's page, 403":   {403, "<html>blocked by proxy</html>", false},
		"a proxy's page, 401":   {401, "<html>authentication_error</html>", false},
		"a proxy's JSON":        {403, `{"error":"blocked"}`, false},
		"another type, 403":     {403, `{"type":"error","error":{"type":"request_forbidden"}}`, false},
		"an empty 401":          {401, "", false},
		"the words, not status": {500, auth, false},
		"429":                   {429, `{"type":"error","error":{"type":"rate_limit_error"}}`, false},
		"529":                   {529, `{"type":"error","error":{"type":"overloaded_error"}}`, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		}))
		_, err := Prober{URL: srv.URL}.Read(context.Background(), "tok-fake")
		srv.Close()
		if err == nil || errors.Is(err, ErrDenied) != tc.want {
			t.Errorf("%s: read: %v", name, err)
		}
		if v := Verdict(tc.status, []byte(tc.body)); errors.Is(v, ErrDenied) != tc.want || (v == nil) != (tc.status == 429) {
			t.Errorf("%s: verdict: %v", name, v)
		}
	}
	if err := Verdict(200, []byte(`{"type":"message","content":[]}`)); err != nil {
		t.Errorf("a good answer: %v", err)
	}
	if err := Verdict(200, []byte("<html>log in to the wifi</html>")); err == nil || errors.Is(err, ErrDenied) {
		t.Errorf("a portal's page: %v", err)
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	if _, err := (Prober{URL: srv.URL}).Read(context.Background(), "tok-fake"); err == nil || errors.Is(err, ErrDenied) {
		t.Errorf("no connection: %v", err)
	}
}
