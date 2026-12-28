package comms

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// A call is written down like a message: not placed twice for the same words,
// placed again when it surely did not ring or when it is asked for again, and
// never taken for a message with the same words.
func TestACallGoesThroughTheLedger(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m := NewManager(nil, db, zap.NewNop())
	was := defaultManager.Swap(m)
	t.Cleanup(func() { defaultManager.Store(was) })

	rang := 0
	var answer error
	call := func(ctx context.Context) error {
		return Door(ctx, Exit{Way: WayCall, Service: "voice:test", Target: "15550100001", Text: "ask about Friday"},
			func(context.Context) error { rang++; return answer })
	}
	ctx := WithTurn(context.Background(), "turn-1")

	answer = NotSent(errors.New("no such number"))
	if err := call(ctx); !DidNotSend(err) || len(m.SendsOfTurn("turn-1")) != 0 {
		t.Fatalf("a call that was refused: %v, ledger %+v", err, m.SendsOfTurn("turn-1"))
	}
	answer = nil
	if err := call(ctx); err != nil || rang != 2 {
		t.Fatalf("placed again after a refusal: %v, rang %d", err, rang)
	}
	if got := m.SendsOfTurn("turn-1"); len(got) != 1 || got[0].State != SendSent || got[0].Service != "voice:test" {
		t.Errorf("the ledger has %+v", got)
	}
	if err := call(ctx); !errors.Is(err, ErrDuplicateSend) || rang != 2 {
		t.Errorf("the same call again: %v, rang %d", err, rang)
	}
	if err := call(WithRepeat(ctx)); err != nil || rang != 3 {
		t.Errorf("asked for again: %v, rang %d", err, rang)
	}
	if err := Guarded(ctx, Outgoing{Service: "voice:test", Target: "15550100001", Text: "ask about Friday"},
		func(context.Context) error { return nil }); err != nil {
		t.Errorf("a message with the same words: %v", err)
	}
	answer = errors.New("the line went quiet")
	if err := Door(ctx, Exit{Way: WayCall, Service: "voice:test", Target: "15550100002", Text: "hello"}, func(context.Context) error { return answer }); err == nil || DidNotSend(err) {
		t.Errorf("a call nobody can be sure of: %v", err)
	}
}

// The same call through another line is the double too. A line that surely did
// not ring leaves the other one free, and one asked for again rings.
func TestACallIsTheSameThroughAnotherLine(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m := NewManager(nil, db, zap.NewNop())
	was := defaultManager.Swap(m)
	t.Cleanup(func() { defaultManager.Store(was) })

	rang := ""
	call := func(ctx context.Context, line, to string, answer error) error {
		return Door(ctx, Exit{Way: WayCall, Service: "voice:" + line, Target: to, Text: "ask about Friday"},
			func(context.Context) error { rang += line + " "; return answer })
	}
	ctx := WithTurn(context.Background(), "turn-1")
	if err := call(ctx, "one", "15550100001", NotSent(errors.New("no such number"))); !DidNotSend(err) {
		t.Fatal(err)
	}
	if err := call(ctx, "two", "15550100001", nil); err != nil {
		t.Fatalf("the other line, after one that did not ring: %v", err)
	}
	err = call(ctx, "one", "15550100001", nil)
	if !errors.Is(err, ErrDuplicateSend) || !strings.Contains(err.Error(), "if nobody picked up") || !strings.Contains(err.Error(), "repeat: true") {
		t.Errorf("the double through the other line: %v", err)
	}
	if err := call(WithRepeat(ctx), "one", "15550100001", nil); err != nil {
		t.Errorf("asked for again: %v", err)
	}
	if err := call(ctx, "one", "15550100002", nil); err != nil {
		t.Errorf("somebody else: %v", err)
	}
	if rang != "one two one one " {
		t.Errorf("rang: %s", rang)
	}
	// The ledger still names the line that rang.
	for _, r := range m.SendsOfTurn("turn-1") {
		if r.Service != "voice:one" {
			t.Errorf("the ledger has %+v", r)
		}
	}
}
