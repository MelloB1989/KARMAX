package agent

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// The outbound record is kept to the second. What a turn sent in the second it
// began is its own; what the turn before sent in that second is not.

// brainFunc is a brain that is one function.
type brainFunc struct {
	fakeBrain
	f func(prompt string) (string, []karmahelper.ToolCallRecord, error)
}

func (b *brainFunc) ProcessMessageWithheld(_ context.Context, prompt string, _ []tools.Tool, _ map[string]bool) (string, []karmahelper.ToolCallRecord, error) {
	return b.f(prompt)
}

func TestAFailedTurnTellsWhatItSentInItsFirstSecondAndNotWhatTheLastOneSent(t *testing.T) {
	t.Setenv("KARMAX_COALESCE", "") // off: a turn that did nothing fails alone on the per-message path; with lanes it waits for the model
	a, ask, sent := answering(t, echoOf)
	var mu sync.Mutex
	var told []string
	a.SetStatusSend(func(_, _, s string) error { mu.Lock(); defer mu.Unlock(); told = append(told, s); return nil })
	notices := func(n int) []string {
		t.Helper()
		eventually(t, "a notice", func() bool { mu.Lock(); defer mu.Unlock(); return len(told) >= n })
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), told...)
	}
	a.SetHarnessBrain(&brainFunc{f: func(prompt string) (string, []karmahelper.ToolCallRecord, error) {
		switch {
		case strings.Contains(prompt, "alpha"):
			_ = a.commsSend("wa", "client-1", "the first invoice")
			return "alpha is done", nil, nil
		case strings.Contains(prompt, "bravo"):
			return "", nil, errors.New("no answer from the model")
		}
		_ = a.commsSend("wa", "client-2", "the second invoice")
		return "", nil, errors.New("no answer from the model")
	}})
	aNewSecond()
	ask("op-1", "alpha")
	eventuallySent(t, sent, "client-1: the first invoice", "op-1: alpha is done")
	ask("op-1", "bravo")
	if got := notices(1)[0]; !strings.Contains(got, "Nothing was done yet") || strings.Contains(got, "first invoice") {
		t.Errorf("a turn that did nothing says: %s", got)
	}
	aNewSecond()
	ask("op-1", "charlie")
	if got := notices(2)[1]; !strings.Contains(got, "second invoice") || strings.Contains(got, "Nothing was done") {
		t.Errorf("a turn that sent something says: %s", got)
	}
}

// The policy's report of what was sent as the operator, in the same second.
func TestAReportNamesWhatWasSentInItsFirstSecondOnce(t *testing.T) {
	a := replyTestAgent(t)
	since := time.Now().Truncate(time.Second)
	saveOutbound(t, a, "client-1", "from the turn before")
	older := a.sentInSecond(since)
	saveOutbound(t, a, "client-2", "from this one")
	got, _ := a.sentSince(since, older)
	if len(got) != 1 || !strings.Contains(got[0], "from this one") {
		t.Fatalf("reported %q", got)
	}
	if again, _ := a.sentSince(since, older); len(again) != 0 {
		t.Fatalf("reported again: %q", again)
	}
}
