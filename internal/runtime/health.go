package runtime

import (
	"path/filepath"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/logtally"
	"github.com/MelloB1989/karmax/internal/recipes"
	"github.com/MelloB1989/karmax/internal/scheduler"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// healthWindow is how far back `karmax status` looks for trouble.
const healthWindow = 24 * time.Hour

// SystemHealth is what went wrong lately outside any one loop's standing.
type SystemHealth struct {
	Since       time.Time            `json:"since"`
	FailedRuns  []store.FailureCount `json:"failed_runs"`
	FailedTurns []store.FailureCount `json:"failed_turns"`
	DeadLetters []store.FailureCount `json:"dead_letters"`
	// LogErrors are counted in memory from LogErrorsSince, which is later than
	// Since when the daemon started within the window.
	LogErrors      []logtally.FileCount `json:"log_errors"`
	LogErrorsSince time.Time            `json:"log_errors_since"`
	// FinishedOneShots already ran and are stored as yearly crons.
	FinishedOneShots []scheduler.ScheduledJob `json:"finished_one_shots"`
	// ChannelWarnings are channels set up unsafely, e.g. a webhook without a token.
	ChannelWarnings []string `json:"channel_warnings"`
}

// SystemHealthReport reads the last day's failures. A count that cannot be
// read is an error, never a zero.
func (rt *KarmaxRuntime) SystemHealthReport() (SystemHealth, error) {
	h := SystemHealth{Since: time.Now().Add(-healthWindow), FinishedOneShots: []scheduler.ScheduledJob{}}
	var err error
	if h.FailedRuns, err = rt.store.LoopFailuresSince(h.Since); err != nil {
		return h, err
	}
	if h.FailedTurns, err = rt.store.TurnFailuresSince(h.Since); err != nil {
		return h, err
	}
	if h.DeadLetters, err = rt.store.DeadLettersSince(h.Since); err != nil {
		return h, err
	}
	h.LogErrors, h.LogErrorsSince = logtally.Since(h.Since)
	if rt.comms != nil {
		h.ChannelWarnings = rt.comms.ChannelWarnings()
	}
	if rt.circles != nil {
		if problem := CircleProblem(true, rt.cfg.Harness.Circles); problem != "" {
			h.ChannelWarnings = append(h.ChannelWarnings, "other people and groups: "+problem)
		}
	}
	if rt.scheduler != nil {
		h.FinishedOneShots = append(h.FinishedOneShots, rt.scheduler.FinishedOneShots()...)
	}
	return h, nil
}

// recipeHealth is the standing of every loaded recipe, and of every recipe
// file that is too broken to load, which otherwise shows only in the log.
func (rt *KarmaxRuntime) recipeHealth(states map[string]store.LoopState, now time.Time) []LoopHealth {
	var out []LoopHealth
	rt.recipeMu.RLock()
	for name, r := range rt.recipeLoops {
		// "@every …" is an interval; anything else is a cron.
		schedule := loopkit.Schedule{Cron: r.On.Schedule}
		if every, ok := cutEvery(r.On.Schedule); ok {
			schedule = loopkit.Every(every)
		}
		out = append(out, loopStanding("recipe:"+name, schedule, states, now, rt.startedAt))
	}
	rt.recipeMu.RUnlock()

	for _, l := range recipes.LoadAll(recipes.Dir()) {
		if l.Err != nil {
			out = append(out, LoopHealth{Name: "recipe:" + recipeFileName(l.Path), Broken: true, LastError: l.Err.Error()})
		}
	}
	return out
}

func cutEvery(spec string) (string, bool) {
	every, ok := strings.CutPrefix(strings.TrimSpace(spec), "@every ")
	return strings.TrimSpace(every), ok
}

func recipeFileName(path string) string {
	return strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
}

// loopStanding reads one loop's standing out of the recorded states.
func loopStanding(name string, schedule loopkit.Schedule, states map[string]store.LoopState, now, startedAt time.Time) LoopHealth {
	h := LoopHealth{Name: name, Schedule: renderSchedule(schedule)}
	st, seen := states[name]
	if seen {
		h.LastSuccess = st.LastSuccessAt
		h.LastFailure = st.LastFailureAt
		h.ConsecFails = st.ConsecFails
		h.RetryAt = st.NextRetryAt
		h.LastError = st.LastError
		h.Running = st.LeaseUntil != nil && st.LeaseUntil.After(now)
	}
	h.Dark = isDark(schedule, h.LastSuccess, seen, now, startedAt)
	return h
}
