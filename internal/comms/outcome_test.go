package comms

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

type slowNet struct{}

func (slowNet) Error() string   { return "i/o timeout" }
func (slowNet) Timeout() bool   { return true }
func (slowNet) Temporary() bool { return true }

// What a failed send came to: failed only when it never left, or the provider
// clearly refused it.
func TestWhatAFailedSendCameTo(t *testing.T) {
	refused := errors.New("no")
	for name, c := range map[string]struct {
		err  error
		want SendState
	}{
		"no error":                        {nil, SendSent},
		"stopped in its pause":            {&StoppedError{Cause: context.Canceled}, ""},
		"stopped, out of time":            {fmt.Errorf("send: %w", &StoppedError{Cause: context.DeadlineExceeded}), ""},
		"claim taken over":                {ErrDuplicateSend, ""},
		"no such recipient":               {&UnresolvedTargetError{Target: "x"}, ""},
		"marked not sent":                 {fmt.Errorf("x: %w", NotSent(io.EOF)), ""},
		"rejected":                        {fmt.Errorf("x: %w", ErrRejected), ""},
		"rate limited":                    {ErrRateLimited{After: time.Second}, ""},
		"never connected":                 {&net.OpError{Op: "dial", Err: errors.New("connection refused")}, ""},
		"never connected, called unknown": {fmt.Errorf("%w: %w", ErrUnknownOutcome, &net.OpError{Op: "dial", Err: refused}), ""},
		"no such host":                    {&net.DNSError{Name: "x"}, ""},
		"mail server refused":             {&textproto.Error{Code: 550}, ""},
		"mail server closing":             {&textproto.Error{Code: 421}, SendUnknown},
		"EOF":                             {io.EOF, SendUnknown},
		"cut answer":                      {io.ErrUnexpectedEOF, SendUnknown},
		"reset while reading":             {&net.OpError{Op: "read", Err: errors.New("connection reset by peer")}, SendUnknown},
		"network timeout":                 {slowNet{}, SendUnknown},
		"deadline at the provider":        {context.DeadlineExceeded, SendUnknown},
		"cancelled at the provider":       {context.Canceled, SendUnknown},
		"5xx":                             {errors.New("HTTP 502"), SendUnknown},
		"anything unnamed":                {refused, SendUnknown},
		"second part refused":             {PartlySent(fmt.Errorf("x: %w", ErrRejected)), SendUnknown},
	} {
		if got := outcomeOf(c.err); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	for status, want := range map[int]bool{400: true, 401: true, 404: true, 408: false, 429: true, 500: false, 502: false, 504: false, 302: false} {
		if RefusedStatus(status) != want {
			t.Errorf("status %d: refused %v, want %v", status, !want, want)
		}
	}
}

// A path's own lookup settles a lost send in the sweep: found, nobody is
// told; not to be told, the operator gets one line; neither sends it again.
func TestALostSendIsLookedUpAndNeverResent(t *testing.T) {
	for _, there := range []bool{true, false} {
		m, s, _ := onceManager(t)
		op := operatorOf(t, m)
		o, asked, went := mail, 0, 0
		o.Check = func(context.Context, time.Time) (bool, error) {
			asked++
			if there {
				return true, nil
			}
			return false, ErrCannotTell
		}
		send := func(context.Context) error { went++; return io.EOF }
		defaultManager.Store(m)
		_ = Guarded(context.Background(), o, send)
		pastTheWire(t, s)
		m.SweepUnknown()
		m.SweepUnknown()
		if err := Guarded(context.Background(), o, send); err == nil {
			t.Error("sent again")
		}
		told := len(op.sentSnapshot())
		if want := map[bool]int{true: 0, false: 1}[there]; asked == 0 || went != 1 || told != want {
			t.Errorf("there %v: asked %d times, sent %d, operator told %d times (want 1 send, %d told)", there, asked, went, told, want)
		}
	}
}

// The ledger keeps who asked for a repeat, and what it took the place of.
func TestTheLedgerKeepsWhyARepeatWasSent(t *testing.T) {
	m, s, _ := onceManager(t)
	p, err := m.Begin(context.Background(), mail)
	if err != nil {
		t.Fatal(err)
	}
	p.Done(io.EOF)
	ctx := WithTurn(WithRepeatFor(operatorAsks("it never came, resend it", "resend it"), "the operator saw nothing arrive"), "turn-7")
	p, err = m.Begin(ctx, mail)
	if err != nil {
		t.Fatalf("asked for again right after a lost send: %v", err)
	}
	p.Done(nil)
	rows, _ := s.KVList(sendsGroup)
	if len(rows) != 1 {
		t.Fatalf("%d entries", len(rows))
	}
	r := mustRecord(t, rows[0].Value)
	if r.State != SendSent || r.Before != SendUnknown || !strings.Contains(r.Repeat, "saw nothing arrive") || !strings.Contains(r.Repeat, "turn-7") {
		t.Errorf("kept %+v", r)
	}
}

func TestSaidInNeverTakesOtherWordsForAbsence(t *testing.T) {
	if ok, err := SaidIn([]string{"a  b\nc"}, "a b c"); !ok || err != nil {
		t.Error("same words, other spaces")
	}
	if ok, err := SaidIn(nil, "a"); ok || err != nil {
		t.Error("nothing said")
	}
	if ok, err := SaidIn([]string{"<a>"}, "a"); ok || !errors.Is(err, ErrCannotTell) {
		t.Error("other words")
	}
}
