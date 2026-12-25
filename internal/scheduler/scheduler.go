package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
	"github.com/robfig/cron/v3"
	"go.uber.org/zap"
)

type Scheduler struct {
	// Hold reports a job that stays scheduled and does not run. Set before Start.
	Hold func(ScheduledJob) bool

	zone  *time.Location // the crons are read in it
	cron  *cron.Cron
	store *store.Store
	bus   *bus.Log
	log   *zap.Logger
	jobs  map[string]*jobEntry
	mu    sync.RWMutex
}

type jobEntry struct {
	job     ScheduledJob
	entryID cron.EntryID
}

func New(s *store.Store, b *bus.Log, log *zap.Logger) *Scheduler {
	return &Scheduler{
		zone:  time.Local,
		cron:  cron.New(cron.WithSeconds()),
		store: s,
		bus:   b,
		log:   log,
		jobs:  make(map[string]*jobEntry),
	}
}

// withSeconds accepts a five-field crontab where this scheduler wants six.
//
// The scheduler runs with seconds enabled, which is a superset of crontab and
// also means every ordinary five-field schedule anybody writes is rejected. It
// was caught by a workflow declaring "0 18-22 * * *" — valid crontab, valid in
// KARMAX's own documentation, and silently demoted to manual-only at load. The
// normalisation belongs here rather than in each caller, since the callers are
// the ones that keep getting it wrong.
func withSeconds(spec string) string {
	spec = strings.TrimSpace(spec)
	if strings.HasPrefix(spec, "@") {
		return spec // @every 45m, @daily — not fields at all
	}
	if len(strings.Fields(spec)) == 5 {
		return "0 " + spec
	}
	return spec
}

func (s *Scheduler) AddJob(j ScheduledJob) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if j.ID == "" {
		j.ID = uuid.New().String()
	}

	// A job's identity is its agent and its NAME, not its uuid. Every add used
	// to mint a fresh id, so a model that restated a plan restated the jobs:
	// one request for a daily practice nudge became six rows under three
	// spellings, and the 8 AM job fired three times in the same millisecond —
	// three differently-worded copies of one nudge, in one chat, inside forty
	// seconds. Re-adding a job someone already has must refresh it, not breed.
	for id, existing := range s.jobs {
		if id != j.ID && existing.job.AgentID == j.AgentID && sameJobName(existing.job.Name, j.Name) {
			s.cron.Remove(existing.entryID)
			delete(s.jobs, id)
			if s.store != nil {
				_ = s.store.DeleteJob(id)
			}
			// Keep the old identity and history: the refreshed job is the same
			// job to everything that remembers it.
			j.ID = id
			if j.RunCount == 0 {
				j.RunCount = existing.job.RunCount
			}
		}
	}

	// Remove existing if replacing
	if existing, ok := s.jobs[j.ID]; ok {
		s.cron.Remove(existing.entryID)
	}

	j.Cron = withSeconds(j.Cron)
	entryID, err := s.cron.AddFunc(j.Cron, func() {
		s.fireJob(j.ID)
	})
	if err != nil {
		return fmt.Errorf("invalid cron expression %q: %w", j.Cron, err)
	}

	s.jobs[j.ID] = &jobEntry{
		job:     j,
		entryID: entryID,
	}

	payloadJSON, _ := json.Marshal(j.Payload)
	return s.store.SaveJob(store.StoredJob{
		ID:       j.ID,
		Name:     j.Name,
		Cron:     j.Cron,
		AgentID:  j.AgentID,
		Payload:  string(payloadJSON),
		Enabled:  j.Enabled,
		LastRun:  j.LastRun,
		NextRun:  j.NextRun,
		RunCount: j.RunCount,
		CatchUp:  j.CatchUp,
		Mark:     j.Mark,
	})
}

func (s *Scheduler) RemoveJob(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	entry, ok := s.jobs[id]
	if !ok {
		return fmt.Errorf("job not found: %s", id)
	}

	s.cron.Remove(entry.entryID)
	delete(s.jobs, id)

	return s.store.DeleteJob(id)
}

