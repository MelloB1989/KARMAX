package outbound

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWorkTokenIsNotSentWhereKarmaxPoints(t *testing.T) {
	asked := 0
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked++ }))
	defer other.Close()
	k := httptest.NewServer(http.RedirectHandler(other.URL, http.StatusTemporaryRedirect))
	defer k.Close()
	if _, err := (KarmaxWork{URL: k.URL, Token: "tok"}).Pack(context.Background(), WorkAsk{Task: "T1"}); err == nil {
		t.Error("a redirect was taken for an answer")
	}
	if asked != 0 {
		t.Error("the redirect was followed")
	}
}

func TestWorkErrorsSayWhetherAskingAgainHelps(t *testing.T) {
	for _, c := range []struct {
		status int
		body   string
		want   error
	}{
		{200, `{"mode":"off"}`, ErrWorkOff},
		{501, `{"error":"x"}`, ErrWorkMissing},
		{404, "404 page not found", ErrWorkMissing},
		{404, `{"error":"no such item"}`, ErrWorkNoItem},
		{409, `{"error":"owned"}`, ErrWorkRefused},
		{400, `{"error":"bad"}`, ErrWorkRefused},
		{200, strings.Repeat("a", maxWorkAnswer+1), ErrWorkTooLarge},
		{503, `{"error":"later"}`, nil},
		{200, `{"mode":"on"`, nil},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		}))
		_, err := KarmaxWork{URL: s.URL}.Item(context.Background(), "w_1")
		s.Close()
		if err == nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%d %.30s: %v, want %v", c.status, c.body, err, c.want)
		}
		if c.want == nil && (errors.Is(err, ErrWorkRefused) || errors.Is(err, ErrWorkNoItem)) {
			t.Errorf("%d is not final: %v", c.status, err)
		}
	}
}

// A 200 that does not say what was done is not taken for done.
func TestWorkEmptyAnswerIsNotDone(t *testing.T) {
	for _, body := range []string{`{}`, `{"mode":"on"}`, `{"note":{},"item":{},"session":{}}`, `{"note":{"id":"n1","event":"other"}}`, `[]`} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }))
		k, ctx := KarmaxWork{URL: s.URL}, context.Background()
		_, _, claim := k.Claim(ctx, "w", "T1", 0)
		_, beat := k.Beat(ctx, WorkAsk{Task: "T1"})
		for what, err := range map[string]error{"claim": claim, "beat": beat, "release": k.Release(ctx, "w", "T1", 1), "note": k.Note(ctx, "w", "T1", "e", "x")} {
			if err == nil {
				t.Errorf("%s: %s counts as done", what, body)
			}
			if errors.Is(err, ErrWorkRefused) || errors.Is(err, ErrWorkNoItem) {
				t.Errorf("%s: %s is final: %v", what, body, err)
			}
		}
		if err := k.Confirm(ctx, WorkAsk{Task: "T1"}, "h"); (err == nil) != (body == `{"mode":"on"}`) {
			t.Errorf("receipt: %s: %v", body, err)
		}
		s.Close()
	}
}
