package comms

import (
	"context"
	"testing"
	"time"
)

// Crash after each write of a send; the next run sweeps and tries again.
func TestXCrashMatrix(t *testing.T) {
	for _, step := range []string{"claimed", "marked", "reclaimed", "on the wire", "went out", "settled"} {
		a, b, s := twoRuns(t)
		op := operatorOf(t, b)
		ch := &realCheck{newFakeChannel("wa", "whatsapp")}
		_ = a.Register(ch, "agent")
		_ = b.Register(ch, "agent")
		o := Outgoing{Service: "whatsapp", Account: "wa", Target: "C1", Text: "your order shipped"}
		p, err := a.Begin(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		if step != "claimed" {
			_ = p.Sending()
		}
		if step != "claimed" && step != "marked" {
			was := sinceMarked
			sinceMarked = func(time.Time) (time.Duration, time.Duration) { return time.Minute, time.Minute }
			if err := AtWire(p.Wire(context.Background())); err != nil {
				t.Fatal(err)
			}
			sinceMarked = was
		}
		if step == "went out" || step == "settled" {
			_ = ch.Send(context.Background(), "C1", o.Text)
		}
		if step == "settled" {
			p.Done(nil)
		}
		endRun(t, s, a)
		_, early := b.Begin(context.Background(), o)
		if step == "claimed" && early == nil { // taken over at once: put it back
			t.Logf("%-12s next run may send at once", step)
			continue
		}
		pastTheWire(t, s)
		b.SweepUnknown()
		b.SweepUnknown()
		said := ""
		for _, m := range op.sentSnapshot() {
			said += m.content[:min(70, len(m.content))] + " | "
		}
		_, late := b.Begin(context.Background(), o)
		t.Logf("%-12s went out %d; early retry: %v; told: %q; late retry: %v", step, len(ch.sentSnapshot()), early, said, late)
	}
}

func TestXClock(t *testing.T) {
	for _, c := range [][2]time.Duration{{0, -time.Hour}, {0, 20 * time.Minute}, {time.Second, time.Second}, {20 * time.Minute, time.Second}} {
		a, _, _ := twoRuns(t)
		ch := newFakeChannel("wa", "whatsapp")
		_ = a.Register(ch, "agent")
		elapsed(t, c[0], c[1])
		err := a.Send("wa", "C1", "your order shipped")
		t.Logf("mono %s wall %s: err=%v out=%d", c[0], c[1], err, len(ch.sentSnapshot()))
	}
}

// Two live runs sweep the same dead run's send at once.
func TestXTwoSweeps(t *testing.T) {
	double := 0
	for i := 0; i < 20; i++ {
		a, b, s := twoRuns(t)
		op := newFakeChannel("op", "slack")
		for _, m := range []*Manager{a, b} {
			_ = m.Register(op, "agent")
			m.SetOperatorChats("op", []string{"OP"})
		}
		p, err := a.Begin(context.Background(), owed)
		if err != nil {
			t.Fatal(err)
		}
		_ = p.Sending()
		p.Done(ErrUnknownOutcome)
		pastTheWire(t, s)
		done := make(chan bool, 2)
		for _, m := range []*Manager{a, b} {
			go func() { m.SweepUnknown(); done <- true }()
		}
		<-done
		<-done
		if len(op.sentSnapshot()) > 1 {
			double++
		}
	}
	t.Logf("two live runs told the operator twice in %d of 20", double)
}
