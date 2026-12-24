package runtime

import (
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func TestTheOperatorIsToldOfANewPhone(t *testing.T) {
	c := newChat(t)
	said := make(chan string, 2)
	rt := &KarmaxRuntime{store: c.db, log: zap.NewNop(), loopDefaultAgent: "main", reportOperator: func(text string) error { said <- text; return nil }}
	rt.tellPaired(store.Device{ID: "0123456789ab", Name: "made-up phone", CreatedAt: time.Now()})
	select {
	case text := <-said:
		if !strings.Contains(text, `"made-up phone"`) || !strings.Contains(text, "karmax device revoke 01234567") {
			t.Error(text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("nobody told the operator")
	}
	rt.reportOperator = nil // no chat is known: the app still has it
	rt.tellPaired(store.Device{ID: "ba9876543210", Name: "second phone", CreatedAt: time.Now()})
	got, err := c.db.ListNotifications(10)
	if err != nil || len(got) != 2 {
		t.Errorf("%d notifications in the app, want 2 (%v)", len(got), err)
	}
}
