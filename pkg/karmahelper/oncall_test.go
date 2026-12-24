package karmahelper

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestEveryCallReportsHowItEnded(t *testing.T) {
	var heard []string
	OnCall(func(provider string, err error) { heard = append(heard, fmt.Sprint(provider, " ", err != nil)) })
	defer OnCall(nil)
	f := newClaudeFake(t)
	cfg := f.cfg()
	cfg.MaxRetries = 0
	if _, err := AskDirect(context.Background(), cfg, "hi"); err == nil { // nothing scripted: 400
		t.Fatal("answered")
	}
	f.replies = append(f.replies, says("Yes."), says("Yes."))
	if _, err := AskDirect(context.Background(), cfg, "hi"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := NewSession(cfg, nil).Chat(context.Background(), "hi"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(heard, ", "); got != "anthropic true, anthropic false, anthropic false" {
		t.Errorf("heard %s", got)
	}
	// One the caller gave up says nothing of the provider.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = AskDirect(ctx, cfg, "hi")
	if len(heard) != 3 {
		t.Errorf("heard %q", heard)
	}
}
