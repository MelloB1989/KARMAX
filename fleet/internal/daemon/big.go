package daemon

import (
	"context"
	"sync"
	"time"
)

// tickProjects runs each big-project part once a tick; each part owns its file and its state type.
// Snapshots and their diffs serve every task, so they run with projects off too.
func (f *Fleet) tickProjects(ctx context.Context, now time.Time) {
	f.tickSnapshots(ctx, now) // snapshots.go
	if !f.cfg.Projects.On() {
		return
	}
	f.startPlans(now)      // projects.go: plan import, dependency release, parking, loops
	f.tickJobs(ctx, now)   // jobs.go: scheduler wiring
	f.tickMerges(ctx, now) // merges.go
}

// bgState is what the passes running beside the tick share: the context Shutdown cancels.
type bgState struct {
	mu      sync.Mutex
	ctx     context.Context
	cancel  context.CancelFunc
	stopped bool
}

// bgCtx is the context of the passes running beside the tick; Shutdown cancels it.
func (f *Fleet) bgCtx() context.Context {
	f.bg.mu.Lock()
	defer f.bg.mu.Unlock()
	if f.bg.ctx == nil {
		f.bg.ctx, f.bg.cancel = context.WithCancel(context.Background())
	}
	return f.bg.ctx
}

// goPass runs pass beside the tick, counted in wg; false, and nothing run, once Shutdown has begun.
func (f *Fleet) goPass(wg *sync.WaitGroup, pass func(ctx context.Context)) bool {
	ctx := f.bgCtx()
	f.bg.mu.Lock()
	defer f.bg.mu.Unlock()
	if f.bg.stopped {
		return false
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		pass(ctx)
	}()
	return true
}

// Settle waits for the passes running beside the tick to end.
func (f *Fleet) Settle() {
	f.snaps.wg.Wait()
	f.proj.wg.Wait()
	f.loginWG.Wait()
	f.fresh.wg.Wait()
}

// Shutdown cancels the passes running beside the tick, starts no more, and waits for them: call it before the ledger closes.
func (f *Fleet) Shutdown() {
	f.bgCtx()
	f.bg.mu.Lock()
	f.bg.stopped = true
	f.bg.cancel()
	f.bg.mu.Unlock()
	f.refusals.wg.Wait()
	f.ctokens.wg.Wait()
	f.Settle()
}

// stopping says Shutdown has begun.
func (f *Fleet) stopping() bool { return f.bgCtx().Err() != nil }
