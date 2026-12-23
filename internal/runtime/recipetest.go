package runtime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/recipes"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Running a recipe for the agent that wrote it.
//
// Both ways in take the daemon's context for the run, not the caller's: a run
// started from a turn used to be cancelled the moment that turn ended.

const (
	// maxStepOutput and maxRunOutput bound what a test reports, in characters.
	maxStepOutput = 500
	maxRunOutput  = 4000
	// maxTestSteps bounds the steps reported; a foreach can run thousands.
	maxTestSteps = 40
	// testStopGrace is how long a cancelled test may take to stop.
	testStopGrace = 10 * time.Second
)

func (rt *KarmaxRuntime) loadedRecipe(name string) (*recipes.Recipe, bool) {
	rt.recipeMu.RLock()
	defer rt.recipeMu.RUnlock()
	r, ok := rt.recipeLoops[name]
	return r, ok
}

// recipeRunContext is the daemon's own context, or one that never ends before
// the daemon has started its recipes.
func (rt *KarmaxRuntime) recipeRunContext(ctx context.Context) context.Context {
	rt.recipeMu.RLock()
	defer rt.recipeMu.RUnlock()
	if rt.recipeCtx != nil {
		return rt.recipeCtx
	}
	return context.WithoutCancel(ctx)
}

// startRecipe starts a recipe and returns without waiting for it.
func (rt *KarmaxRuntime) startRecipe(ctx context.Context, name string) (bool, error) {
	if _, ok := rt.loadedRecipe(name); !ok {
		return false, nil
	}
	return true, rt.RunRecipe(rt.recipeRunContext(ctx), name, loopkit.Trigger{Kind: loopkit.TriggerManual})
}

// testRecipe runs a recipe for real and waits for its outcome, stopping it at
// timeout or when the caller goes away. It is recorded like any other run.
func (rt *KarmaxRuntime) testRecipe(ctx context.Context, name string, timeout time.Duration) (builtin.RecipeRun, bool, error) {
	r, ok := rt.loadedRecipe(name)
	if !ok {
		return builtin.RecipeRun{}, false, nil
	}

	var (
		mu       sync.Mutex
		ran      bool
		runErr   error
		timedOut bool
		rec      = &recordingKit{}
		started  = time.Now()
	)
	loop := loopkit.Loop{
		Name: "recipe:" + name,
		Run: func(c context.Context, k loopkit.Kit) error {
			mu.Lock()
			first := !ran
			ran = true
			mu.Unlock()
			// Events queued behind the test run through this same loop. They
			// are not the test, so its limits and its record are not theirs.
			if !first {
				return recipes.Run(c, r, k)
			}
			c, cancel := context.WithTimeout(c, timeout)
			defer cancel()
			defer context.AfterFunc(ctx, cancel)()
			rec.Kit = k
			// The run's own recovery turns a panic into the recorded error; this
			// keeps the reason for the report and passes the panic on.
			defer func() {
				if p := recover(); p != nil {
					mu.Lock()
					runErr = fmt.Errorf("the recipe panicked: %v", p)
					mu.Unlock()
					panic(p)
				}
			}()
			err := recipes.Run(c, r, rec)
			mu.Lock()
			runErr, timedOut = err, errors.Is(c.Err(), context.DeadlineExceeded)
			mu.Unlock()
			return err
		},
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		rt.runLoopDurable(rt.recipeRunContext(ctx), loop, loopkit.Trigger{Kind: loopkit.TriggerManual}, 1)
	}()
	stuck := false
	limit := time.NewTimer(timeout + testStopGrace)
	defer limit.Stop()
	select {
	case <-done:
	case <-limit.C:
		stuck = true
	case <-ctx.Done():
		select {
		case <-done:
		case <-time.After(testStopGrace):
			stuck = true
		}
	}

	mu.Lock()
	defer mu.Unlock()
	out := builtin.RecipeRun{Took: time.Since(started)}
	out.Steps, out.Output = rec.report()
	switch {
	case stuck:
		out.Status = builtin.RecipeTimedOut
		out.Error = fmt.Sprintf("it was told to stop after %s and is still running", out.Took.Round(time.Second))
	case !ran:
		out.Status = builtin.RecipeBusy
	case runErr == nil:
		out.Status = builtin.RecipeOK
	case loopkit.Suspended(runErr):
		out.Status, out.Error = builtin.RecipeWaiting, runErr.Error()
	case timedOut:
		out.Status = builtin.RecipeTimedOut
		out.Error = fmt.Sprintf("stopped after %s: %v", timeout, runErr)
	default:
		out.Status, out.Error = builtin.RecipeFailed, runErr.Error()
	}
	return out, true, nil
}

// recordingKit is a run's own Kit that also remembers what each step returned.
type recordingKit struct {
	loopkit.Kit
	mu     sync.Mutex
	steps  []builtin.RecipeStep
	output string
}

func (k *recordingKit) Step(name string, fn func() (string, error)) (string, error) {
	out, err := k.Kit.Step(name, fn)
	k.record(name, out, err)
	return out, err
}

func (k *recordingKit) Once(name string, fn func() error) error {
	err := k.Kit.Once(name, fn)
	k.record(name, "", err)
	return err
}

func (k *recordingKit) record(name, out string, err error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if out != "" {
		k.output = clipRunes(out, maxRunOutput)
	}
	s := builtin.RecipeStep{Name: name, Output: clipRunes(out, maxStepOutput)}
	if err != nil {
		s.Error = clipRunes(err.Error(), maxStepOutput)
	}
	// The last steps are the ones that explain how a run ended.
	if len(k.steps) == maxTestSteps {
		k.steps = k.steps[1:]
	}
	k.steps = append(k.steps, s)
}

func (k *recordingKit) report() ([]builtin.RecipeStep, string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return append([]builtin.RecipeStep(nil), k.steps...), k.output
}

// clipRunes cuts s to n characters, never inside one.
func clipRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
