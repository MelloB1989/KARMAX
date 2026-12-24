package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"go.uber.org/zap"
)

func stopped() error { return &comms.StoppedError{Cause: errors.New("context deadline exceeded")} }

// A reply stopped before it was handed over (it waited too long for the chat's
// turn) is tried once more.
func TestAReplyStoppedBeforeItWasSentIsTriedOnceMore(t *testing.T) {
	a := &Agent{log: zap.NewNop()}
	calls := 0
	a.commsSend = func(_, _, _ string) error {
		calls++
		if calls == 1 {
			return stopped()
		}
		return nil
	}
	var reports []string
	a.SetOperatorReport(func(s string) error { reports = append(reports, s); return nil })

	a.deliverFallbackReply(context.Background(), "wa", "15550100002@s.whatsapp.net", "on it")
	if calls != 2 || len(reports) != 0 {
		t.Errorf("sends = %d, reports = %d; want a retry that succeeds and no report", calls, len(reports))
	}
}

// If that is stopped too, the operator is told: it is never dropped silently.
func TestAReplyStoppedTwiceIsReportedToTheOperatorNotDropped(t *testing.T) {
	a := &Agent{log: zap.NewNop()}
	calls := 0
	a.commsSend = func(_, _, _ string) error { calls++; return stopped() }
	var reports []string
	a.SetOperatorReport(func(s string) error { reports = append(reports, s); return nil })

	a.deliverFallbackReply(context.Background(), "wa", "15550100002@s.whatsapp.net", "the invoice went out")
	if calls != 2 {
		t.Errorf("sends = %d, want 2 (one retry only)", calls)
	}
	if len(reports) != 1 || !strings.Contains(reports[0], "did not manage to send") || !strings.Contains(reports[0], "the invoice went out") {
		t.Errorf("reports = %q, want the operator told it was not sent, with the reply", reports)
	}
}

func TestAnOrdinaryReplyFailureIsNotRetriedOrReported(t *testing.T) {
	a := &Agent{log: zap.NewNop()}
	calls := 0
	a.commsSend = func(_, _, _ string) error { calls++; return errors.New("bridge down") }
	var reports []string
	a.SetOperatorReport(func(s string) error { reports = append(reports, s); return nil })
	a.deliverFallbackReply(context.Background(), "wa", "15550100002@s.whatsapp.net", "hi")
	if calls != 1 || len(reports) != 0 {
		t.Errorf("sends = %d, reports = %d; other failures keep their behaviour", calls, len(reports))
	}
}
