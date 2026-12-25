package scheduler

import (
	"encoding/json"
	"fmt"
	"reflect"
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
// later. New ones are timers. Of the rows left from before, the ones that are
// surely finished are retired here, and the operator is asked about the rest.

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

// Marks of a job whose cron names one date.
const (
	// MarkYearly: whoever set it said that it comes back every year.
	MarkYearly = "yearly"
	// MarkAsked: it ran, nothing tells whether it was meant to run once, and
	// the operator was told so. It still runs.
	MarkAsked = "asked"
	// MarkFinished: it was meant to run once and did. It is kept, disabled.
	MarkFinished = "finished"
)

// PinnedToOneDate reports a cron that names one day of one month, so it comes
// back every year on it.
func PinnedToOneDate(spec string) bool {
	f := dateFields(spec)
	return f != nil && single(f[3]) && single(f[4]) && (f[5] == "*" || f[5] == "?")
}

// dateFields are the six fields of a cron, without its time zone; nil for none.
func dateFields(spec string) []string {
	f := strings.Fields(spec)
	if len(f) > 0 && (strings.HasPrefix(f[0], "TZ=") || strings.HasPrefix(f[0], "CRON_TZ=")) {
		f = f[1:]
	}
	if len(f) == 5 {
		f = append([]string{"0"}, f...)
	}
	if len(f) != 6 {
		return nil
	}
	return f
}

// single reports a field with one value: a number, or a month's name.
func single(field string) bool {
	if _, err := strconv.Atoi(field); err == nil {
		return true
	}
	_, err := time.Parse("Jan", field)
	return err == nil
}

// aboutADate reports a job set by a tool on one date, which may have been meant
// to run once. A job declared in a file has a prefixed id and its date was
// written on purpose.
func aboutADate(id, spec string) bool {
	return !strings.Contains(id, ":") && PinnedToOneDate(spec)
}

// FinishedOneShots lists jobs that have run, are pinned to one date, and were
// not said to be yearly. A yearly job looks the same, so they still run.
func (s *Scheduler) FinishedOneShots() []ScheduledJob {
	out := []ScheduledJob{}
	for _, j := range s.ListJobs() {
		if j.RunCount > 0 && j.Mark != MarkYearly && aboutADate(j.ID, j.Cron) {
			out = append(out, j)
		}
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Name < out[k].Name })
	return out
}

// Unasked are the finished one-shots the operator was not told of yet.
func (s *Scheduler) Unasked() []ScheduledJob {
	var out []ScheduledJob
	for _, j := range s.FinishedOneShots() {
		if j.Mark == "" {
			out = append(out, j)
		}
	}
	return out
}

// RetireFinished retires the jobs that surely were meant to run once and did.
func (s *Scheduler) RetireFinished() {
	for _, j := range s.FinishedOneShots() {
		sure, err := s.surelyOnce(j)
		if err == nil && sure {
			err = s.Retire(j.ID)
		}
		if err != nil {
			s.log.Warn("could not settle whether a job was meant to run once; it is kept", zap.String("job", j.Name), zap.Error(err))
		} else if sure {
			s.log.Info("a job that was set to run once and did is retired; karmax scheduler yearly brings it back",
				zap.String("job", j.Name), zap.String("id", j.ID))
		}
	}
}

// bornWithin is how long after a delay was read its row may have been written.
const bornWithin = 2 * time.Minute

