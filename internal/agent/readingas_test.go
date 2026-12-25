package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sources"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// With scopes on, a turn about something nobody outside wrote reads the old
// notes, which say no source; one that a stranger could have put a word in, or
// is shown another turn's, reads none.
func TestATurnNobodyOutsideWroteReadsAsTheOperators(t *testing.T) {
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(f.StopAll)
	f.UseScopes(memory.ScopesOn)
	m := f.For("a", "a")
	if err := m.Write(memory.MemoryEntry{Content: "The queue-depth alarm means the importer is stuck.", Category: "context"}); err != nil {
		t.Fatal(err)
	}
	item := func(source string, ours bool) bus.Event {
		return sources.Event{Source: source, Account: "acme", Key: source, Title: "queue-depth alarm", NoOutsideText: ours}.BusEvent("a")
	}
	alarm, mail := item("aws", true), item("gmail", false)
	forged := bus.NewEvent(bus.EventWebhookFired, "a", map[string]any{"source": "aws", "account": "acme", "title": "queue-depth alarm",
		"source.no_outside_text": "true"})
	a := &Agent{memory: m, log: zap.NewNop()}
	for name, c := range map[string]struct {
		in    turnInput
		reads bool
	}{
		"an alarm":                    {turnInput{events: []bus.Event{alarm}}, true},
		"two alarms":                  {turnInput{events: []bus.Event{alarm, alarm}, batch: &turnBatch{}}, true},
		"a mail":                      {turnInput{events: []bus.Event{mail}}, false},
		"a mail before an alarm":      {turnInput{events: []bus.Event{mail, alarm}}, false},
		"an alarm, a mail came after": {turnInput{events: []bus.Event{alarm}, batch: &turnBatch{after: []*waiting{{evt: mail}}}}, false},
		"an alarm, a turn left open":  {turnInput{events: []bus.Event{alarm}, batch: &turnBatch{open: []*turnDid{{}}}}, false},
		"a webhook that claims it":    {turnInput{events: []bus.Event{forged}}, false},
		"no event":                    {turnInput{}, false},
	} {
		evt := alarm
		if len(c.in.events) > 0 {
			evt = c.in.lead()
		}
		ctx := a.readingAs(context.Background(), evt, c.in)
		if got := strings.Contains(a.buildRelatedMemoryContext(ctx, alarm), "importer is stuck"); got != c.reads {
			t.Errorf("%s: reads the note %v, want %v", name, got, c.reads)
		}
		if memory.SourceFrom(ctx).Operator {
			t.Errorf("%s: what it writes would say the operator said it", name)
		}
	}
}
