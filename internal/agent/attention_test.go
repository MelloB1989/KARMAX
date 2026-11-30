package agent

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/policy/attention"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// quietNow is a policy whose quiet hours are now.
func quietNow() policy.Policy {
	now := time.Now().UTC()
	return policy.New(policy.Config{Timezone: "UTC", Quiet: &policy.QuietHours{
		From: now.Add(-time.Hour).Format("15:04"), To: now.Add(time.Hour).Format("15:04")}})
}

func attentionAgent(t *testing.T, p policy.Policy) (*Agent, *store.Store) {
	t.Helper()
	a := policyAgent(t, p)
	s, err := store.New(filepath.Join(t.TempDir(), "attention.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	a.SetAttention(attention.New(s, p, nil, zap.NewNop()))
	return a, s
}

// In quiet hours an urgent event's turn is held for their end, while what was
// sent as the operator is still reported at once.
func TestAnUrgentTurnInQuietHoursIsHeldButSendsAreReported(t *testing.T) {
	a, s := attentionAgent(t, quietNow())
	since := time.Now().Add(-time.Minute)
	outbound(t, a, "q1", "Dana Example", "", "Looking at it now")
	report := a.turnReport(accountEvent(true), since, "Asked Dana for an ETA.")
	if strings.Contains(report, "Urgent") {
		t.Errorf("an urgent event paged during quiet hours:\n%s", report)
	}
	if !strings.Contains(report, "Sent as you") {
		t.Errorf("what was sent as the operator was not reported at once:\n%s", report)
	}
	held, _ := s.HeldAttentionItems()
	if len(held) != 1 || held[0].NeedsYou {
		t.Fatalf("held %+v, want the event, handled (it was answered)", held)
	}
}

// Outside quiet hours it pages as before; the page is recorded, and a late
// follow-up to it still reaches the operator.
func TestAnUrgentTurnByDayPagesAndIsRecorded(t *testing.T) {
	a, s := attentionAgent(t, policy.New(policy.Config{Quiet: &policy.QuietHours{Off: true}}))
	evt := accountEvent(true)
	if report := a.turnReport(evt, time.Now(), "Looked at it."); !strings.Contains(report, "Urgent") {
		t.Fatalf("an urgent event by day did not page:\n%s", report)
	}
	if open, _ := s.OpenAttentionPages(time.Now().Add(-time.Hour)); len(open) != 1 {
		t.Errorf("the page was not recorded: %+v", open)
	}
	if late := a.reportFor(evt, time.Now(), "Finished: Dana replied.", lateHeader); !strings.Contains(late, "Finished late") {
		t.Errorf("a follow-up to a page was dropped:\n%s", late)
	}
}
