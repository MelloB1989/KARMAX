package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSuggestionsAreListedAndAnsweredByNumber(t *testing.T) {
	var asked []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		asked = append(asked, in)
		switch {
		case r.URL.Path != suggestionsPath:
			t.Errorf("asked %s", r.URL)
		case in["do"] == "list":
			_, _ = w.Write([]byte(`{"result":[{"number":3,"boundary":"acme","text":"Fennel ships on Monday.","from":"gchat spaces/x","date":"2026-01-02T00:00:00Z","reason":"for everybody at 0.97"}]}`))
		case in["number"] == 9.0:
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"9 is not suggested"}`))
		case in["do"] == "yes":
			_, _ = w.Write([]byte(`{"list":"suggestion-3"}`))
		default:
			_, _ = w.Write([]byte(`{"list":""}`))
		}
	}))
	defer srv.Close()
	t.Setenv("KARMAX_API_URL", srv.URL)
	t.Setenv("KARMAX_API_TOKEN", "test")
	run := func(args ...string) (string, error) {
		var b bytes.Buffer
		cmd := memorySuggestionsCmd()
		cmd.SetOut(&b)
		cmd.SetErr(&b)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return b.String(), err
	}
	out, err := run()
	for _, want := range []string{"3. Fennel ships on Monday.", "everybody at acme", "gchat spaces/x, 2026-01-02", "for everybody at 0.97"} {
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("no %q in %q, %v", want, out, err)
		}
	}
	if out, err := run("yes", "3"); err != nil || !strings.Contains(out, "--list suggestion-3") {
		t.Errorf("%q %v", out, err)
	}
	if out, err := run("no", "3"); err != nil || !strings.Contains(out, "not asked again") {
		t.Errorf("%q %v", out, err)
	}
	last := asked[len(asked)-1]
	if last["do"] != "no" || last["number"] != 3.0 || last["by"] == "" {
		t.Errorf("%v", last)
	}
	// One that fails does not keep the others from being answered.
	n := len(asked)
	if out, err := run("yes", "9", "3"); err == nil || !strings.Contains(out, "9 is not suggested") || !strings.Contains(out, "3 is shared") || len(asked) != n+2 {
		t.Errorf("%q %v", out, err)
	}
	n = len(asked)
	if _, err := run("yes", "all"); err == nil || len(asked) != n {
		t.Errorf("a word was taken for a number: %v", err)
	}
}

func TestWhatATerminalWouldHideIsWrittenOut(t *testing.T) {
	for in, want := range map[string]string{
		"Größe 9% – प्रिय 🙂": "Größe 9% – प्रिय 🙂",
		"a\x1b[2K\rb\u202ec": `a\x1b[2K\rb\u202ec`,
		"a\u200bb\nc'd":      `a\u200bb\nc'd`,
	} {
		if got := visible(in); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
