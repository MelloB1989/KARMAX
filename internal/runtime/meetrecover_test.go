package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func meetingFixture(t *testing.T, root, id string, age time.Duration, files ...string) string {
	t.Helper()
	d := filepath.Join(root, id)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	tr := filepath.Join(d, "transcript.md")
	_ = os.WriteFile(tr, []byte("# Meeting\n12:00 Omar: pods first\n12:01 Lena: agreed, Friday\nIra (AI): noted\n"), 0o600)
	for _, f := range files {
		_ = os.WriteFile(filepath.Join(d, f), []byte("x"), 0o600)
	}
	at := time.Now().Add(-age)
	_ = os.Chtimes(tr, at, at)
	for _, f := range files {
		_ = os.Chtimes(filepath.Join(d, f), at, at)
	}
	return d
}

// After a restart, a meeting that ended while its notes were not sent gets
// them, once; one still going, one already sent, one from before the markers
// and one where too little was said do not.
func TestTheSweepFinishesOnlyMeetingsThatEndedWithoutTheirNotes(t *testing.T) {
	root := t.TempDir()
	meetingFixture(t, root, "2026-12-13_1400_ended", 10*time.Minute)
	meetingFixture(t, root, "2026-12-13_1405_cutoff", 40*time.Minute, notesStartedFile, "summary.md")
	meetingFixture(t, root, "2026-12-13_1500_live", time.Minute)
	meetingFixture(t, root, "2026-12-13_1300_sent", time.Hour, notesStartedFile, notesSentFile)
	meetingFixture(t, root, "2026-12-13_1200_legacy", time.Hour, "summary.md")
	meetingFixture(t, root, "2026-12-11_1200_old", 48*time.Hour)
	quiet := meetingFixture(t, root, "2026-12-13_1100_quiet", time.Hour)
	_ = os.WriteFile(filepath.Join(quiet, "transcript.md"), []byte("Ada (AI): hello?\n"), 0o600)
	_ = os.Chtimes(filepath.Join(quiet, "transcript.md"), time.Now().Add(-time.Hour), time.Now().Add(-time.Hour))

	var finished []string
	s := &meetNotesSweep{dir: root, api: "http://meet", now: time.Now, log: zap.NewNop(),
		live:   func(context.Context, string) (string, bool) { return "2026-12-13_1500_live", true },
		finish: func(info *meetingInfo) { finished = append(finished, info.callID) }}
	s.tick(context.Background())
	if len(finished) != 2 || finished[0] != "2026-12-13_1400_ended" || finished[1] != "2026-12-13_1405_cutoff" {
		t.Fatalf("finished %v", finished)
	}

	// The live one ends; the next sweep finishes it, and does not try the
	// others again while their notes are fresh.
	finished = nil
	_ = os.WriteFile(filepath.Join(root, "2026-12-13_1400_ended", notesStartedFile), []byte("x"), 0o600)
	_ = os.WriteFile(filepath.Join(root, "2026-12-13_1405_cutoff", notesSentFile), []byte("x"), 0o600)
	s.live = func(context.Context, string) (string, bool) { return "", true }
	s.tick(context.Background())
	if len(finished) != 1 || finished[0] != "2026-12-13_1500_live" {
		t.Fatalf("second sweep finished %v", finished)
	}
}

// With the meet server unreachable, a meeting counts as over once its
// transcript has been quiet for a while.
func TestWithoutTheMeetServerAQuietTranscriptMeansTheMeetingIsOver(t *testing.T) {
	root := t.TempDir()
	meetingFixture(t, root, "a_recent", time.Minute)
	meetingFixture(t, root, "b_quiet", 10*time.Minute)
	var finished []string
	s := &meetNotesSweep{dir: root, now: time.Now, log: zap.NewNop(),
		live:   func(context.Context, string) (string, bool) { return "", false },
		finish: func(info *meetingInfo) { finished = append(finished, info.callID) }}
	s.tick(context.Background())
	if len(finished) != 1 || finished[0] != "b_quiet" {
		t.Errorf("finished %v", finished)
	}
}

// A meeting whose notes keep failing is tried a bounded number of times.
func TestTheSweepGivesUpAfterThreeAttempts(t *testing.T) {
	root := t.TempDir()
	d := meetingFixture(t, root, "m", 10*time.Minute)
	_ = os.WriteFile(filepath.Join(d, notesAttemptsFile), []byte("xxx"), 0o600)
	if unfinishedMeeting(d, time.Now()) {
		t.Error("a meeting tried three times is still swept")
	}
}

// A turn this process opened for an event that arrived while it was starting
// is running, not left over from the last process: resuming the interrupted
// turns at boot must not run it a second time.
func TestBootResumesOnlyTurnsFromBeforeThisProcess(t *testing.T) {
	s := testStore(t)
	started := time.Now()
	rt := &KarmaxRuntime{store: s, startedAt: started, log: zap.NewNop()}
	if _, err := s.StartAgentTurn(store.AgentTurn{ID: "new", AgentID: "nexus", EventID: "ev-new", EventKind: "comms.message",
		EventJSON: "{}", Attempt: 1, StartedAt: started.Add(time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // the turn is older than now, newer than this process
	rt.resumeInterruptedTurns()
	turns, err := s.ReapStaleTurns(started.Add(time.Hour), 3)
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 || turns[0].EventID != "ev-new" || turns[0].Attempt != 1 {
		t.Errorf("the boot-time turn was reaped at boot: %+v", turns)
	}
}
