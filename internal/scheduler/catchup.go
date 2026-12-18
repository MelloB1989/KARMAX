package scheduler

import (
	"math/rand"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	"go.uber.org/zap"
)

// Catch-up: runs missed while the daemon was down.
//
// robfig/cron computes every next fire from process start, so a schedule that
// came due while the daemon was stopped was simply never run. An "@every 24h"
// loop first fired 24 hours after boot and, on a daemon that restarts more
// often than daily, never fired at all; a daily cron missed its day if the
// daemon was down at that minute.
//
// On Start, and whenever a job is added afterwards, each job is checked once:
// if its schedule had a fire time in (anchor, now] — anchor being LastRun, or
// the job's registration time if it has never run — ONE catch-up run is armed,
// however many slots were missed. Catch-ups are staggered (catchUpBaseDelay,
// then catchUpStagger apart, plus jitter) so a restart does not fire every loop
// at once, and they recheck the job when they go off, so a job that has run in
// the meantime, or been removed, is left alone. The normal cadence carries on
// unchanged afterwards.

const (
	catchUpBaseDelay = 45 * time.Second
	catchUpStagger   = 5 * time.Second
	catchUpMaxJitter = 3 * time.Second
	// A catch-up is skipped if the normal cadence will fire the job within
	// this long after the catch-up would: it adds nothing but a double run.
	catchUpMinLead = 5 * time.Minute
)

// cronParser matches cron.New(cron.WithSeconds()).
var cronParser = cron.NewParser(
	cron.Second | cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor,
)

func defaultJitter() time.Duration {
	return time.Duration(rand.Int63n(int64(catchUpMaxJitter)))
}

// catchUpEnabled decides whether a job's missed runs are made up.
//
// Declared, recurring work (yaml loops, loopkit and signed loops, recipes and
// agent schedule triggers) catches up by default: missing a day of it is the
// bug this exists for. Such a job opts out with `catch_up: false` in its
// payload. Ad-hoc jobs (the scheduler tool's reminders, uuid ids) keep the
// stored CatchUp flag's opt-in meaning, since a reminder delivered hours late
// is usually worse than none.
func catchUpEnabled(j ScheduledJob) bool {
	if v, ok := j.Payload["catch_up"].(bool); ok {
		return v
	}
	if j.CatchUp {
		return true
	}
	for _, p := range []string{"loop:", "loopkit:", "recipe:", "agent:"} {
		if strings.HasPrefix(j.ID, p) {
			return true
		}
	}
	return false
}

// missedRun reports whether spec had a fire time in (anchor, now].
func missedRun(spec string, anchor, now time.Time) (bool, cron.Schedule) {
	sched, err := cronParser.Parse(spec)
	if err != nil || anchor.IsZero() {
		return false, sched
	}
	next := sched.Next(anchor.In(time.Local))
	return !next.IsZero() && !next.After(now), sched
}

func catchUpAnchor(e *jobEntry) time.Time {
	if e.job.LastRun != nil {
		return *e.job.LastRun
	}
	return e.createdAt
}

// considerCatchUpLocked arms one catch-up run for id if it missed a slot.
// Callers hold s.mu.
func (s *Scheduler) considerCatchUpLocked(id string) {
	e, ok := s.jobs[id]
	if !ok || !e.job.Enabled || s.catchUpPending[id] || !catchUpEnabled(e.job) {
		return
	}
	now := s.now()
	anchor := catchUpAnchor(e)
	due, sched := missedRun(e.job.Cron, anchor, now)
	if !due {
		return
	}

	delay := catchUpBaseDelay + time.Duration(s.catchUpSeq)*catchUpStagger + s.jitter()
	if regular := sched.Next(now); !regular.IsZero() && !regular.After(now.Add(delay+catchUpMinLead)) {
		return // the ordinary cadence is about to run it anyway
	}
	s.catchUpSeq++
	s.catchUpPending[id] = true

	s.log.Info("scheduling catch-up run for a job missed while down",
		zap.String("job", e.job.Name), zap.Time("anchor", anchor), zap.Duration("in", delay))
	s.afterFunc(delay, func() { s.runCatchUp(id, anchor) })
}

// runCatchUp fires the armed catch-up unless the job has gone, or has already
// run since the catch-up was decided on.
func (s *Scheduler) runCatchUp(id string, anchor time.Time) {
	s.mu.Lock()
	delete(s.catchUpPending, id)
	e, ok := s.jobs[id]
	stillDue := ok && e.job.Enabled && catchUpEnabled(e.job) &&
		(e.job.LastRun == nil || !e.job.LastRun.After(anchor))
	s.mu.Unlock()
	if stillDue {
		s.fireJob(id)
	}
}
