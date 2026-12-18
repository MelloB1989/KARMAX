package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/voice"
	"go.uber.org/zap"
)

// Meeting notes survive a daemon restart.
//
// The meet server (an external meet helper) runs on its own and stays in the
// meeting while the daemon restarts; its voice websocket reconnects as a new
// conversation. So the end of a conversation is not the end of the meeting:
//
//   - When a conversation ends while the meet server still reports that same
//     meeting active (a restart, a dropped socket), no notes are written: the
//     meeting is not over, and notes written now would cover half of it and
//     block the full set (one set per meeting, notes-sent.json).
//   - meetNotesSweep, at start and every few minutes, finds meetings that
//     ended without their notes being sent — the daemon was down or
//     restarting when they ended, or was killed while writing them — and
//     writes and sends them, once.
//
// notes-started.json is written when the notes are begun and notes-sent.json
// once they are emailed. A meeting with notes begun but not sent, or not
// begun at all, is unfinished. Meetings from before notes-started.json
// existed, with a summary.md and neither marker, are left alone.

const (
	notesStartedFile = "notes-started.json"
	notesSentFile    = "notes-sent.json"
	// meetRecoverWindow is how old a meeting may be and still get its notes.
	meetRecoverWindow = 12 * time.Hour
	// meetQuietFor is how long a transcript must be untouched before its
	// meeting counts as over when the meet server cannot be asked.
	meetQuietFor = 5 * time.Minute
)

// meetStatus is the part of the meet server's /meet/status this reads.
type meetStatus struct {
	Active bool   `json:"active"`
	ID     string `json:"id"`
}

// meetLiveMeeting is the id of the meeting the meet server is in now, ""
// when it is in none; ok is false when it could not be asked.
func meetLiveMeeting(ctx context.Context, api string) (id string, ok bool) {
	if strings.TrimSpace(api) == "" {
		return "", false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(api, "/")+"/meet/status", nil)
	if err != nil {
		return "", false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	var s meetStatus
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&s) != nil {
		return "", false
	}
	if !s.Active {
		return "", true
	}
	return s.ID, true
}

// meetingStillOn says whether the meeting in dir is the one the meet server
// is still in.
func meetingStillOn(ctx context.Context, api, dir string) bool {
	id, ok := meetLiveMeeting(ctx, api)
	return ok && id != "" && id == filepath.Base(dir)
}

// unfinishedMeeting says whether a meeting directory still owes its notes.
func unfinishedMeeting(dir string, now time.Time) bool {
	has := func(name string) bool { _, err := os.Stat(filepath.Join(dir, name)); return err == nil }
	if has(notesSentFile) || !has("transcript.md") {
		return false
	}
	if has("summary.md") && !has(notesStartedFile) {
		return false // notes from before the markers existed: already handled
	}
	st, err := os.Stat(filepath.Join(dir, "transcript.md"))
	if err != nil || now.Sub(st.ModTime()) > meetRecoverWindow {
		return false
	}
	if raw, err := os.ReadFile(filepath.Join(dir, "transcript.md")); err != nil || humanLines(string(raw)) < 2 {
		return false // too little was said for notes (meetingNotes skips it too)
	}
	if notesAttempts(dir) >= meetMaxAttempts {
		return false
	}
	// Begun recently: still being written, or just tried.
	if st, err := os.Stat(filepath.Join(dir, notesStartedFile)); err == nil && now.Sub(st.ModTime()) < meetRetryAfter {
		return false
	}
	return true
}

const (
	// meetMaxAttempts bounds how often the sweep tries one meeting's notes.
	meetMaxAttempts = 3
	// meetRetryAfter is how long notes that were begun get before the sweep
	// counts them as cut off.
	meetRetryAfter    = 30 * time.Minute
	notesAttemptsFile = "notes-attempts"
)

// notesAttempts is how many times the sweep has tried a meeting's notes.
func notesAttempts(dir string) int {
	b, err := os.ReadFile(filepath.Join(dir, notesAttemptsFile))
	if err != nil {
		return 0
	}
	return len(strings.TrimSpace(string(b)))
}

