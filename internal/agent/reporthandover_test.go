package agent

import (
	"errors"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// A turn lets the next one have the session before it reports. What the next one sends meanwhile is the next one's: the first does
// not report it as its own, and the next, when it fails, says that it was sent
// rather than that nothing was done.
func TestATurnDoesNotReportWhatTheNextOneSent(t *testing.T) {
	var h heard
	var once sync.Once
	released, quoted := make(chan struct{}), make(chan struct{})
	r := laneAgent(t, "1ns", func(a *Agent) {
		h.listen(a)
		a.log = zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zapcore.EncoderConfig{}), zapcore.AddSync(io.Discard), zap.DebugLevel),
			zap.Hooks(func(e zapcore.Entry) error {
				if e.Message == "LLM response received" { // the first turn has let the session go, and has yet to report
					once.Do(func() { close(released); <-quoted })
				}
				return nil
			}))
	})
	r.a.SetHarnessBrain(NewHarnessBrain(r.session, "k", "agent", &brainFunc{f: func(string) (string, []karmahelper.ToolCallRecord, error) {
		_ = r.a.commsSend("wa", "a-client", "the quote you asked for")
		return "", nil, errors.New("all models failed")
	}}))
	r.failOn("operator question")
	r.session.mu.Lock()
	r.session.during = func(p string) {
		if !strings.Contains(p, "operator question") {
			_ = r.a.commsSend("wa", "a-supplier", "the order is in")
		}
	}
	r.session.mu.Unlock()
	r.send(posted("elsewhere", "an order"))
	<-released
	asked := says(operatorChat, "operator question about the roof")
	r.send(asked)
	eventually(t, "the next one has sent", func() bool { return len(r.ledger("a-client")) == 1 })
	close(quoted)
	eventually(t, "it is closed", func() bool { return r.statuses([]bus.Event{asked})[store.TurnFailed] == 1 })
	r.waitIdle()

	var reports, notices []string
	for _, s := range h.all() {
		if strings.HasPrefix(s, "Sent as you:") {
			reports = append(reports, s)
		} else {
			notices = append(notices, s)
		}
	}
	if len(reports) != 1 || !strings.Contains(reports[0], "the order is in") || strings.Contains(reports[0], "the quote") {
		t.Errorf("the first turn reports %q, want its own send alone", reports)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "the quote you asked for") || strings.Contains(notices[0], "safe to send it again") {
		t.Errorf("the failed turn says %q, want what it sent", notices)
	}
}
