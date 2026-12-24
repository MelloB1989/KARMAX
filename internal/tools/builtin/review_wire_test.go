package builtin

import (
	"context"
	"io"
	"net/smtp"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func reviewOnce(t *testing.T) {
	t.Helper()
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	t.Setenv("SMTP_HOST", "smtp.example.test")
	t.Setenv("SMTP_FROM", "operator@example.test")
	s, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	comms.NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop())
}

var reviewMail = map[string]any{"to": "dana@example.com", "subject": "Invoice", "body": "Attached."}

// The mail server took the message and the connection dropped before its
// answer: the agent's retry does not mail it twice.
func TestReviewAnEmailIsNotMailedTwiceWhenTheConnectionDrops(t *testing.T) {
	reviewOnce(t)
	n := 0
	tool := &EmailTool{send: func(string, smtp.Auth, string, []string, []byte) error { n++; return io.EOF }}
	for i := 0; i < 2; i++ {
		if _, err := tool.Execute(context.Background(), reviewMail); err != nil {
			t.Fatal(err)
		}
	}
	if n != 1 {
		t.Errorf("handed to the mail server %d times, want 1", n)
	}
}

// A tool whose refusal says "repeat: true" takes repeat: true.
func TestReviewAToolToldToRepeatCanRepeat(t *testing.T) {
	reviewOnce(t)
	n := 0
	tool := &EmailTool{send: func(string, smtp.Auth, string, []string, []byte) error { n++; return nil }}
	_, _ = tool.Execute(context.Background(), reviewMail)
	res, _ := tool.Execute(context.Background(), reviewMail)
	if !strings.Contains(res.Error, "repeat: true") {
		t.Fatalf("refusal %q", res.Error)
	}
	again := map[string]any{"repeat": true}
	for k, v := range reviewMail {
		again[k] = v
	}
	if res, _ := tool.Execute(context.Background(), again); res.IsError || n != 2 {
		t.Errorf("asked for again as the refusal says: sent %d times, %s", n, res.Error)
	}
	if m := (&CommsSendTool{}).Manifest(); !strings.Contains(string(m.Parameters), `"repeat"`) {
		t.Error("comms.send has no repeat parameter")
	}
}
