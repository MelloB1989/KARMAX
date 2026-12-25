package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/recipes"
	"github.com/MelloB1989/karmax/internal/scheduler"
	"github.com/MelloB1989/karmax/internal/tools"
)

// Writing its own workflows.
//
// The substrate was already here — a recipe format, a directory, a watcher that
// picks up changes within three seconds, and a loader that gives every recipe
// the durable-run machinery for free. What was missing was any way for the agent
// to use it: no tool wrote a recipe, nothing told it the directory existed, and
// a parse error went to the daemon log where the agent could never see it.
//
// That last part matters most. Writing a file it cannot validate is how an agent
// produces confident nonsense; the check has to answer back.

// RecipeTool lets the agent read, validate, write and TEST its own recipes.
//
// Validation answers "is this well-formed", which is not the question. The
// question is "does it do the thing", and the only honest answer to that comes
// from running it. Without a run, an agent asked to automate something writes
// a file, reports success, and finds out days later — through the operator —
// that the automation has never once worked. Test closes that loop while the
// agent is still holding the task.
type RecipeTool struct {
	// Run starts an installed recipe and returns at once. Its error is only
	// that the recipe could not be started, never how the run went. Nil
	// disables the "run" action rather than faking it.
	Run func(ctx context.Context, name string) (found bool, startErr error)
	// Test executes an installed recipe once, waits for it up to timeout, and
	// returns what happened. The agent needs to know what went wrong, not
	// merely that something was started. Nil disables the "test" action.
	Test func(ctx context.Context, name string, timeout time.Duration) (run RecipeRun, found bool, err error)
}

// How a tested recipe ended.
const (
	RecipeOK       = "ok"
	RecipeFailed   = "failed"
	RecipeTimedOut = "timed out"
	// RecipeWaiting is a run parked on an event: it has not finished.
	RecipeWaiting = "waiting for an event"
	// RecipeBusy is a recipe that was already running, so the test did not run.
	RecipeBusy = "not run: this recipe is already running"
)

const (
	defaultRecipeTest = 5 * time.Minute
	// maxRecipeTest is as long as any loop run may take.
	maxRecipeTest = 14 * time.Minute
)

// RecipeRun is what one tested run did.
type RecipeRun struct {
	Status string
	// Output is what the last step that returned anything returned.
	Output string
	Error  string
	Steps  []RecipeStep
	Took   time.Duration
}

// RecipeStep is one step that ran.
type RecipeStep struct {
	Name   string
	Output string
	Error  string
}

