package harness

import (
	"context"
	"testing"
)

type onSendKey struct{}

// The turn runs under the context OnSend gives, and the row is there by then.
func TestOnSendHearsOfATurnBeforeItIsWritten(t *testing.T) {
	bin, _ := writeArgRecordingClaude(t)
	st := newMemStore()
	sup := supervisorWith(t, bin, st)
	turns := []int{}
	sup.cfg.OnSend = func(ctx context.Context, key string) context.Context {
		rec, err := st.GetHarnessSession(key)
		if err != nil || rec == nil || rec.HarnessSessionID == "" {
			t.Errorf("no row yet: %+v %v", rec, err)
			return ctx
		}
		turns = append(turns, rec.Turns)
		return context.WithValue(ctx, onSendKey{}, "noted")
	}
	for range 2 {
		heard := ""
		_, err := sup.SendWith(context.Background(), "chat:a", "chat", "hi", Options{OnWrite: func() {
			if ctx := sup.TurnContextOf("chat:a"); ctx != nil {
				heard, _ = ctx.Value(onSendKey{}).(string)
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		if heard != "noted" {
			t.Error("the turn does not run under what OnSend gave")
		}
	}
	if len(turns) != 2 || turns[0] != 0 || turns[1] != 1 {
		t.Errorf("heard of turns %v", turns)
	}
}
