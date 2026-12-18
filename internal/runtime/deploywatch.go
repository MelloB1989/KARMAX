package runtime

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// deploy-watch: continuous deployment of this daemon from its own repository,
// as a compiled-in loop.
//
// Switched on by KARMAX_DEPLOY_WATCH, the path of a deploy script that
// implements two commands:
//
//	<script> check         fetch, check CI, plan; prints "action=<a> sha=<sha> ..."
//	<script> launch <sha>  start the deploy of <sha> as a job of its own, return at once
//
// The loop only decides. The deploy itself (build, swap, restart, health check,
// rollback) runs in a separate launchd job, because it restarts this daemon:
// anything still running as a child of the daemon would die with it.
//
// Compiled-in rather than a signed WASM loop: it must run git, gh and the
// deploy script, and the WASM sandbox has no process execution. Granting
// one would widen the sandbox for every signed loop. It runs fixed argv
// with no shell and no model session, so polling every minute costs no
// Claude quota.
const (
	deployWatchName     = "deploy-watch"
	deployCheckTimeout  = 3 * time.Minute
	deployLaunchTimeout = 30 * time.Second
)

func (rt *KarmaxRuntime) registerDeployWatch() {
	script := strings.TrimSpace(os.Getenv("KARMAX_DEPLOY_WATCH"))
	if script == "" || strings.EqualFold(script, "off") {
		return
	}
	if strings.HasPrefix(script, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			script = filepath.Join(home, script[2:])
		}
	}
	every := strings.TrimSpace(os.Getenv("KARMAX_DEPLOY_WATCH_EVERY"))
	if every == "" {
		every = "1m"
	}
	w := &deployWatch{script: script, log: rt.log}
	loopkit.Register(loopkit.Loop{
		Name:        deployWatchName,
		Description: "Deploys main to this machine once CI passed: checks with " + script + " check and hands a deploy to " + script + " launch.",
		Schedule:    loopkit.Every(every),
		Run: func(ctx context.Context, _ loopkit.Kit) error {
			return w.run(ctx)
		},
	})
	rt.log.Info("deploy-watch registered: main is deployed here once CI passes", zap.String("script", script), zap.String("every", every))
}

type deployWatch struct {
	script string
	log    *zap.Logger

	mu   sync.Mutex
	last string // the last decision logged, so an unchanged one is not logged every minute
}

// deployDecision is the last line of `<script> check`: space-separated key=value
// pairs, the first being action (none, wait, skip, paused, busy, deploy).
type deployDecision map[string]string

func parseDeployDecision(out string) deployDecision {
	var last string
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		if l := strings.TrimSpace(sc.Text()); strings.HasPrefix(l, "action=") {
			last = l
		}
	}
	if last == "" {
		return nil
	}
	d := deployDecision{}
	for _, f := range strings.Fields(last) {
		if k, v, ok := strings.Cut(f, "="); ok {
			d[k] = v
		}
	}
	return d
}

func (w *deployWatch) exec(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := exec.CommandContext(c, w.script, args...).CombinedOutput()
	return string(out), err
}

func (w *deployWatch) run(ctx context.Context) error {
	out, err := w.exec(ctx, deployCheckTimeout, "check")
	if err != nil {
		return fmt.Errorf("deploy-watch: %s check: %w: %s", w.script, err, tail(out, 400))
	}
	d := parseDeployDecision(out)
	if d == nil {
		return fmt.Errorf("deploy-watch: %s check printed no decision: %s", w.script, tail(out, 400))
	}
	w.note(d)
	if d["action"] != "deploy" {
		return nil
	}
	sha := d["sha"]
	if sha == "" {
		return fmt.Errorf("deploy-watch: a deploy decision without a commit")
	}
	lout, err := w.exec(ctx, deployLaunchTimeout, "launch", sha)
	if err != nil {
		return fmt.Errorf("deploy-watch: %s launch %s: %w: %s", w.script, sha, err, tail(lout, 400))
	}
	w.log.Info("deploy-watch: deploy started in its own job", zap.String("sha", sha))
	return nil
}

func (w *deployWatch) note(d deployDecision) {
	key := d["action"] + " " + d["sha"] + " " + d["ci"]
	w.mu.Lock()
	changed := key != w.last
	w.last = key
	w.mu.Unlock()
	if !changed || d["action"] == "none" {
		return
	}
	fields := make([]zap.Field, 0, len(d))
	for k, v := range d {
		fields = append(fields, zap.String(k, v))
	}
	w.log.Info("deploy-watch", fields...)
}

func tail(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return "…" + s[len(s)-n:]
	}
	return s
}
