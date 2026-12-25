package store

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
)

// A deleted message that woke a waiting run goes from that run's trigger too.
func TestADeletedAnswerLeavesTheRunItWoke(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ArmWaiter(Waiter{ID: "w", ExecutionID: "e", Loop: "l", Step: "s", EventKind: "comms.message"}); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ResolveWaiter("w", "evt-1", `{"content":"the secret words","chat_id":"c"}`); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := s.ScrubWords(Scrub{Chat: "c", EventIDs: []string{"evt-1"}, Words: []string{"the secret words"}, Since: time.Now()}); err != nil {
		t.Fatal(err)
	}
	row, found, err := s.GetLoopTrigger(LoopTriggerKey("l", ResumeEventID("w")))
	if err != nil || !found || strings.Contains(row.Payload, "secret") {
		t.Errorf("the trigger still says %q (%v, %v)", row.Payload, found, err)
	}
	res, _, err := s.WaiterResult("e", "s")
	if err != nil || strings.Contains(res, "secret") {
		t.Errorf("the wait still says %q (%v)", res, err)
	}
}
