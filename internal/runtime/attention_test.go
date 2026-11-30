package runtime

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/policy/attention"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// attentionMirror is a mirror routing through an attention engine whose clock
// the test sets, sending to sink — a fake operator chat.
func attentionMirror(t *testing.T, sink *sendSink, now time.Time) (*operatorMirror, *attention.Engine, *time.Time) {
	t.Helper()
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	p := policy.New(policy.Config{Timezone: "UTC"})
	clock := now
	e := attention.New(s, p, sink.send, zap.NewNop())
	e.SetClock(func() time.Time { return clock })
	m := mirrorWith(sink, jevAnswers(nil, map[string]loopkit.Answer{"floor": {Noul: 1}}), p)
	m.attention = e
	return m, e, &clock
}

// An urgent notice at night waits for the end of quiet hours and arrives in
// the one message sent then; a hard-floor approval does not wait.
func TestAnUrgentNoticeWaitsOutQuietHoursButAnApprovalDoesNot(t *testing.T) {
	night := time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC)
	sink := &sendSink{}
	m, e, clock := attentionMirror(t, sink, night)

	m.handle(builtin.MirrorEvent{Kind: builtin.MirrorNotification, Title: "Disk 90% full on build-host-7", Body: "the data volume", Source: "app.notification:alert", Urgent: true})
	if got := sink.all(); len(got) != 0 {
		t.Fatalf("an urgent notice paged during quiet hours: %q", got)
	}
	m.handle(builtin.MirrorEvent{Kind: builtin.MirrorApproval, Title: "Delete the old backups bucket", ProposalID: "p1", Floor: "deleting data"})
	if got := sink.all(); len(got) != 1 || !strings.HasPrefix(got[0], "Approval needed") {
		t.Fatalf("a hard-floor approval at night: %q", got)
	}

	*clock = time.Date(2026, 11, 30, 8, 31, 0, 0, time.UTC)
	e.Sweep()
	e.Sweep()
	got := sink.all()
	if len(got) != 2 || !strings.Contains(got[1], "Disk 90% full") {
		t.Fatalf("the held notice was not delivered once at the end of quiet hours: %q", got)
	}
}

// By day an urgent notice pages as it always did, and is recorded as a page.
func TestAnUrgentNoticeByDayPages(t *testing.T) {
	sink := &sendSink{}
	m, _, _ := attentionMirror(t, sink, time.Date(2026, 11, 30, 11, 0, 0, 0, time.UTC))
	m.handle(builtin.MirrorEvent{Kind: builtin.MirrorNotification, Title: "Disk 90% full on build-host-7", Source: "app.notification:alert", Urgent: true})
	if got := sink.all(); len(got) != 1 || !strings.Contains(got[0], "Disk 90% full") {
		t.Fatalf("an urgent notice by day: %q", got)
	}
	// The same notice again in the hour is the same item.
	m.handle(builtin.MirrorEvent{Kind: builtin.MirrorNotification, Title: "Disk 90% full on build-host-7", Source: "app.notification:alert", Urgent: true})
	if got := sink.all(); len(got) != 1 {
		t.Errorf("the same notice paged twice: %q", got)
	}
}

// A notice its raiser marked critical reaches the operator at any hour.
func TestACriticalNoticePagesInQuietHours(t *testing.T) {
	sink := &sendSink{}
	m, _, _ := attentionMirror(t, sink, time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC))
	m.handle(builtin.MirrorEvent{Kind: builtin.MirrorNotification, Title: "Production API down", Body: "every request is failing",
		Source: "app.push", Urgent: true, Critical: true})
	if got := sink.all(); len(got) != 1 || !strings.Contains(got[0], "Production API down") {
		t.Fatalf("a critical notice at 03:00: %q", got)
	}
}

// Two notices that share a title but say different things are both
// delivered, each saying what it is.
func TestNoticesSharingATitleAreBothDelivered(t *testing.T) {
	sink := &sendSink{}
	m, e, clock := attentionMirror(t, sink, time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC))
	for _, body := range []string{"the data volume", "the log volume"} {
		m.handle(builtin.MirrorEvent{Kind: builtin.MirrorNotification, Title: "Disk 90% full", Body: body,
			Source: "app.notification:alert", Urgent: true})
	}
	*clock = time.Date(2026, 11, 30, 8, 31, 0, 0, time.UTC)
	e.Sweep()
	got := sink.all()
	if len(got) != 1 || !strings.Contains(got[0], "data volume") || !strings.Contains(got[0], "log volume") {
		t.Errorf("a notice sharing a title was lost: %q", got)
	}
}

// The runtime clears a condition where the event is first seen, before (and
// whatever) the screener decides.
func TestScreeningClearsAConditionWhateverTheVerdict(t *testing.T) {
	sink := &sendSink{}
	_, e, clock := attentionMirror(t, sink, time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC))
	rt := &KarmaxRuntime{attention: e}
	alarm := func(state string, at time.Time) sources.Event {
		return sources.Event{Source: "aws", Account: "prod", Type: "alarm." + state, Key: state + at.String(),
			Title: "AWS alarm api-5xx is " + state + " at " + at.Format("15:04"), At: at, Urgent: state == "ALARM",
			Critical: state == "ALARM", Condition: "aws-alarm/prod/api-5xx", Clears: state == "OK"}
	}
	first := alarm("ALARM", *clock)
	it := attention.ItemFromEvent(first.BusEvent("nexus"))
	it.Body = first.Title
	if _, err := e.Deliver(it); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(2 * time.Minute)
	rt.screenEvent(context.Background(), alarm("OK", *clock).BusEvent("nexus"))
	*clock = clock.Add(15 * time.Minute)
	again := alarm("ALARM", *clock)
	it = attention.ItemFromEvent(again.BusEvent("nexus"))
	it.Body = again.Title
	if route, _ := e.Deliver(it); !route.Page {
		t.Errorf("an OK seen by screening did not clear the alarm: %+v", route)
	}
}