func (t *RecipeTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{
		Name: "recipe.write",
		Description: "Create, inspect or validate your own recurring workflows (recipes). " +
			"A recipe is YAML with a trigger (schedule/event/manual) and numbered steps, and it starts running within seconds of being written. " +
			"Use action 'check' to validate BEFORE 'write' — it returns the exact line and a suggested fix. " +
			"After writing, use 'test' to actually execute it once and wait for its real result, error and output: a recipe that " +
			"parses is not a recipe that works, and reporting an untested automation as done is how a task quietly fails. " +
			"Use 'list' to see what already exists and 'read' to see how one is written. " +
			"Write a recipe when the operator asks for something recurring; use scheduler.add for a one-off.",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"action": {"type": "string", "enum": ["list", "read", "check", "write", "run", "test", "delete"], "description": "'check' validates without saving; 'write' validates AND saves; 'test' executes an installed recipe once, for real (it sends what it sends), waits, and reports what happened; 'run' only starts it."},
				"name": {"type": "string", "description": "Recipe name, e.g. 'morning-brief'. Becomes <name>.yaml."},
				"content": {"type": "string", "description": "For 'check' and 'write': the full recipe YAML."},
				"yearly": {"type": "boolean", "description": "For 'check' and 'write': true says that a schedule naming one day of one month is meant to come back every year."},
				"timeout_seconds": {"type": "integer", "description": "For 'test': stop the run after this long. Default 300, at most 840."}
			},
			"required": ["action"]
		}`),
	}
}

func (t *RecipeTool) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	action := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", input["action"])))
	name := sanitizeRecipeName(fmt.Sprintf("%v", input["name"]))
	content, _ := input["content"].(string)
	dir := recipes.Dir()

	switch action {
	case "list", "":
		loaded := recipes.LoadAll(dir)
		out := make([]map[string]any, 0, len(loaded))
		for _, l := range loaded {
			row := map[string]any{"name": recipeNameOf(l)}
			if l.Err != nil {
				row["broken"] = l.Err.Error()
			} else if l.Recipe != nil {
				row["steps"] = len(l.Recipe.Steps)
				row["trigger"] = describeTrigger(l.Recipe)
			}
			out = append(out, row)
		}
		sort.Slice(out, func(i, j int) bool {
			return fmt.Sprint(out[i]["name"]) < fmt.Sprint(out[j]["name"])
		})
		return tools.SuccessResult(map[string]any{"dir": dir, "recipes": out}), nil

	case "read":
		if name == "" {
			return tools.ErrorResult(fmt.Errorf("name is required to read a recipe")), nil
		}
		data, err := os.ReadFile(filepath.Join(dir, name+".yaml"))
		if err != nil {
			return tools.ErrorResult(fmt.Errorf("no recipe %q: %w", name, err)), nil
		}
		return tools.SuccessResult(map[string]any{"name": name, "content": string(data)}), nil

	case "check", "write":
		if strings.TrimSpace(content) == "" {
			return tools.ErrorResult(fmt.Errorf("content is required for %q", action)), nil
		}
		if name == "" {
			return tools.ErrorResult(fmt.Errorf("name is required for %q", action)), nil
		}
		// Parsed before it is written, and the error is handed BACK rather than
		// logged: an agent that cannot see why its recipe is invalid will write
		// the same broken one again.
		r, err := recipes.Parse(filepath.Join(dir, name+".yaml"), []byte(content))
		if err != nil {
			return tools.ErrorResult(fmt.Errorf("%s is not a valid recipe: %s", name, describeRecipeError(err))), nil
		}
		if yearly, _ := input["yearly"].(bool); !yearly && scheduler.PinnedToOneDate(r.On.Schedule) {
			return tools.ErrorResult(fmt.Errorf("nothing was saved: the schedule %q names one date, so the recipe would run every year on it. "+
				"For a single run use scheduler.add with at; if every year is meant, call again with yearly: true", r.On.Schedule)), nil
		}
		if action == "check" {
			return tools.SuccessResult(map[string]any{
				"valid": true, "name": r.Name, "steps": len(r.Steps),
				"trigger": describeTrigger(r),
				"note":    "valid — call action 'write' to save it",
			}), nil
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return tools.ErrorResult(err), nil
		}
		if err := os.WriteFile(filepath.Join(dir, name+".yaml"), []byte(content), 0o644); err != nil {
			return tools.ErrorResult(err), nil
		}
		return tools.SuccessResult(map[string]any{
			"status": "saved", "name": r.Name, "steps": len(r.Steps),
			"trigger": describeTrigger(r),
			"note":    "live within a few seconds — the recipe directory is watched",
		}), nil

	case "run":
		if t.Run == nil {
			return tools.ErrorResult(errors.New("running recipes is not available on this instance")), nil
		}
		err := onceRegistered(ctx, input["name"], func(candidate string) (bool, error) { return t.Run(ctx, candidate) })
		if err != nil {
			return tools.ErrorResult(err), nil
		}
		return tools.SuccessResult(map[string]any{
			"started": true,
			"note": "the recipe was started; whether it worked is not known yet. " +
				"Use action 'test' to run it and wait for its real result before reporting it as working",
		}), nil

	case "test":
		if t.Test == nil {
			return tools.ErrorResult(errors.New("testing recipes is not available on this instance")), nil
		}
		timeout := defaultRecipeTest
		if secs, _ := input["timeout_seconds"].(float64); secs > 0 {
			timeout = time.Duration(min(secs, maxRecipeTest.Seconds()) * float64(time.Second))
		}
		var run RecipeRun
		err := onceRegistered(ctx, input["name"], func(candidate string) (found bool, err error) {
			run, found, err = t.Test(ctx, candidate, timeout)
			return found, err
		})
		if err != nil {
			return tools.ErrorResult(err), nil
		}
		return recipeRunResult(run), nil

	case "delete":
		if name == "" {
			return tools.ErrorResult(fmt.Errorf("name is required to delete")), nil
		}
		if err := os.Remove(filepath.Join(dir, name+".yaml")); err != nil {
			return tools.ErrorResult(fmt.Errorf("could not delete %q: %w", name, err)), nil
		}
		return tools.SuccessResult(map[string]any{"status": "deleted", "name": name}), nil
	}
	return tools.ErrorResult(fmt.Errorf("unknown action %q (use list, read, check, write, run, test or delete)", action)), nil
}

// onceRegistered calls start with the recipe's name until it is found, for
// about seven seconds: the watcher picks a new file up within about three, so
// a recipe written a moment ago is not registered yet.
//
// Recipes register under a "recipe:" prefix, which is an implementation detail
// the agent should not have to know: it wrote a file with name: X and asks to
// run X.
func onceRegistered(ctx context.Context, rawName any, start func(candidate string) (bool, error)) error {
	name, _ := rawName.(string)
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("name is required: which recipe to run")
	}
	bare := strings.TrimPrefix(name, "recipe:")
	for attempt := 0; attempt < 6; attempt++ {
		for _, candidate := range []string{bare, "recipe:" + bare} {
			if found, err := start(candidate); found || err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(1200 * time.Millisecond):
		}
	}
	return fmt.Errorf("no recipe named %q is registered — check the name matches the 'name:' field in the file, "+
		"and that it was written successfully", name)
}

// recipeRunResult reports a test. Anything but a finished, clean run is a
// failed call, and carries all it knows in the error text because that is all
// the tool API passes on for a failed call.
func recipeRunResult(run RecipeRun) tools.ToolResult {
	steps := make([]map[string]any, 0, len(run.Steps))
	for _, s := range run.Steps {
		row := map[string]any{"step": s.Name}
		if s.Output != "" {
			row["output"] = s.Output
		}
		if s.Error != "" {
			row["error"] = s.Error
		}
		steps = append(steps, row)
	}
	out := map[string]any{
		"ok": run.Status == RecipeOK, "status": run.Status, "output": run.Output,
		"steps": steps, "took": run.Took.Round(time.Millisecond).String(),
	}
	if run.Status == RecipeOK {
		if len(run.Steps) == 0 {
			out["note"] = "the recipe finished but no step did anything; check its 'when:' conditions"
		}
		return tools.SuccessResult(out)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "the recipe did not succeed: %s", run.Status)
	if run.Error != "" {
		b.WriteString(": " + run.Error)
	}
	for _, s := range run.Steps {
		fmt.Fprintf(&b, "\n- step %s: ", s.Name)
		if s.Error != "" {
			b.WriteString("failed: " + s.Error)
		} else {
			b.WriteString("ok")
			if s.Output != "" {
				b.WriteString(": " + s.Output)
			}
		}
	}
	return tools.ToolResult{Output: out, Error: b.String(), IsError: true}
}

// recipeNameOf names a loaded recipe, falling back to its filename when the
// file is too broken to have parsed a name out of.
func recipeNameOf(l recipes.Loaded) string {
	if l.Recipe != nil && l.Recipe.Name != "" {
		return l.Recipe.Name
	}
	return strings.TrimSuffix(filepath.Base(l.Path), filepath.Ext(l.Path))
}

// describeRecipeError surfaces the located line and suggested fix a recipe
// error carries, which is the whole reason the parser produces them.
func describeRecipeError(err error) string {
	var re *recipes.Error
	if errors.As(err, &re) {
		msg := re.Message
		if re.Line > 0 {
			msg = fmt.Sprintf("line %d: %s", re.Line, msg)
		}
		if re.Fix != "" {
			msg += " — " + re.Fix
		}
		return msg
	}
	return err.Error()
}

// sanitizeRecipeName keeps a name to a single safe file, so a recipe cannot be
// written outside the recipe directory.
func sanitizeRecipeName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" || name == "<nil>" {
		return ""
	}
	name = strings.TrimSuffix(strings.TrimSuffix(name, ".yaml"), ".yml")
	name = filepath.Base(name)
	if name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return ""
	}
	return name
}

func describeTrigger(r *recipes.Recipe) string {
	switch {
	case r == nil:
		return ""
	case r.On.Schedule != "":
		return "schedule: " + r.On.Schedule
	case r.On.Event != "":
		return "event: " + r.On.Event
	case r.On.Webhook != "":
		return "webhook: " + r.On.Webhook
	case r.On.Manual:
		return "manual"
	}
	return "none"
}
