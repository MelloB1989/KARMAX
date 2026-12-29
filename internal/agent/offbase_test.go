package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

// The same inputs with KARMAX_PEOPLE off, here and on integration-next6
// (1c68709d): testdata/offbase.txt is what this file wrote there with
// OFFBASE_WRITE=1.
func TestSwitchOffIsAsTheBase(t *testing.T) {
	// In a bubble whose clock starts at the same moment each time and stands
	// still while anything runs, so no age and no date in the dump moves.
	// The zone is set for a process of its own: time.Local is read by whatever
	// the tests before this one left running.
	if os.Getenv("OFFBASE_ALONE") == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
		defer cancel()
		alone := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestSwitchOffIsAsTheBase$", "-test.count=1")
		alone.Env = append(os.Environ(), "OFFBASE_ALONE=1", "TZ=UTC")
		if out, err := alone.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	var got string
	synctest.Test(t, func(t *testing.T) { got = offBaseDump(t) })
	if os.Getenv("OFFBASE_WRITE") != "" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile("testdata/offbase.txt", []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	raw, err := os.ReadFile("testdata/offbase.txt")
	if err != nil {
		t.Fatal(err)
	}
	before, now := strings.Split(string(raw), "\n"), strings.Split(got, "\n")
	for i := range max(len(before), len(now)) {
		var w, n string
		if i < len(before) {
			w = before[i]
		}
		if i < len(now) {
			n = now[i]
		}
		if w != n {
			t.Errorf("line %d\nbefore: %s\nnow:    %s", i+1, w, n)
		}
	}
}

// offBaseSender is the session: it notes the turn it gets, whole.
type offBaseSender struct {
	mu   sync.Mutex
	out  strings.Builder
	fail bool
}

func (l *offBaseSender) Send(ctx context.Context, key, kind, text string) (HarnessTurn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	from := memory.SourceFrom(ctx)
	from.Unasked = false // newer than the base; it only dates what the turn rewords
	src, _ := json.Marshal(from)
	fmt.Fprintf(&l.out, "turn key=%q kind=%q lane=%v source=%s\n%s\n%s\n", key, kind, LateReplyFrom(ctx) != nil, src, TurnContextFrom(ctx), text)
	if l.fail {
		return HarnessTurn{}, errors.New("the session failed")
	}
	return HarnessTurn{Available: true, Text: "the answer"}, nil
}

var offBaseMoving = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ][0-9:.]+(Z|[+-]\d\d:?\d\d)?( [A-Z]{3})?|[0-9a-f]{8}-[0-9a-f-]{27}|[A-Z][a-z]+day, [^\n]*|\b\d\d:\d\d(:\d\d)?\b|/tmp/[^\s"]*`)

func offBaseDump(t *testing.T) string {
	var out strings.Builder
	msg := func(sender, chat, audience string, operator bool) bus.Event {
		return bus.WithConversation(bus.NewEvent(bus.EventCommsMessage, "nexus", map[string]any{
			"channel_type": "whatsapp", "karmax_channel_id": "wa", "channel_id": chat, "sender_id": sender, "sender_name": "Ana",
			"message_id": "m1", "content": "what is on today?", "audience": audience, "sender_is_operator": operator}),
			bus.Conversation{Channel: "whatsapp", ID: "wa/" + chat, Person: sender})
	}
	cases := map[string]bus.Event{
		"the operator":      msg("15555550100@s.whatsapp.net", "15555550100@s.whatsapp.net", "dm", true),
		"a colleague":       msg("15555550101@s.whatsapp.net", "15555550101@s.whatsapp.net", "dm", false),
		"a group":           msg("15555550101@s.whatsapp.net", "1555@g.us", "group", false),
		"slack":             slackGroup(nil),
		"mail":              bus.NewEvent(bus.EventWebhookFired, "nexus", map[string]any{"source": "gmail", "account": "me@example.com", "summary": "Ana: hello"}),
		"an unsigned route": bus.NewEvent(bus.EventWebhookFired, "nexus", map[string]any{"route": "x", "webhook_id": "w", "posted": map[string]any{"a": "b"}}),
		"a timer":           bus.NewEvent(bus.EventTimerFired, "nexus", map[string]any{"timer_id": "t", "prompt": "call the bank"}),
		"a job":             bus.NewEvent(bus.EventScheduledJob, "nexus", map[string]any{"job_id": "j", "job_name": "digest", "payload": map[string]any{"prompt": "x"}}),
		"delegated work":    bus.NewEvent(bus.EventDelegationDone, "nexus", map[string]any{"task_id": "d", "result": "done"}),
		"a background turn": bus.NewEvent(bus.EventHarnessBackgroundTurn, "nexus", map[string]any{"text": "done"}),
	}
	names := []string{}
	for n := range cases {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, fail := range []bool{false, true} {
		for _, n := range append(names, "chat: the app", "chat: a colleague's loop") {
			s, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
			if err != nil {
				t.Fatal(err)
			}
			mem := memory.NewManager("nexus", "nexus", filepath.Join(t.TempDir(), "mem"), s, zap.NewNop())
			t.Cleanup(func() { mem.Stop(); s.Close() }) // nothing may outlive the bubble
			if err := mem.WriteProfile("# About me\n\n## Identity\nPROFILE\n"); err != nil {
				t.Fatal(err)
			}
			a := NewAgent(AgentDef{ID: "nexus"}, bus.NewLog(s, "", zap.NewNop()), s, mem, nil, nil, zap.NewNop())
			a.ctx = context.Background()
			a.mainSession = &MainModelSession{provider: "claude-code"}
			send := &offBaseSender{fail: fail}
			a.SetHarnessBrain(NewHarnessBrain(send, "agent:nexus", "orchestrator", nil))
			fmt.Fprintf(&out, "== %s, the session fails: %v\n", n, fail)
			evt, isEvent := cases[n]
			switch {
			case isEvent:
				err = a.handleEvent(evt)
				fmt.Fprintf(&out, "error %v\n", err)
			case fail:
				continue // its fallback is the paid model
			default:
				src := memory.Internal("app")
				if n != "chat: the app" {
					src = memory.SourceOf(cases["a colleague"])
				}
				text, err := a.Chat(memory.WithSource(context.Background(), src), "summarise this")
				fmt.Fprintf(&out, "answer %q, error %v\n", text, err)
			}
			out.WriteString(send.out.String())
			out.WriteString(offBaseEvents(t, s))
			s.Close()
		}
	}
	lines, first := strings.Split(offBaseMoving.ReplaceAllString(out.String(), "~"), "\n"), map[string]int{}
	for i, l := range lines {
		if n, again := first[l]; again {
			lines[i] = fmt.Sprintf("(line %d)", n)
		} else if len(l) > 40 {
			first[l] = i + 1
		}
	}
	return strings.Join(lines, "\n")
}

func offBaseEvents(t *testing.T, s *store.Store) string {
	t.Helper()
	rows, err := s.DB().Query(`SELECT kind, agent_id, payload, meta FROM event_log ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out strings.Builder
	for rows.Next() {
		var kind, agent, payload, meta string
		if err := rows.Scan(&kind, &agent, &payload, &meta); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&out, "event %s %s %s %s\n", kind, agent, payload, meta)
	}
	return out.String()
}
