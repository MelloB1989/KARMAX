package runtime

import (
	"context"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/callarchive"
)

// startCallArchive sweeps finished calls into the archive in the background: soon after
// start, every quarter hour, and after each conversation ends. Off unless configured.
func (rt *KarmaxRuntime) startCallArchive(ctx context.Context) {
	cfg := callarchive.FromConfig(rt.cfg)
	if !cfg.Enabled() {
		return
	}
	a := callarchive.New(cfg, rt.log)
	rt.callArchive.Store(a)
	go a.Run(ctx)
	rt.log.Info("call archive on", zap.String("dir", cfg.Dir), zap.Strings("sources", cfg.Sources))
}

// callEnded tells the call archive a conversation is over, so the call is archived soon.
func (rt *KarmaxRuntime) callEnded() {
	if rt == nil {
		return
	}
	if a := rt.callArchive.Load(); a != nil {
		a.Nudge()
	}
}