// meetNotesSweep finishes the notes of meetings that ended unfinished.
type meetNotesSweep struct {
	dir string
	api string
	// finish writes and sends one meeting's notes (meetingSummary).
	finish func(info *meetingInfo)
	live   func(ctx context.Context, api string) (string, bool)
	now    func() time.Time
	log    *zap.Logger

	mu      sync.Mutex
	running map[string]bool
}

// tick finishes every unfinished meeting that is over, oldest first, and
// returns the ones it finished.
func (s *meetNotesSweep) tick(ctx context.Context) []string {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil
	}
	now := s.now()
	liveID, asked := s.live(ctx, s.api)
	var due []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		d := filepath.Join(s.dir, e.Name())
		if !unfinishedMeeting(d, now) {
			continue
		}
		if asked && liveID == e.Name() {
			continue // still going
		}
		if !asked {
			// The meet server cannot be asked: over once its transcript is quiet.
			if st, err := os.Stat(filepath.Join(d, "transcript.md")); err != nil || now.Sub(st.ModTime()) < meetQuietFor {
				continue
			}
		}
		due = append(due, d)
	}
	sort.Strings(due)
	var done []string
	for _, d := range due {
		s.mu.Lock()
		if s.running == nil {
			s.running = map[string]bool{}
		}
		busy := s.running[d]
		s.running[d] = true
		s.mu.Unlock()
		if busy {
			continue
		}
		title := ""
		var meta meetingMeta
		if b, err := os.ReadFile(filepath.Join(d, "meta.json")); err == nil && json.Unmarshal(b, &meta) == nil {
			title = meta.Title
		}
		s.log.Info("meet: finishing the notes of a meeting that ended while they were not sent (daemon restart)",
			zap.String("dir", d))
		if f, err := os.OpenFile(filepath.Join(d, notesAttemptsFile), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, _ = f.WriteString("x")
			f.Close()
		}
		s.finish(&meetingInfo{api: s.api, callID: filepath.Base(d), title: title, dir: d})
		s.mu.Lock()
		delete(s.running, d)
		s.mu.Unlock()
		done = append(done, filepath.Base(d))
	}
	return done
}

// startMeetNotesSweep runs the sweep two minutes after start (once the meet
// server's reconnect has settled) and every five minutes after.
func (rt *KarmaxRuntime) startMeetNotesSweep(ctx context.Context, a *agent.Agent) {
	p, ok := meetingProviders(rt.cfg)["gmeet"]
	if !ok || a == nil {
		return
	}
	s := &meetNotesSweep{dir: meetingsDir(rt.cfg), api: meetAPIOf(p), live: meetLiveMeeting, now: time.Now, log: rt.log,
		finish: func(info *meetingInfo) { rt.meetingSummary(a, info, voice.Call{CallID: info.callID}) }}
	go func() {
		t := time.NewTimer(2 * time.Minute)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.tick(ctx)
				t.Reset(5 * time.Minute)
			}
		}
	}()
}

// busyReport is what a restart now would interrupt (GET /api/busy): turns
// running, harness sessions mid-turn, a meeting in progress, and the
// background delegations (which survive a restart, so they do not make it
// busy). busy is true when any of the first three is.
func (rt *KarmaxRuntime) busyReport() map[string]any {
	turns := 0
	if rt.agents != nil {
		turns = rt.agents.Inflight()
	}
	harnessBusy := 0
	if rt.harness != nil {
		for _, k := range rt.harness.Live() {
			if rt.harness.Busy(k) {
				harnessBusy++
			}
		}
	}
	meeting := ""
	if p, ok := meetingProviders(rt.cfg)["gmeet"]; ok {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		meeting, _ = meetLiveMeeting(ctx, meetAPIOf(p))
		cancel()
	}
	delegations := 0
	if rt.store != nil {
		if rows, err := rt.store.ListTasks(store.TaskDelegated, 100); err == nil {
			delegations = len(rows)
		}
	}
	return map[string]any{
		"busy":         turns > 0 || harnessBusy > 0 || meeting != "",
		"turns":        turns,
		"harness_busy": harnessBusy,
		// Conversation sessions running: each holds a conversation's context,
		// and comes back by resuming after a restart.
		"conversations": rt.harnessConversations.count(),
		"meeting":       meeting,
		"delegations":   delegations,
		"stopping":      rt.stopping.Load(),
	}
}
