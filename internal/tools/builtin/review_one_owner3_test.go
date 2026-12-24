package builtin

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/tools"
)

// Third independent review of "one matter, one session" (24554542): a file
// the door holds back must come back as not sent. Told it went, the turn
// says so to whoever asked for it.
func TestReview3AFileHeldAtTheDoorIsNotReportedSent(t *testing.T) {
	comms.SetAnswerCheck(func(context.Context, string, string, string) (bool, string, string, error) {
		return false, "the owner", "yes", nil
	})
	t.Cleanup(func() { comms.SetAnswerCheck(nil) })
	inner, ch := &innerSend{}, &fakeSender{}
	tool := RouteWhatsAppSend([]tools.Tool{inner}, ch)[0]
	ctx := comms.AnsweringIn(comms.AnsweringFor(t.Context(), "route", "q1"), "turn:1")
	res, err := tool.Execute(ctx, map[string]any{"to": "15550100002", "media": "/tmp/x.png"})
	if len(inner.calls) != 0 {
		t.Fatal("setup: the file went")
	}
	if err == nil && !res.IsError {
		t.Errorf("the file was held back, and the tool reports success: %+v", res)
	}
}
