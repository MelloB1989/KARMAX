package runtime

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/policy/attention"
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

	m.handle(builtin.MirrorEvent{Kind: builtin.MirrorNotification, Title: "Disk 90% full on pc2", Body: "the data volume", Source: "app.notification:alert", Urgent: true})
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
	m.handle(builtin.MirrorEvent{Kind: builtin.MirrorNotification, Title: "Disk 90% full on pc2", Source: "app.notification:alert", Urgent: true})
	if got := sink.all(); len(got) != 1 || !strings.Contains(got[0], "Disk 90% full") {
		t.Fatalf("an urgent notice by day: %q", got)
	}
	// The same notice again in the hour is the same item.
	m.handle(builtin.MirrorEvent{Kind: builtin.MirrorNotification, Title: "Disk 90% full on pc2", Source: "app.notification:alert", Urgent: true})
	if got := sink.all(); len(got) != 1 {
		t.Errorf("the same notice paged twice: %q", got)
	}
}