func (s *Scheduler) Start(ctx context.Context) error {
	storedJobs, err := s.store.ListJobs()
	if err != nil {
		return fmt.Errorf("load jobs: %w", err)
	}

	for _, sj := range storedJobs {
		if !sj.Enabled {
			continue
		}

		j := fromStored(sj)
		if err := s.AddJob(j); err != nil {
			s.log.Error("failed to load job", zap.String("job", sj.Name), zap.Error(err))
		}
	}

	s.RetireFinished()
	s.cron.Start()
	s.log.Info("scheduler started", zap.Int("jobs", len(s.jobs)))

	go func() {
		<-ctx.Done()
		s.Stop()
	}()

	return nil
}

func fromStored(sj store.StoredJob) ScheduledJob {
	var payload map[string]any
	json.Unmarshal([]byte(sj.Payload), &payload)
	return ScheduledJob{
		ID:       sj.ID,
		Name:     sj.Name,
		Cron:     sj.Cron,
		AgentID:  sj.AgentID,
		Payload:  payload,
		Enabled:  sj.Enabled,
		LastRun:  sj.LastRun,
		NextRun:  sj.NextRun,
		RunCount: sj.RunCount,
		CatchUp:  sj.CatchUp,
		Mark:     sj.Mark,
	}
}

func (s *Scheduler) Stop() {
	ctx := s.cron.Stop()
	<-ctx.Done()
	s.log.Info("scheduler stopped")
}

func (s *Scheduler) ListJobs() []ScheduledJob {
	s.mu.RLock()
	defer s.mu.RUnlock()

	jobs := make([]ScheduledJob, 0, len(s.jobs))
	for _, entry := range s.jobs {
		j := entry.job

		cronEntry := s.cron.Entry(entry.entryID)
		if !cronEntry.Next.IsZero() {
			next := cronEntry.Next
			j.NextRun = &next
		}

		jobs = append(jobs, j)
	}
	return jobs
}

func (s *Scheduler) RunJobNow(id string) error {
	s.mu.RLock()
	_, ok := s.jobs[id]
	s.mu.RUnlock()

	if !ok {
		return fmt.Errorf("job not found: %s", id)
	}

	go s.fireJob(id)
	return nil
}

// EventFor is the event a job publishes when it fires.
func EventFor(j ScheduledJob) bus.Event {
	return bus.NewEvent(bus.EventScheduledJob, j.AgentID, map[string]any{
		"job_id":   j.ID,
		"job_name": j.Name,
		"agent_id": j.AgentID,
		"payload":  j.Payload,
	}).By(bus.CauseSetter)
}

func (s *Scheduler) fireJob(id string) {
	s.mu.RLock()
	entry, ok := s.jobs[id]
	s.mu.RUnlock()

	if !ok {
		return
	}

	j := entry.job
	if s.Hold != nil && s.Hold(j) {
		s.log.Info("a scheduled job is held and did not run", zap.String("job", j.Name))
		return
	}
	now := time.Now()

	s.log.Info("firing scheduled job", zap.String("job", j.Name), zap.String("agent", j.AgentID))

	if err := s.bus.Publish(EventFor(j)); err != nil {
		s.log.Error("scheduled job did not fire — the event could not be recorded",
			zap.String("job", j.Name), zap.Error(err))
	}

	s.mu.Lock()
	entry.job.LastRun = &now
	entry.job.RunCount++
	s.mu.Unlock()

	cronEntry := s.cron.Entry(entry.entryID)
	var nextRun *time.Time
	if !cronEntry.Next.IsZero() {
		next := cronEntry.Next
		nextRun = &next
	}

	s.store.UpdateJobRun(id, now, nextRun)
}

// sameJobName compares job names the way a model re-writes them: case and the
// choice between dashes, underscores and spaces do not make a different job.
// "leetcode-daily-nudge", "leetcode_daily_nudge" and "Leetcode Daily Nudge"
// are one job three ways.
func sameJobName(a, b string) bool {
	return normalizeJobName(a) == normalizeJobName(b)
}

func normalizeJobName(s string) string {
	var out []rune
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch r {
		case '-', '_', ' ':
			out = append(out, '_')
		default:
			out = append(out, r)
		}
	}
	return string(out)
}
