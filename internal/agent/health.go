package agent

import (
	"context"
	"errors"
	"time"

	"go.uber.org/zap"
)

func (a *Agent) StartHealthCheck(ctx context.Context) {
	interval := time.Duration(a.def.HealthCheck.IntervalSeconds) * time.Second
	if interval <= 0 {
		interval = 30 * time.Second
	}

	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		consecutiveFailures := 0

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if a.Status() != StatusRunning {
					continue
				}

				healthy := a.checkHealth()
				if healthy {
					consecutiveFailures = 0
					continue
				}

				consecutiveFailures++
				a.log.Warn("health check failed",
					zap.Int("consecutive_failures", consecutiveFailures))

				if consecutiveFailures >= 3 {
					a.log.Error("agent unhealthy, triggering restart")
					a.handleRestart(ctx)
					consecutiveFailures = 0
				}
			}
		}
	}()
}

func (a *Agent) checkHealth() bool {
	a.mu.RLock()
	status := a.status
	lastEvt := a.lastEvent
	a.mu.RUnlock()

	if status != StatusRunning {
		return false
	}

	if a.def.HealthCheck.PingPrompt != "" {
		// Agent responds to pings via its event loop — check if it's still processing
		if !lastEvt.IsZero() && time.Since(lastEvt) < 5*time.Minute {
			return true
		}
	}

	return true
}

// handleRestart reports whether the agent runs again, and not that it gave up.
func (a *Agent) handleRestart(ctx context.Context) (again bool) {
	policy := a.def.RestartPolicy
	if policy == RestartNever {
		a.mu.Lock()
		a.status = StatusFailed
		a.mu.Unlock()
		return false
	}

	a.mu.Lock()
	a.restarts++
	a.restartsInRow++
	restarts := a.restartsInRow
	wake := make(chan struct{})
	a.wakeRestart = wake
	after := a.after
	a.mu.Unlock()
	if after == nil {
		after = time.After
	}

	if a.def.MaxRestarts > 0 && restarts > a.def.MaxRestarts {
		a.log.Error("max restarts exceeded", zap.Int("restarts", restarts))
		a.mu.Lock()
		a.status = StatusFailed
		a.mu.Unlock()
		return false
	}

	// Longer each time, until a turn works.
	backoff := time.Duration(1<<uint(min(restarts, 8))) * time.Second
	if backoff > 5*time.Minute {
		backoff = 5 * time.Minute
	}

	a.log.Info("restarting agent", zap.Duration("backoff", backoff), zap.Int("restart_count", restarts))

	a.Stop()
	select {
	case <-after(backoff):
	case <-wake:
		// Not counted: what is said to be back may not be back here, and
		// the agent may only have so many restarts.
		a.log.Info("the model answers again; not waiting any longer")
		a.mu.Lock()
		a.restartsInRow = max(0, a.restartsInRow-1)
		a.mu.Unlock()
	case <-ctx.Done():
	}

	if ctx.Err() != nil {
		return false
	}
	// Another error is that it runs already: somebody else started it meanwhile.
	return !errors.Is(a.Start(ctx), errStartCut)
}

// ModelBack tells the agent that the model answers again, whoever found out: a
// paused restart goes ahead, and lanes that wait for it ask it now.
func (a *Agent) ModelBack() {
	a.mu.Lock()
	if a.wakeRestart != nil {
		close(a.wakeRestart)
		a.wakeRestart = nil
	}
	l := a.lanes
	a.mu.Unlock()
	if l != nil {
		l.modelBack()
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