// surelyOnce reports a job that was set with a delay ("in 20 minutes"), which
// is a single run whatever its cron says. The turn that set it must still be on
// record, alone in naming the job, and everything must agree: the row was
// written when that delay leads to the cron's minute, says what the call said,
// and ran once, in that minute. A job set or restated with a cron never does.
func (s *Scheduler) surelyOnce(j ScheduledJob) (bool, error) {
	if j.RunCount != 1 || j.LastRun == nil {
		return false, nil
	}
	row, err := s.store.GetJob(j.ID)
	if err != nil {
		return false, err
	}
	ran := j.LastRun.In(s.zone)
	ran = ran.Add(-time.Duration(ran.Second())*time.Second - time.Duration(ran.Nanosecond()))
	if j.Cron != fmt.Sprintf("0 %d %d %d %d *", ran.Minute(), ran.Hour(), ran.Day(), int(ran.Month())) {
		return false, nil
	}
	turns, err := s.store.ToolCallsWith("delay_minutes")
	if err != nil {
		return false, err
	}
	crons, err := s.store.ToolCallsWith("cron")
	if err != nil {
		return false, err
	}
	for _, t := range crons {
		for _, c := range jobCalls(t.ToolCalls, j.Name) {
			if c.Input.Cron != "" {
				return false, nil // set by its date too: that may be the one that counts
			}
		}
	}
	matches := 0
	for _, t := range turns {
		for _, c := range jobCalls(t.ToolCalls, j.Name) {
			set := ran.Add(-time.Duration(int(c.Input.Delay)) * time.Minute)
			after := row.CreatedAt.Sub(set)
			if t.AgentID == j.AgentID && c.Error == "" && int(c.Input.Delay) > 0 && after > -time.Second && after < bornWithin &&
				!t.CreatedAt.Before(row.CreatedAt) && saysTheSame(c.Input.Payload, j) {
				matches++
			}
		}
	}
	return matches == 1, nil
}

// jobCall is a stored call of scheduler.add.
type jobCall struct {
	Name  string `json:"name"`
	Error string `json:"error"`
	Input struct {
		Name    string  `json:"name"`
		Cron    string  `json:"cron"`
		Delay   float64 `json:"delay_minutes"`
		Payload string  `json:"payload"`
	} `json:"input"`
}

func jobCalls(stored, job string) []jobCall {
	var all []json.RawMessage
	_ = json.Unmarshal([]byte(stored), &all)
	var out []jobCall
	for _, raw := range all {
		var c jobCall
		// Other tools' inputs have other shapes.
		if json.Unmarshal(raw, &c) == nil && strings.HasSuffix(strings.ReplaceAll(c.Name, "_", "."), "scheduler.add") && sameJobName(c.Input.Name, job) {
			out = append(out, c)
		}
	}
	return out
}

// saysTheSame reports a job that holds everything the call's payload said. A
// job holds more: who set it.
func saysTheSame(payload string, j ScheduledJob) bool {
	said := map[string]any{}
	if payload != "" && json.Unmarshal([]byte(payload), &said) != nil {
		// It was no object, or it is cut short on record.
		return j.Payload["task"] == j.Name && !strings.HasSuffix(payload, "…")
	}
	for k, v := range said {
		if !reflect.DeepEqual(j.Payload[k], v) {
			return false
		}
	}
	return len(said) > 0
}

// Asked records that the operator was told of these jobs.
func (s *Scheduler) Asked(jobs []ScheduledJob) error {
	for _, j := range jobs {
		if err := s.mark(j.ID, MarkAsked, true); err != nil {
			return err
		}
	}
	return nil
}

// Retire ends a job that was meant to run once. Its row stays, disabled.
func (s *Scheduler) Retire(id string) error {
	if err := s.dated(id); err != nil {
		return err
	}
	return s.mark(id, MarkFinished, false)
}

// KeepYearly records that a job is meant to come back every year, and starts a
// retired one again.
func (s *Scheduler) KeepYearly(id string) error {
	if err := s.dated(id); err != nil {
		return err
	}
	s.mu.RLock()
	_, running := s.jobs[id]
	s.mu.RUnlock()
	if running {
		return s.mark(id, MarkYearly, true)
	}
	sj, err := s.store.GetJob(id)
	if err != nil {
		return err
	}
	if sj.Mark != MarkFinished {
		return fmt.Errorf("the job %s was not retired", id)
	}
	j := fromStored(*sj)
	j.Enabled, j.Mark = true, MarkYearly
	return s.AddJob(j)
}

// dated is an error for a job that is none of this file's business.
func (s *Scheduler) dated(id string) error {
	sj, err := s.store.GetJob(id)
	if err != nil {
		return fmt.Errorf("job not found: %s", id)
	}
	if !aboutADate(sj.ID, sj.Cron) {
		return fmt.Errorf("the job %q (%s) is not one that names a single date", sj.Name, sj.Cron)
	}
	return nil
}

func (s *Scheduler) mark(id, mark string, enabled bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.store.MarkJob(id, mark, enabled); err != nil {
		return err
	}
	if e, ok := s.jobs[id]; ok {
		e.job.Mark = mark
		if !enabled {
			s.cron.Remove(e.entryID)
			delete(s.jobs, id)
		}
	}
	return nil
}
