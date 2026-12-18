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
	cron  *cron.Cron
	store *store.Store
	bus   *bus.Log
	log   *zap.Logger
	jobs  map[string]*jobEntry
	mu    sync.RWMutex

	// Catch-up state (see catchup.go). started gates catch-up so jobs loaded
	// before Start are considered once, by Start, rather than twice.
	started        bool
	catchUpPending map[string]bool
	catchUpSeq     int

	// Seams for tests: the clock, and how a delayed catch-up is armed.
	now       func() time.Time
	afterFunc func(time.Duration, func())
	jitter    func() time.Duration
}

type jobEntry struct {
	job     ScheduledJob
	entryID cron.EntryID
	// createdAt is when the job was first registered (the store's created_at),
	// the anchor for a job that has never run.
	createdAt time.Time
}

func New(s *store.Store, b *bus.Log, log *zap.Logger) *Scheduler {
	return &Scheduler{
		cron:           cron.New(cron.WithSeconds()),
		store:          s,
		bus:            b,
		log:            log,
		jobs:           make(map[string]*jobEntry),
		catchUpPending: make(map[string]bool),
		now:            time.Now,
		afterFunc:      func(d time.Duration, f func()) { time.AfterFunc(d, f) },
		jitter:         defaultJitter,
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
			if j.LastRun == nil {
				j.LastRun = existing.job.LastRun
			}
		}
	}

	// Remove existing if replacing
	createdAt := time.Time{}
	if existing, ok := s.jobs[j.ID]; ok {
		s.cron.Remove(existing.entryID)
		createdAt = existing.createdAt
		if j.LastRun == nil {
			j.LastRun = existing.job.LastRun
		}
		if j.RunCount == 0 {
			j.RunCount = existing.job.RunCount
		}
	}

	// Re-registering a job must not erase its history. Every loop re-adds its
	// job at boot with no LastRun, and SaveJob used to write that nil over the
	// persisted last_run, so no restart ever knew when a loop had last fired.
	if s.store != nil && (j.LastRun == nil || createdAt.IsZero()) {
		if prev, err := s.store.GetJob(j.ID); err == nil && prev != nil {
			if j.LastRun == nil {
				j.LastRun = prev.LastRun
			}
			if j.RunCount == 0 {
				j.RunCount = prev.RunCount
			}
			if createdAt.IsZero() {
				createdAt = prev.CreatedAt
			}
		}
	}
	if createdAt.IsZero() {
		createdAt = s.now()
	}

	j.Cron = withSeconds(j.Cron)
	entryID, err := s.cron.AddFunc(j.Cron, func() {
		s.fireJob(j.ID)
	})
	if err != nil {
		return fmt.Errorf("invalid cron expression %q: %w", j.Cron, err)
	}

	s.jobs[j.ID] = &jobEntry{
		job:       j,
		entryID:   entryID,
		createdAt: createdAt,
	}
	if s.started {
		s.considerCatchUpLocked(j.ID)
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

		var payload map[string]any
		json.Unmarshal([]byte(sj.Payload), &payload)

		j := ScheduledJob{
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
		}

		if err := s.AddJob(j); err != nil {
			s.log.Error("failed to load job", zap.String("job", sj.Name), zap.Error(err))
		}
	}

	s.cron.Start()

	// Runs missed while the daemon was down. Jobs added after this point (the
	// loops register theirs after Start) are considered by AddJob.
	s.mu.Lock()
	s.started = true
	for id := range s.jobs {
		s.considerCatchUpLocked(id)
	}
	s.mu.Unlock()

	s.log.Info("scheduler started", zap.Int("jobs", len(s.jobs)))

	go func() {
		<-ctx.Done()
		s.Stop()
	}()

	return nil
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

func (s *Scheduler) fireJob(id string) {
	s.mu.RLock()
	entry, ok := s.jobs[id]
	s.mu.RUnlock()

	if !ok {
		return
	}

	j := entry.job
	now := s.now()

	s.log.Info("firing scheduled job", zap.String("job", j.Name), zap.String("agent", j.AgentID))

	if s.bus == nil {
		s.log.Warn("scheduled job has no bus to fire on", zap.String("job", j.Name))
	} else if err := s.bus.Publish(bus.NewEvent(bus.EventScheduledJob, j.AgentID, map[string]any{
		"job_id":   j.ID,
		"job_name": j.Name,
		"agent_id": j.AgentID,
		"payload":  j.Payload,
	})); err != nil {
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

	if s.store != nil {
		if err := s.store.UpdateJobRun(id, now, nextRun); err != nil {
			s.log.Warn("could not persist a job's last run; a restart may re-run it",
				zap.String("job", j.Name), zap.Error(err))
		}
	}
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
