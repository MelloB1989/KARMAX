package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

// A lead's session neither reads nor decides them, nor does another token.
func TestReviewNoTokenButTheFullOneReadsThem(t *testing.T) {
	t.Parallel()
	m, k := assistantRig(t, assistantGroups, askedByIt("p1", nil))
	id := m.board(adaIP).Open[0].ID
	h := Handler(m.notes, Tokens{Full: "full", Relay: "relay", Console: "console",
		Leads: func(tok string) (string, bool) { return "shop", tok == "lead-token" }}, nil)
	for _, tok := range []string{"lead-token", "relay", "console", assistantKey, ""} {
		for _, path := range []string{fleetapi.PathApprovalBoard, fmt.Sprintf("/v1/approvals/%d/detail", id)} {
			if rec := do(t, h, "GET", path, tok, ""); rec.Code < 400 || strings.Contains(rec.Body.String(), "Pay p1") {
				t.Errorf("%q reads %s: %d %s", tok, path, rec.Code, rec.Body)
			}
		}
		if rec := do(t, h, "POST", fmt.Sprintf("/v1/approvals/%d/decide", id), tok, `{"approve":true,"seen":"seen-p1"}`); rec.Code < 400 || len(k.got) != 0 {
			t.Errorf("%q decides: %d %s", tok, rec.Code, rec.Body)
		}
	}
}

// A right that ended counts no more, nor does one to look alone.
func TestReviewARightThatEndedDecidesNothing(t *testing.T) {
	t.Parallel()
	m, k := assistantRig(t, assistantGroups, askedByIt("p1", nil))
	id := m.board(adaIP).Open[0].ID
	if code, _ := m.say(bobIP, id, `{"approve":true,"seen":"seen-p1"}`); code != 403 || len(k.got) != 0 {
		t.Errorf("who only looks decides: %d", code)
	}
	m.write("groups: {}\n")
	if code, _ := m.say(adaIP, id, `{"approve":true,"seen":"seen-p1"}`); code < 400 || len(k.got) != 0 {
		t.Errorf("decides without the right: %d", code)
	}
}

// While KARMAX hangs on one decision, the list goes on.
func TestReviewASlowDecisionHoldsNobodyElse(t *testing.T) {
	t.Parallel()
	m, k := assistantRig(t, assistantGroups, askedByIt("p1", nil))
	id := m.board(adaIP).Open[0].ID
	k.set(func() { k.wait = 2 * time.Second })
	var wg sync.WaitGroup
	wg.Go(func() { m.say(adaIP, id, `{"approve":true,"seen":"seen-p1"}`) })
	time.Sleep(100 * time.Millisecond)
	from := time.Now()
	m.board(opIP)
	if took := time.Since(from); took > time.Second {
		t.Errorf("the board took %s", took)
	}
	wg.Wait()
}

// What the first read of a long list costs, for the report.
func TestReviewWhatTheFirstReadCosts(t *testing.T) {
	var all []outbound.AssistantApproval
	for i := range 1000 {
		all = append(all, askedByIt(fmt.Sprint("p", i), nil))
	}
	from := time.Now()
	m, _ := assistantRig(t, assistantGroups, all...)
	first := time.Since(from)
	from = time.Now()
	m.fleet.ReadAssistant(context.Background())
	t.Logf("1000 open: the first read %s, the next %s", first, time.Since(from))
}
