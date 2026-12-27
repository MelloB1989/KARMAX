package builtin

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAppNotifySaysWhatBecameOfIt(t *testing.T) {
	answer, code, got := "", 200, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = r.Method + " " + r.URL.Path + " " + r.Header.Get("Authorization") + " " + string(b)
		w.WriteHeader(code)
		_, _ = io.WriteString(w, answer)
	}))
	defer srv.Close()
	tool := &AppNotifyTool{URL: srv.URL + "/", Token: "t"}
	in := map[string]any{"to": "Ram", "title": "Hello"}
	for _, c := range []struct {
		code         int
		answer, want string
		ok           bool
	}{
		{200, `{"outcome":"sent","text":"only in the inbox"}`, "", true},
		{200, `{"outcome":"several","text":"ask which one"}`, "ask which one", false},
		{200, `{"outcome":"unknown","text":"nobody"}`, "nobody", false},
		{400, `{"error":"the title is too long"}`, "too long", false},
		{502, `<html>`, "502", false},
	} {
		code, answer = c.code, c.answer
		res, err := tool.Execute(context.Background(), in)
		if err != nil || res.IsError == c.ok || !strings.Contains(res.Error, c.want) {
			t.Errorf("%s: %+v %v", c.answer, res, err)
		}
	}
	if !strings.HasPrefix(got, "POST /v1/notifications/send Bearer t ") || !strings.Contains(got, `"to":"Ram"`) {
		t.Errorf("fleetd was asked %s", got)
	}
	got = ""
	if res, _ := tool.Execute(context.Background(), map[string]any{"title": "x"}); !res.IsError || got != "" {
		t.Errorf("without a person: %+v, %s", res, got)
	}
}
