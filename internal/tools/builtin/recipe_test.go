package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/tools"
)

func recipeAction(t *testing.T, tool *RecipeTool, in map[string]any) tools.ToolResult {
	t.Helper()
	res, err := tool.Execute(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestRunDoesNotClaimAResultItDoesNotHave(t *testing.T) {
	tool := &RecipeTool{Run: func(context.Context, string) (bool, error) { return true, nil }}
	res := recipeAction(t, tool, map[string]any{"action": "run", "name": "digest"})
	if res.IsError {
		t.Fatalf("starting a recipe failed: %s", res.Error)
	}
	raw, _ := json.Marshal(res.Output)
	out, _ := res.Output.(map[string]any)
	if _, claims := out["ok"]; claims || strings.Contains(string(raw), "without error") {
		t.Errorf("run claimed an outcome: %s", raw)
	}
	if out["started"] != true || !strings.Contains(string(raw), "not known") {
		t.Errorf("run did not say the outcome is unknown: %s", raw)
	}
}

func TestRunReportsThatItCouldNotStart(t *testing.T) {
	tool := &RecipeTool{Run: func(context.Context, string) (bool, error) { return true, errors.New("no scheduler") }}
	res := recipeAction(t, tool, map[string]any{"action": "run", "name": "digest"})
	if !res.IsError || !strings.Contains(res.Error, "no scheduler") {
		t.Errorf("result = %+v", res)
	}
}

func TestTestReturnsTheRealOutcome(t *testing.T) {
	var gotTimeout time.Duration
	run := RecipeRun{Status: RecipeOK, Output: "3 new invoices", Steps: []RecipeStep{{Name: "0-http", Output: "3 new invoices"}}}
	tool := &RecipeTool{Test: func(_ context.Context, name string, d time.Duration) (RecipeRun, bool, error) {
		gotTimeout = d
		return run, name == "digest", nil
	}}
	res := recipeAction(t, tool, map[string]any{"action": "test", "name": "recipe:digest", "timeout_seconds": float64(90)})
	raw, _ := json.Marshal(res)
	if res.IsError || !strings.Contains(string(raw), "3 new invoices") {
		t.Errorf("result = %s", raw)
	}
	if gotTimeout != 90*time.Second {
		t.Errorf("timeout = %v", gotTimeout)
	}

	run = RecipeRun{Status: RecipeFailed, Error: "http: 502", Output: "partial",
		Steps: []RecipeStep{{Name: "0-recall", Output: "partial"}, {Name: "1-http", Error: "502"}}}
	res = recipeAction(t, tool, map[string]any{"action": "test", "name": "digest"})
	if !res.IsError {
		t.Fatal("a failing recipe was reported as a success")
	}
	// The tool API passes only the error text on for a failed call.
	for _, want := range []string{"failed", "http: 502", "partial", "1-http"} {
		if !strings.Contains(res.Error, want) {
			t.Errorf("error does not mention %q: %s", want, res.Error)
		}
	}
	if gotTimeout != defaultRecipeTest {
		t.Errorf("default timeout = %v", gotTimeout)
	}

	for _, status := range []string{RecipeTimedOut, RecipeBusy, RecipeWaiting} {
		run = RecipeRun{Status: status}
		if res = recipeAction(t, tool, map[string]any{"action": "test", "name": "digest"}); !res.IsError {
			t.Errorf("%s was reported as a success", status)
		}
	}
}

func TestTestBoundsItsTimeout(t *testing.T) {
	var got time.Duration
	tool := &RecipeTool{Test: func(_ context.Context, _ string, d time.Duration) (RecipeRun, bool, error) {
		got = d
		return RecipeRun{Status: RecipeOK}, true, nil
	}}
	recipeAction(t, tool, map[string]any{"action": "test", "name": "x", "timeout_seconds": float64(999999)})
	if got != maxRecipeTest {
		t.Errorf("timeout = %v, want it capped at %v", got, maxRecipeTest)
	}
}
