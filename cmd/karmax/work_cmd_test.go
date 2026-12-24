package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/work"
)

func runWork(t *testing.T, answer map[string]any, args ...string) (out, path string, body map[string]any, err error) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &body)
		_ = json.NewEncoder(w).Encode(answer)
	}))
	defer srv.Close()
	t.Setenv("KARMAX_API_URL", srv.URL)
	t.Setenv("KARMAX_API_TOKEN", "test")
	cmd := workCmd()
	var buf bytes.Buffer
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	err = cmd.Execute()
	return buf.String(), path, body, err
}

func TestWorkCommandsSayOff(t *testing.T) {
	for _, args := range [][]string{{"status"}, {"list"}, {"show", "w"}, {"take", "w"}, {"claim", "w"}, {"give", "w"}, {"release", "w"},
		{"note", "w", "x"}, {"done", "w", "x"}, {"join", "a", "b"}, {"split", "w", "e"}, {"map", "list"}, {"map", "unmapped"}, {"map", "set", "dir:/x", "alpha"},
		{"routes"}, {"mark", "rt_1", "right"}, {"install", "take"}} {
		out, _, _, err := runWork(t, map[string]any{"mode": "off"}, args...)
		if err != nil || !strings.Contains(out, "off") {
			t.Errorf("%v: %q %v", args, out, err)
		}
	}
}

func TestWorkCommands(t *testing.T) {
	it := work.Item{ID: "w_1", Status: work.Active, Title: "a title", Owner: work.Owner{Kind: work.Task, Sessions: []string{"t1"}}}
	answer := map[string]any{"item": it, "won": true}
	for _, tc := range []struct {
		args []string
		path string
		by   string
	}{
		{[]string{"claim", "w_1", "--as", "task:t1"}, "POST /api/work/claim", "task"},
		{[]string{"give", "w_1"}, "POST /api/work/release", "operator"},
		{[]string{"done", "w_1", "it", "shipped"}, "POST /api/work/done", "operator"},
		{[]string{"split", "w_1", "e1"}, "POST /api/work/split", "operator"},
		{[]string{"settle", "w_1", "e1", "new"}, "POST /api/work/settle", "operator"},
	} {
		out, path, body, err := runWork(t, answer, tc.args...)
		by, _ := body["by"].(map[string]any)
		if err != nil || path != tc.path || by["kind"] != tc.by || !strings.Contains(out, "a title") {
			t.Errorf("%v: %s %v %q %v", tc.args, path, body, out, err)
		}
	}
	if _, _, _, err := runWork(t, map[string]any{"item": it, "won": false}, "claim", "w_1", "--as", "task:t2"); err == nil || !strings.Contains(err.Error(), "task:t1") {
		t.Errorf("a lost claim must fail and name the owner: %v", err)
	}
	if _, _, _, err := runWork(t, answer, "take", "w_1", "--as", "task:t1"); err == nil {
		t.Error("a task took an item as the operator")
	}
}

func TestWorkStatusSaysTheComparisonIsPending(t *testing.T) {
	out, _, _, err := runWork(t, map[string]any{"mode": "on", "compare_pending": true}, "status")
	if err != nil || !strings.Contains(out, "comparison with GitLoom pending") {
		t.Fatalf("%q %v", out, err)
	}
}

// What only the operator may do is asked, never reported as done.
func TestTakeAndMapAskTheOperator(t *testing.T) {
	asked := map[string]any{"asked": map[string]any{"proposal": "p-1", "change": "Everything from dir:/x is filed under alpha.", "expires": 1}}
	for _, args := range [][]string{{"take", "w_1"}, {"map", "set", "dir:/x", "alpha"}, {"install", "take"}, {"dismiss", "w_1", "known"}} {
		out, _, body, err := runWork(t, asked, args...)
		by, _ := body["by"].(map[string]any)
		if err != nil || by["kind"] != "operator" || !strings.Contains(out, "was asked") || !strings.Contains(out, "filed under alpha") || !strings.Contains(out, "p-1") {
			t.Errorf("%v: %v %q %v", args, body, out, err)
		}
	}
	if _, _, _, err := runWork(t, map[string]any{"mapping": map[string]any{}}, "map", "set", "dir:/x", "alpha"); err == nil {
		t.Error("an answer that asked nobody passed for one that did")
	}
}

// What KARMAX starts has its token, so the command must not take it for the
// operator.
func TestASessionIsNeverTheOperator(t *testing.T) {
	for _, tc := range []struct {
		env, as, want string
	}{
		{"task:t1", "", "task"}, {"task:t1", "loop:r1", "loop"},
		{"", "", ""}, {"operator", "", ""}, {"nonsense", "", ""}, {"task:t1", "operator", ""},
	} {
		t.Setenv("KARMAX_WORK_ACTOR", tc.env)
		a, err := workActor(tc.as)
		if string(a.Kind) != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("env %q, --as %q: %+v %v", tc.env, tc.as, a, err)
		}
	}
	if err := os.Unsetenv("KARMAX_WORK_ACTOR"); err != nil {
		t.Fatal(err)
	}
	if a, err := workActor(""); err != nil || a.Kind != work.Operator {
		t.Errorf("at the operator's own terminal: %+v %v", a, err)
	}
}
