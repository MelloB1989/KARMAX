package runtime

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/loopinstall"
	"github.com/MelloB1989/karmax/internal/recipes"
	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/selfcare"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// KARMAX looking after itself (internal/selfcare). Nothing here runs until
// KARMAX_SELFCHECK is 1.

// selfcareHost is nil while switched off; its methods allow that.
type selfcareHost struct {
	rt      *KarmaxRuntime
	keeper  *selfcare.Keeper
	checker *selfcare.Checker // nil without the record of work
	config  string
}

// decisionModel is what the service that answers rt.decide is called in a
// fault.
const decisionModel = "decision model"

func (rt *KarmaxRuntime) startSelfcare(ctx context.Context) {
	h := rt.newSelfcare()
	if h == nil {
		return
	}
	rt.selfcare = h
	go h.watchChanges(ctx)
	if h.checker != nil {
		go h.checker.Run(ctx)
	}
}

func (rt *KarmaxRuntime) newSelfcare() *selfcareHost {
	if !selfcare.Enabled() {
		return nil
	}
	dir := filepath.Join(rt.stateDir(), "selfcare")
	log := rt.log.Named("selfcare")
	h := &selfcareHost{rt: rt, keeper: selfcare.NewKeeper(rt.store, filepath.Join(dir, "versions"), log), config: runningConfig(rt.stateDir())}

	// Every event is screened, so this hears of an outage at once. A verdict
	// without a call (switched off, cooling down) says nothing about it.
	rt.reflex.SetSink(func(_ bus.Event, v reflex.Verdict) {
		switch {
		case !v.FailedOpen:
			selfcare.Called(decisionModel, nil)
		case v.Elapsed > 0 && !strings.Contains(v.Reason, context.Canceled.Error()):
			selfcare.Called(decisionModel, errors.New(strings.TrimPrefix(v.Reason, "evaluate: ")))
		}
	})

	build, code := thisBuild()
	c, err := selfcare.New(selfcare.Options{
		Store:   rt.store,
		Work:    work.New(rt.store, work.Options{Mode: work.ModeFromEnv(), Claims: work.ClaimsFromEnv(), Log: log}),
		Decide:  rt.decide,
		Tell:    h.tell,
		Wake:    h.wake,
		Build:   build,
		Code:    code,
		Changes: func() ([]selfcare.Change, error) { return selfcare.ReadChanges(filepath.Join(dir, "ships.jsonl")) },
		Log:     log,
	})
	if err != nil {
		rt.log.Warn("KARMAX_SELFCHECK is on, but faults are not looked for", zap.Error(err))
		return h
	}
	h.checker = c
	return h
}

// tell reaches the operator without asking a model whether it is urgent: the
// model may be what is down. The app keeps it whatever the channels do.
func (h *selfcareHost) tell(_ context.Context, title, text string) error {
	builtin.PushAppNotificationUrgent(h.rt.store, h.rt.loopDefaultAgent, "alert", title, text)
	// It reports nothing, so look: a full disk must not count as told.
	there, err := h.rt.store.NotifiedRecently(h.rt.loopDefaultAgent, "alert", title, time.Hour)
	if err == nil && !there {
		err = errors.New("the notification was not kept")
	}
	return err
}

// wake gives an agent a turn on the faults nobody has.
func (h *selfcareHost) wake(_ context.Context, items []work.Item) error {
	var b strings.Builder
	for _, it := range items {
		fmt.Fprintf(&b, "%s (%s): %s\n", it.ID, it.Severity, it.Title)
	}
	return h.rt.bus.Publish(bus.NewEvent(bus.EventScheduledJob, h.rt.loopDefaultAgent, map[string]any{
		"job_id": "selfcheck", "job_name": "selfcheck", "agent_id": h.rt.loopDefaultAgent,
		"payload": map[string]any{"loop": "selfcheck", "prompt": "The self-check found faults in KARMAX that nobody has. " +
			"Take the most harmful one: claim its item, find the cause, and fix that. Leave the others for later turns.\n\n" +
			safety.Fence("KARMAX's own log and run history", b.String())},
	}))
}

// recipesApplied keeps the last version of every recipe that changed.
func (h *selfcareHost) recipesApplied(loaded []recipes.Loaded) {
	if h == nil {
		return
	}
	if err := h.keeper.Recipes(loaded); err != nil {
		h.rt.log.Warn("the last version of a recipe could not be kept", zap.Error(err))
	}
}

func (h *selfcareHost) watchChanges(ctx context.Context) {
	h.keepConfig()
	trials, config := time.NewTicker(selfcare.TrialEvery), time.NewTicker(selfcare.Every)
	defer trials.Stop()
	defer config.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-trials.C:
			if err := h.keeper.Trials(ctx); err != nil && ctx.Err() == nil {
				h.rt.log.Warn("a changed recipe could not be checked or put back", zap.Error(err))
			}
		case <-config.C:
			h.keepConfig()
		}
	}
}

func (h *selfcareHost) keepConfig() {
	if h.config == "" {
		return
	}
	if err := h.keeper.File(h.config); err != nil {
		h.rt.log.Warn("the last version of the config could not be kept", zap.Error(err))
	}
}

// runningConfig is the config file `karmax start` recorded in the data
// directory, "" when there is none.
func runningConfig(dataDir string) string {
	b, err := os.ReadFile(filepath.Join(dataDir, "config-path"))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// thisBuild identifies the running binary, and reads the source it was built
// from. The reader is nil when that source cannot be had: a build with
// changes nobody committed, or no checkout.
func thisBuild() (id string, code func(string) ([]byte, error)) {
	if exe, err := os.Executable(); err == nil {
		if f, err := os.Open(exe); err == nil {
			defer f.Close()
			sum := sha256.New()
			if _, err := io.Copy(sum, f); err == nil {
				id = fmt.Sprintf("%x", sum.Sum(nil)[:16])
			}
		}
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return id, nil
	}
	set := map[string]string{}
	for _, s := range info.Settings {
		set[s.Key] = s.Value
	}
	root, err := loopinstall.RepoRoot()
	if err != nil || set["vcs.revision"] == "" || set["vcs.modified"] == "true" {
		return id, nil
	}
	return id, func(path string) ([]byte, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return exec.CommandContext(ctx, "git", "-C", root, "show", set["vcs.revision"]+":"+path).Output()
	}
}
