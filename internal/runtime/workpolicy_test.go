package runtime

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/workroute"
)

func TestWorkPolicyIsTunedUntilSet(t *testing.T) {
	def := workroute.Tuned
	def.NoAskSystem = true // system events are never asked about once KARMAX_WORK is on
	p, unread := workPolicy(func(string) string { return "" })
	if !reflect.DeepEqual(p, def) || len(unread) > 0 {
		t.Fatalf("with nothing set the policy is %+v (%v), want Tuned with NoAskSystem", p, unread)
	}
	p, _ = workPolicy(func(k string) string { return map[string]string{"KARMAX_WORK_NO_ASK_SYSTEM": "off"}[k] })
	if !reflect.DeepEqual(p, workroute.Tuned) {
		t.Fatalf("KARMAX_WORK_NO_ASK_SYSTEM=off gives %+v, want Tuned", p)
	}
	env := map[string]string{"KARMAX_WORK_CONTEXT": "on", "KARMAX_WORK_CHAT_TEXT": "1", "KARMAX_WORK_QUOTE_FACT": "true",
		"KARMAX_WORK_STICKY": "30m", "KARMAX_WORK_NO_ASK_SYSTEM": "yes", "KARMAX_WORK_CANDIDATES": "6"}
	p, unread = workPolicy(func(k string) string { return env[k] })
	want := workroute.Tuned
	want.Context, want.ChatText, want.QuoteIDFact, want.Sticky, want.NoAskSystem, want.Shortlist = true, true, true, 30*time.Minute, true, 6
	if !reflect.DeepEqual(p, want) || len(unread) > 0 {
		t.Fatalf("got %+v (%v), want %+v", p, unread, want)
	}
	env = map[string]string{"KARMAX_WORK_UNSURE": "on", "KARMAX_WORK_OLD": "on"}
	p, unread = workPolicy(func(k string) string { return env[k] })
	want = def
	want.Unsure, want.UnsureNew, want.UnsureWithin, want.StickyUnsureWords, want.OldAfter = true, workroute.UnsureNew, workroute.UnsureWithin, workroute.StickyUnsureWords, workroute.OldAfter
	if !reflect.DeepEqual(p, want) || len(unread) > 0 {
		t.Fatalf("got %+v (%v), want %+v", p, unread, want)
	}
	if idle := workIdle(p, false); len(idle) != 2 || !strings.Contains(idle[0], "KARMAX_WORK_CLAIMS") {
		t.Errorf("unsure without claims or sticky is not said to do nothing: %v", idle)
	}
	p.Sticky = 30 * time.Minute
	if idle := workIdle(p, true); len(idle) != 0 {
		t.Errorf("idle with claims and sticky on: %v", idle)
	}
	env = map[string]string{"KARMAX_WORK_CONTEXT": "maybe", "KARMAX_WORK_STICKY": "soon", "KARMAX_WORK_CANDIDATES": "0"}
	p, unread = workPolicy(func(k string) string { return env[k] })
	slices.Sort(unread)
	if !reflect.DeepEqual(p, def) || !slices.Equal(unread, []string{"KARMAX_WORK_CANDIDATES", "KARMAX_WORK_CONTEXT", "KARMAX_WORK_STICKY"}) {
		t.Fatalf("what cannot be read: %+v, %v", p, unread)
	}
}
