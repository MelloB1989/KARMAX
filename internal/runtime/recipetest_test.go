package runtime

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/recipes"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// runtimeWithRecipe is a runtime with one loaded recipe, able to run it.
func runtimeWithRecipe(t *testing.T, yaml string) *KarmaxRuntime {
	t.Helper()
	rt := loopRuntime(t)
	r, err := recipes.Parse("digest.yaml", []byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	rt.recipeLoops = map[string]*recipes.Recipe{r.Name: r}
	return rt
}

const failingRecipe = `name: digest
on: {manual: true}
steps:
  - tool: {name: no.such.tool}
`

const sleepingRecipe = `name: digest
on: {manual: true}
steps:
  - sleep: 30s
`

func TestAFailingRecipeReportsItsFailure(t *testing.T) {
	rt := runtimeWithRecipe(t, failingRecipe)
	run, found, err := rt.testRecipe(context.Background(), "digest", 20*time.Second)
	if err != nil || !found {
		t.Fatalf("found=%v err=%v", found, err)
	}
	if run.Status != builtin.RecipeFailed || run.Error == "" {
		t.Fatalf("run = %+v", run)
	}
	// The run is on the record too, so karmax status agrees with the tool.
	runs, err := rt.store.RecentLoopRuns("recipe:digest", 5)
	if err != nil || len(runs) != 1 || runs[0].Status != "failed" {
		t.Errorf("recorded runs = %+v %v", runs, err)
	}
}

func TestARecipeTestStopsAtItsTimeout(t *testing.T) {
	rt := runtimeWithRecipe(t, sleepingRecipe)
	started := time.Now()
	run, _, _ := rt.testRecipe(context.Background(), "digest", 200*time.Millisecond)
	if run.Status != builtin.RecipeTimedOut {
		t.Fatalf("run = %+v", run)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("took %v to stop", took)
	}
}

func TestATestOfARunningRecipeSaysItDidNotRun(t *testing.T) {
	rt := runtimeWithRecipe(t, failingRecipe)
	if ok, err := rt.store.AcquireLoopLease("recipe:digest", "another-run", time.Minute); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if run, _, _ := rt.testRecipe(context.Background(), "digest", 5*time.Second); run.Status != builtin.RecipeBusy {
		t.Errorf("run = %+v", run)
	}
}

func TestAnUnknownRecipeIsNotFound(t *testing.T) {
	rt := runtimeWithRecipe(t, failingRecipe)
	if _, found, _ := rt.testRecipe(context.Background(), "nope", time.Second); found {
		t.Error("an unknown recipe was found")
	}
	if found, _ := rt.startRecipe(context.Background(), "nope"); found {
		t.Error("an unknown recipe was started")
	}
}

// A run started from a chat turn used to be cancelled when that turn ended.
func TestAStartedRecipeOutlivesTheTurnThatStartedIt(t *testing.T) {
	rt := runtimeWithRecipe(t, `name: digest
on: {manual: true}
steps:
  - sleep: 300ms
`)
	turn, end := context.WithCancel(context.Background())
	if found, err := rt.startRecipe(turn, "digest"); !found || err != nil {
		t.Fatal(found, err)
	}
	end()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if runs, _ := rt.store.RecentLoopRuns("recipe:digest", 1); len(runs) == 1 && runs[0].Status != "running" {
			if runs[0].Status != "ok" {
				t.Errorf("run = %+v", runs[0])
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("the run never finished")
}

func TestAPanickingRecipeSaysWhy(t *testing.T) {
	// A sleep this long arms a timer, and this runtime has no clock.
	rt := runtimeWithRecipe(t, "name: digest\non: {manual: true}\nsteps:\n  - sleep: 10m\n")
	run, _, _ := rt.testRecipe(context.Background(), "digest", 5*time.Second)
	if run.Status != builtin.RecipeFailed || !strings.Contains(run.Error, "nil pointer") {
		t.Errorf("run = %+v", run)
	}
}

type stepKit struct{ loopkit.Kit }

func (stepKit) Step(_ string, fn func() (string, error)) (string, error) { return fn() }
func (stepKit) Once(_ string, fn func() error) error                     { return fn() }

func TestTheRecorderKeepsEachStepsOutcome(t *testing.T) {
	rec := &recordingKit{Kit: stepKit{}}
	_, _ = rec.Step("0-http", func() (string, error) { return "3 invoices", nil })
	_ = rec.Once("1-notify", func() error { return errors.New("no channel") })
	steps, output := rec.report()
	if output != "3 invoices" || len(steps) != 2 || steps[1].Error != "no channel" {
		t.Errorf("steps = %+v, output = %q", steps, output)
	}
	_, _ = rec.Step("2-ask", func() (string, error) { return strings.Repeat("é", 100000), nil })
	if steps, _ = rec.report(); len([]rune(steps[2].Output)) > maxStepOutput+1 {
		t.Error("a step's output is not bounded")
	}
}

// "test" is "run" that waits: the same loop, trigger and kit, so whatever a run
// has to ask for, a test has to ask for too.
func TestATestAsksForWhatARunWouldAskFor(t *testing.T) {
	const asks = "name: digest\non: {manual: true}\nsteps:\n  - propose: {title: Pay the invoice, summary: s, action: pay it}\n"
	did := map[string][]string{}
	for _, how := range []string{"run", "test"} {
		rt := runtimeWithRecipe(t, asks)
		if how == "run" {
			if found, err := rt.startRecipe(context.Background(), "digest"); !found || err != nil {
				t.Fatal(found, err)
			}
		} else if run, _, err := rt.testRecipe(context.Background(), "digest", 5*time.Second); err != nil || run.Status != builtin.RecipeOK {
			t.Fatalf("%+v %v", run, err)
		}
		waitUntil(t, "the "+how, func() bool {
			runs, _ := rt.store.RecentLoopRuns("recipe:digest", 5)
			return len(runs) == 1 && runs[0].Status == "ok"
		})
		runs, _ := rt.store.RecentLoopRuns("recipe:digest", 5)
		did[how] = append(did[how], runs[0].Loop, runs[0].Trigger)
		asked, err := rt.store.ListProposals("", 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range asked {
			did[how] = append(did[how], p.Kind, p.Title, p.Status, p.ProposedAction)
		}
	}
	if want := []string{"recipe:digest", loopkit.TriggerManual, "task", "Pay the invoice", "pending", "pay it"}; !slices.Equal(did["run"], want) || !slices.Equal(did["test"], want) {
		t.Errorf("run did %v and test did %v, want %v of both", did["run"], did["test"], want)
	}
}

// The recorder may only listen: a method of its own beside Step and Once would
// be a step that a test does another way than a run.
func TestTheRecorderReplacesNothingOfTheKit(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "recipetest.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	kit := reflect.TypeFor[loopkit.Kit]()
	var own []string
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Recv == nil {
			continue
		}
		if _, replaces := kit.MethodByName(fn.Name.Name); replaces {
			own = append(own, fn.Name.Name)
		}
	}
	slices.Sort(own)
	if !slices.Equal(own, []string{"Once", "Step"}) {
		t.Errorf("the recorder has its own %v", own)
	}
	if _, err := (&recordingKit{Kit: refusingKit{}}).Step("1", func() (string, error) { return "sent", nil }); err == nil {
		t.Error("a step the kit refuses was done in a test")
	}
}

type refusingKit struct{ loopkit.Kit }

func (refusingKit) Step(string, func() (string, error)) (string, error) {
	return "", errors.New("not granted")
}
