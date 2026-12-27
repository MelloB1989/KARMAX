package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"
)

// miscopies is a machine whose relay's model never copies one text exactly, as a model may not with odd spaces,
// look-alike letters or a very long text. With a hook that has a sha256sum the call is refused; without, it lands.
type miscopies struct {
	*machine
	odd    string
	hooked bool
	landed int // how often the odd one arrived, in other words
}

func (m *miscopies) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	if !slices.Contains(argv, "-p") {
		return m.machine.Run(ctx, argv, stdin)
	}
	b, _ := io.ReadAll(stdin)
	given := givenTo.FindStringSubmatch(string(b))[1]
	if !strings.Contains(given, m.odd) {
		return m.machine.Run(ctx, argv, strings.NewReader(string(b)))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.models++
	words, _ := json.Marshal(strings.ReplaceAll(given, m.odd, "nearly the same"))
	res := `"is_error":true,"content":"refused: these are not the words of the message"`
	if !m.hooked {
		m.landed++
		res = `"content":"{\"success\":true,\"message\":\"sent\"}"`
	}
	return []byte(fmt.Sprintf(`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"t","name":"SendMessage","input":{"to":"karmax","message":%s}}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"t",%s}]}}
{"type":"result","result":"done"}`, words, res)), nil
}

func miscopying(f *Fleet, odd string, hooked bool) *miscopies {
	m := &miscopies{machine: onMachine(f, "karmax"), odd: odd, hooked: hooked}
	of := f.box
	f.box = func(name string) Box {
		b := of(name)
		if mb, ok := b.(machineBox); ok {
			mb.a.C.Runner = m
		}
		return b
	}
	return m
}

// One message the model cannot copy does not keep every later one from its receiver for ever.
func TestReview3AMessageTheModelCannotCopyDoesNotStopTheRest(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	m := miscopying(f, "odd words", true)
	ctx := context.Background()
	_ = f.send(ctx, fleetdAgent, "karmax", "odd words", "", t0)
	_ = f.send(ctx, fleetdAgent, "karmax", "all is lost, come", "", t0.Add(time.Second))
	at := t0
	for range 24 * 6 { // a day
		at = at.Add(10 * time.Minute)
		f.Tick(ctx, at)
	}
	if got := m.machine.landed("all is lost, come"); len(got) != 1 {
		t.Errorf("after a day and %d model calls the message behind it arrived %d times", m.calls(), len(got))
	}
}

// Where the hook has no sha256sum, other words do arrive: not again and again.
func TestReview3OtherWordsDoNotArriveForEver(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	m := miscopying(f, "odd words", false)
	ctx := context.Background()
	_ = f.send(ctx, fleetdAgent, "karmax", "odd words", "", t0)
	at := t0
	for range 24 * 6 {
		at = at.Add(10 * time.Minute)
		f.Tick(ctx, at)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.landed > 2 {
		t.Errorf("the receiver got the wrong words %d times in a day", m.landed)
	}
}
