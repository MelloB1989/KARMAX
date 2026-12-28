package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// unsending puts the orchestrator on a machine whose relay's model does not send the odd words, and where no file can
// be laid down.
func unsending(f *Fleet, odd, out string, err error) *unsent {
	u := &unsent{machine: onMachine(f, "karmax"), odd: odd, out: out, err: err}
	of := f.box
	f.box = func(name string) Box {
		b := of(name)
		if mb, ok := b.(machineBox); ok {
			mb.a.C.Runner = u
		}
		return b
	}
	return u
}

// With no file to fall back on, a message that is always cut short ends after unsentTries, a count that a new fleetd
// goes on with; you and its sender are told, and the one behind it arrives.
func TestAMessageAlwaysCutShortEndsAfterItsTries(t *testing.T) {
	t.Parallel()
	f, boxes, out := newFleet(t)
	u := unsending(f, "odd words", `{"type":"system","subtype":"init"}`, context.DeadlineExceeded)
	ctx, at := context.Background(), t0
	_ = f.send(ctx, "agent-03", "karmax", "odd words", "", at)
	_ = f.send(ctx, "agent-03", "karmax", "behind it", "", at.Add(time.Second))
	tries := func() int {
		p, err := f.db.Pending("karmax", time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		if len(p) < 2 {
			return -1
		}
		return p[0].Unsent
	}
	n := tries()
	if n < 1 {
		t.Fatalf("%d tries counted after the send", n)
	}
	for ; n > 0 && n < unsentTries-1; n = tries() {
		at = at.Add(10 * time.Minute)
		f.Tick(ctx, at)
		if now := tries(); now != n+1 {
			t.Fatalf("%d tries counted, then %d", n, now)
		}
	}
	if got := u.landed("behind it"); len(got) != 0 {
		t.Fatal("the order was not kept")
	}
	for range 3 {
		at = at.Add(10 * time.Minute)
		f.Tick(ctx, at)
	}
	if got := u.landed("behind it"); len(got) != 1 {
		t.Errorf("the one behind it arrived %d times", len(got))
	}
	ends := slices.DeleteFunc(slices.Clone(out.alerts), func(a string) bool { return !strings.Contains(a, "is not sent again") })
	if len(ends) != 1 || !strings.Contains(ends[0], "in 24 tries") {
		t.Errorf("alerts %q", out.alerts)
	}
	if !slices.ContainsFunc(relaysTo(boxes["agent-03"]), func(s string) bool { return strings.Contains(s, "Your message to karmax could not be delivered") }) {
		t.Error("its sender was not told")
	}
}

// An API that is down, a login or an account's limit loses no message, however long it takes.
func TestAnOutageLosesNoMessage(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		out string
		err error
	}{
		"down":  {`{"type":"system","subtype":"api_retry","error_status":529,"error":"overloaded"}`, context.DeadlineExceeded},
		"limit": {`{"type":"result","subtype":"success","is_error":true,"result":"limit","api_error_status":429}`, errors.New("exit status 1")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, _, _ := newFleet(t)
			u := unsending(f, "m-", tc.out, tc.err)
			ctx, at := context.Background(), t0
			_ = f.send(ctx, fleetdAgent, "karmax", "m-1", "", at)
			_ = f.send(ctx, fleetdAgent, "karmax", "m-2", "", at.Add(time.Second))
			for range 24 * 6 {
				at = at.Add(10 * time.Minute)
				f.Tick(ctx, at)
			}
			u.mu.Lock()
			u.odd = "nothing any more"
			u.mu.Unlock()
			f.Tick(ctx, at.Add(10*time.Minute))
			if got := u.landed("m-1", "m-2"); !slices.Equal(got, []string{"m-1", "m-2"}) {
				t.Errorf("landed %q", got)
			}
		})
	}
}
