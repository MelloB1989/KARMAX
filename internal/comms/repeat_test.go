package comms

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A "yes" to one message and a "yes" to another are two sends: the sweep
// finds what was sent by key as well as by words, so the one lost is not
// taken for sent because the other went out.
func TestTheSweepTellsTwoRepliesApart(t *testing.T) {
	a, _, s := twoRuns(t)
	wa := &keyedChecked{fakeChannel: newFakeChannel("wa", "whatsapp"), sent: map[string]bool{"B": true}}
	op := operatorOf(t, a)
	if err := a.Register(wa, "agent"); err != nil {
		t.Fatal(err)
	}
	unknownSend(t, a, Outgoing{Service: "whatsapp", Account: "wa", Target: "C1", Key: "A", Text: "yes"})
	a.SweepUnknown()
	sent := op.sentSnapshot()
	if len(sent) != 1 || !strings.Contains(sent[0].content, "may or may not") {
		t.Fatalf("the reply to A, lost, was not told as unknown: %+v", sent)
	}
	rows, _ := s.KVList(sendsGroup)
	if r := mustRecord(t, rows[0].Value); r.State == SendSent {
		t.Errorf("the reply to A was taken for sent: %+v", r)
	}
}

// A keyed send whose channel can only look up words is not known.
func TestAKeyedSendWithoutAKeyedCheckIsNotKnown(t *testing.T) {
	a, _, s := twoRuns(t)
	wa := &checked{fakeChannel: newFakeChannel("wa", "whatsapp"), has: true}
	op := operatorOf(t, a)
	if err := a.Register(wa, "agent"); err != nil {
		t.Fatal(err)
	}
	unknownSend(t, a, Outgoing{Service: "whatsapp", Account: "wa", Target: "C1", Key: "A", Text: "yes"})
	a.SweepUnknown()
	if len(op.sentSnapshot()) != 1 {
		t.Fatal("not told")
	}
	rows, _ := s.KVList(sendsGroup)
	if r := mustRecord(t, rows[0].Value); r.State == SendSent {
		t.Errorf("taken for sent by its words alone: %+v", r)
	}
}

// keyedChecked can say, by key, what it delivered.
type keyedChecked struct {
	*fakeChannel
	sent map[string]bool
}

func (k *keyedChecked) SentSince(context.Context, string, string, time.Time) (bool, error) {
	return len(k.sent) > 0, nil
}

func (k *keyedChecked) SentSinceKeyed(_ context.Context, _, key, _ string, _ time.Time) (bool, error) {
	return k.sent[key], nil
}

// Two live runs sweeping at once tell the operator once.
func TestTwoSweepsTellOnce(t *testing.T) {
	a, b, _ := twoRuns(t)
	opA, opB := operatorOf(t, a), operatorOf(t, b)
	unknownSend(t, a, owed)
	var wg sync.WaitGroup
	for _, m := range []*Manager{a, b} {
		wg.Add(1)
		go func(m *Manager) { defer wg.Done(); m.SweepUnknown() }(m)
	}
	wg.Wait()
	a.SweepUnknown()
	b.SweepUnknown()
	if n := len(opA.sentSnapshot()) + len(opB.sentSnapshot()); n != 1 {
		t.Errorf("told %d times, want once", n)
	}
}

// A repeat asked for goes out; an unasked double is held, and its refusal
// says how to repeat it.
func TestARepeatAskedForGoesOut(t *testing.T) {
	a, _, _ := twoRuns(t)
	o := Outgoing{Service: "gchat", Account: "me@example.com", Target: "spaces/A", Text: "The report is ready."}
	send := func(ctx context.Context) error {
		return Guarded(ctx, o, func(context.Context) error { return nil })
	}
	defaultManager.Store(a)
	if err := send(context.Background()); err != nil {
		t.Fatal(err)
	}
	err := send(context.Background())
	if !errors.Is(err, ErrDuplicateSend) || !strings.Contains(err.Error(), "repeat") {
		t.Fatalf("an unasked double: %v", err)
	}
	if err := send(WithRepeat(context.Background())); err != nil {
		t.Errorf("a repeat asked for: %v", err)
	}
	if err := send(context.Background()); !errors.Is(err, ErrDuplicateSend) {
		t.Errorf("a double after the repeat: %v", err)
	}
}

// Every path that reaches a provider through Guarded hands it the claim:
// the send function takes the ctx Guarded gives it and uses it, not one of
// its own from outside.
func TestEveryGuardedSendUsesTheWiredContext(t *testing.T) {
	root := filepath.Join("..", "..")
	var bad []string
	fset := token.NewFileSet()
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) != 3 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Guarded" {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "comms" {
				return true
			}
			lit, ok := call.Args[2].(*ast.FuncLit)
			pos := fset.Position(call.Pos())
			if !ok || len(lit.Type.Params.List) != 1 || len(lit.Type.Params.List[0].Names) != 1 {
				bad = append(bad, pos.String()+": send is not a func(ctx) literal")
				return true
			}
			name := lit.Type.Params.List[0].Names[0].Name
			used := false
			ast.Inspect(lit.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == name {
					used = true
				}
				return true
			})
			if name == "_" || !used {
				bad = append(bad, pos.String()+": send does not use the ctx Guarded gives it")
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range bad {
		t.Error(b)
	}
}

// A Guarded send that pauses before its provider (as a paced WhatsApp send
// does) while another run takes it over is not made: the ctx Guarded gives
// carries the claim to the check at the wire.
func TestAGuardedSendThatPausesIsCheckedAtTheWire(t *testing.T) {
	a, _, s := twoRuns(t)
	defaultManager.Store(a)
	t.Cleanup(func() { defaultManager.Store(nil) })
	sent := 0
	err := Guarded(context.Background(), owed, func(ctx context.Context) error {
		// The pause: meanwhile another run took the send over.
		rows, _ := s.KVList(sendsGroup)
		r := mustRecord(t, rows[0].Value)
		r.Owner, r.Claim = "another-run", "another-claim"
		if err := s.KVSet(sendsGroup, rows[0].Key, mustJSON(t, r), time.Hour); err != nil {
			t.Fatal(err)
		}
		elapsed(t, wireFresh+time.Second, wireFresh+time.Second)
		if err := AtWire(ctx); err != nil {
			return err
		}
		sent++
		return nil
	})
	if sent != 0 || !errors.Is(err, ErrDuplicateSend) {
		t.Errorf("sent %d times, err %v; want none and ErrDuplicateSend", sent, err)
	}
}
