package scheduler

import (
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Jobs that run once.
//
// A one-shot used to be written as a cron pinned to its minute, hour, day and
// month. Cron has no year, so the finished job stayed and ran again a year
// later. New ones are timers; the rows left from before are reported here.

// OneShot is the timer for a job that runs once at fireAt. It publishes the
// same event a recurring job does. Naming a job the agent already has pending
// moves it rather than adding a second.
func OneShot(agentID, name string, payload map[string]any, fireAt time.Time) store.Timer {
	id := "once:" + agentID + ":" + normalizeJobName(name)
	return store.Timer{
		ID: id, FireAt: fireAt, AgentID: agentID, Kind: string(bus.EventScheduledJob),
		Payload: map[string]any{
			"job_id": id, "job_name": name, "agent_id": agentID, "payload": payload,
		},
	}
}

// PinnedToOneDate reports a cron that names a single minute, hour, day and
// month, so it can only run once a year.
func PinnedToOneDate(spec string) bool {
	f := strings.Fields(withSeconds(spec))
	if len(f) != 6 || (f[5] != "*" && f[5] != "?") {
		return false
	}
	for _, field := range f[:5] {
		if _, err := strconv.Atoi(field); err != nil {
			return false
		}
	}
	return true
}

// FinishedOneShots lists jobs that have run and are pinned to one date: almost
// always a one-shot from before timers, waiting to run again next year. A job
// declared in a file has a prefixed id and its date was written on purpose.
// They are only reported; a yearly job is legitimate and looks the same.
func (s *Scheduler) FinishedOneShots() []ScheduledJob {
	var out []ScheduledJob
	for _, j := range s.ListJobs() {
		if j.RunCount > 0 && !strings.Contains(j.ID, ":") && PinnedToOneDate(j.Cron) {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Name < out[k].Name })
	return out
}

func (s *Scheduler) reportFinishedOneShots() {
	for _, j := range s.FinishedOneShots() {
		next := ""
		if j.NextRun != nil {
			next = j.NextRun.Format(time.RFC3339)
		}
		s.log.Warn("a job that already ran is stored as a yearly cron and will run again",
			zap.String("job", j.Name), zap.String("id", j.ID), zap.String("cron", j.Cron), zap.String("next_run", next))
	}
}
