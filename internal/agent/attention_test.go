package agent

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/policy/attention"
	"github.com/MelloB1989/karmax/internal/sources"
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
	report := a.turnReport(accountEvent(true), since, "Asked Dana for an ETA.", nil)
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

// Outside quiet hours it pages as before. The page is recorded once the
// report carrying it is sent, and a late follow-up to it still reaches the
// operator.
func TestAnUrgentTurnByDayPagesAndIsRecordedWhenSent(t *testing.T) {
	a, s := attentionAgent(t, policy.New(policy.Config{Quiet: &policy.QuietHours{Off: true}}))
	var got []string
	a.SetOperatorReport(func(text string) error { got = append(got, text); return nil })
	evt := accountEvent(true)
	a.deliverTurnReport(evt, time.Now(), "Looked at it.", nil)
	if len(got) != 1 || !strings.Contains(got[0], "Urgent") {
		t.Fatalf("an urgent event by day did not page: %q", got)
	}
	if open, _ := s.OpenAttentionPages(time.Now().Add(-time.Hour)); len(open) != 1 {
		t.Errorf("the page was not recorded: %+v", open)
	}
	if late := a.reportFor(evt, time.Now(), "Finished: Dana replied.", lateHeader, nil); !strings.Contains(late, "Finished late") {
		t.Errorf("a follow-up to a page was dropped:\n%s", late)
	}
}

// A report that could not be sent is not a page: nothing is recorded to learn
// from, and the event is held for the next digest.
func TestAReportThatFailedIsHeldNotRecorded(t *testing.T) {
	a, s := attentionAgent(t, policy.New(policy.Config{Quiet: &policy.QuietHours{Off: true}}))
	a.SetOperatorReport(func(string) error { return errors.New("whatsapp is down") })
	a.deliverTurnReport(accountEvent(true), time.Now(), "Looked at it.", nil)
	if open, _ := s.OpenAttentionPages(time.Time{}); len(open) != 0 {
		t.Errorf("a page that never went was recorded: %+v", open)
	}
	if held, _ := s.HeldAttentionItems(); len(held) != 1 {
		t.Errorf("the event was not held for the digest: %+v", held)
	}
}

// What was done is in the held line, whether or not it was answered.
func TestAHeldTurnKeepsWhatWasDone(t *testing.T) {
	a, s := attentionAgent(t, quietNow())
	a.turnReport(accountEvent(true), time.Now(), "Asked Dana for an ETA; she says Friday.", nil)
	held, _ := s.HeldAttentionItems()
	if len(held) != 1 || !strings.Contains(held[0].Title, "she says Friday") {
		t.Errorf("the held line lost what was done: %+v", held)
	}
}

// An alarm in ALARM pages during quiet hours, through the turn's report.
func TestAnAlarmFiringPagesInQuietHours(t *testing.T) {
	a, _ := attentionAgent(t, quietNow())
	alarm := sources.Event{Source: "aws", Account: "prod", Type: "alarm.ALARM", Title: "AWS alarm api-5xx is ALARM in prod",
		At: time.Now(), Urgent: true, Critical: true, Data: map[string]any{"alarm": "api-5xx"}}.BusEvent("nexus")
	if report := a.turnReport(alarm, time.Now(), "Checked the API; restarting the pods.", nil); !strings.Contains(report, "api-5xx") {
		t.Errorf("a firing alarm did not page in quiet hours:\n%s", report)
	}
}

// A turn retried after a crash finds its event routed to page but never
// confirmed: its report pages, and confirms it, so the event is not also a
// digest line ten minutes later.
func TestARetriedTurnConfirmsItsPage(t *testing.T) {
	p := policy.New(policy.Config{Quiet: &policy.QuietHours{Off: true}})
	a, s := attentionAgent(t, p)
	evt := accountEvent(true)
	// The first attempt routed it and died before sending.
	a.turnReport(evt, time.Now(), "Looking.", nil)
	var got []string
	a.SetOperatorReport(func(text string) error { got = append(got, text); return nil })
	a.deliverTurnReport(evt, time.Now(), "Looked at it; Dana has it.", nil)
	if len(got) != 1 || !strings.Contains(got[0], "Urgent") {
		t.Fatalf("the retried turn did not page: %q", got)
	}
	item, ok, _ := s.GetAttentionItem("event:" + evt.ID)
	if !ok || item.Status != store.AttentionPaged {
		t.Errorf("the retried page is %q, want confirmed", item.Status)
	}
}
