package comms

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type keptSends struct {
	got  []string
	fail error
}

func (k *keptSends) SendStarts(service, account, producer, text string, _ time.Time) (string, error) {
	k.got = append(k.got, "starts "+service+" "+account+" "+text)
	return "1", k.fail
}

func (k *keptSends) SendEnds(id, message string, sent bool) error {
	k.got = append(k.got, map[bool]string{true: "sent ", false: "not sent "}[sent]+message)
	return nil
}

func TestAGuardedSendIsWrittenDownAroundTheCall(t *testing.T) {
	t.Cleanup(func() { sendLog.Store(nil) })
	for name, c := range map[string]struct {
		err  error
		want string
	}{
		"sent":    {nil, "sent m1"},
		"unknown": {errors.New("connection reset"), "sent m1"},
		"refused": {NotSent(errors.New("no such chat")), "not sent m1"},
	} {
		k := &keptSends{}
		KeepSends(k)
		err := Guarded(context.Background(), Outgoing{Service: "gchat", Account: "a@example.com", Target: "spaces/" + name, Text: "hi"}, func(ctx context.Context) error {
			k.got = append(k.got, "call")
			SentMessage(ctx, "m1")
			return c.err
		})
		if want := []string{"starts gchat a@example.com hi", "call", c.want}; !errors.Is(err, c.err) || !reflect.DeepEqual(k.got, want) {
			t.Errorf("%s: %v %q", name, err, k.got)
		}
	}
	KeepSends(&keptSends{fail: errors.New("disk full")})
	err := Guarded(context.Background(), Outgoing{Service: "gchat", Target: "spaces/x", Text: "hi"}, func(context.Context) error {
		t.Error("sent without a record")
		return nil
	})
	if !DidNotSend(err) {
		t.Errorf("%v", err)
	}
}
