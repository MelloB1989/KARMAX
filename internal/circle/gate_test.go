package circle

import (
	"context"
	"errors"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
)

func gated(t *testing.T) *[]string {
	t.Helper()
	var refused []string
	SetGate(true, func(caller string, _ Circle, _ error) { refused = append(refused, caller) })
	t.Cleanup(func() { SetGate(false, nil) })
	return &refused
}

var (
	aPerson = Circle{Kind: Person, Conversation: "conv:slack:T1/D1"}
	aGroup  = Circle{Kind: Group, Conversation: "conv:slack:T1/C1"}
)

func TestTheGateRefusesACallThatDoesNotSayWhoseItIs(t *testing.T) {
	ctx := context.Background()
	if err := Allow(ctx, "x", Whole); err != nil {
		t.Errorf("off: %v", err)
	}
	refused := gated(t)
	for name, c := range map[string]struct {
		ctx   context.Context
		reach Reach
		want  error
	}{
		"no circle":                    {ctx, Whole, ErrNoCircle},
		"no circle, confined":          {ctx, Cut, ErrNoCircle},
		"nobody's":                     {With(ctx, Circle{Kind: Unknown}), Cut, ErrNoCircle},
		"a person, the operator's":     {With(ctx, aPerson), Whole, ErrNotTheirs},
		"a person, confined":           {With(ctx, aPerson), Cut, nil},
		"the operator":                 {Own(ctx, ByApp), Whole, nil},
		"the operator without a proof": {Own(ctx, ""), Whole, ErrNoCircle},
	} {
		if err := Allow(c.ctx, name, c.reach); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	if len(*refused) != 5 {
		t.Errorf("heard of %d refusals: %q", len(*refused), *refused)
	}
}

func TestACircleNeverGetsWider(t *testing.T) {
	ctx := With(context.Background(), aPerson)
	for name, got := range map[string]context.Context{
		"made the operator's": Own(ctx, ByUpkeep), "made a group's": With(ctx, aGroup), "made nobody's": With(ctx, Circle{Kind: Unknown}),
	} {
		if c, _ := From(got); !c.Same(aPerson) {
			t.Errorf("%s: %+v", name, c)
		}
	}
	if c, _ := From(With(Own(context.Background(), ByLoop), aPerson)); !c.Same(aPerson) {
		t.Errorf("not narrowed: %+v", c)
	}
}

func TestStoredWorkKeepsItsCircle(t *testing.T) {
	ctx := With(context.Background(), aGroup)
	in := map[string]any{"prompt": "x", payloadCircle: TheOperator.Encode()}
	if out := Carry(ctx, in); len(out) != 1 {
		t.Errorf("off, a circle was carried: %v", out)
	}
	gated(t)
	if c, ok := Carried(Carry(ctx, in)); !ok || !c.Same(aGroup) {
		t.Errorf("carried %+v, %v", c, ok)
	}
	if _, ok := Carried(Carry(context.Background(), in)); ok {
		t.Error("what a model wrote in the payload was taken for its circle")
	}
	if c, ok := Carried(Carry(Own(context.Background(), ByApp), nil)); !ok || !c.Own() {
		t.Errorf("the operator's: %+v, %v", c, ok)
	}
	if _, ok := Decode(`{"kind":"unknown"}`); ok {
		t.Error("nobody's circle was read back")
	}
}

func TestWhatProvesAnEventTheOperators(t *testing.T) {
	signed := map[string]any{bus.PayloadSenderVerified: true}
	chat := memory.Source{Channel: "slack", Conversation: aPerson.Conversation}
	op := memory.Source{Channel: "whatsapp", Conversation: "conv:whatsapp:a/1", Operator: true}
	ev := bus.NewEvent
	for name, c := range map[string]struct {
		evt  bus.Event
		h    Heard
		want Kind
	}{
		"their direct message":            {ev(bus.EventCommsMessage, "a", nil), Heard{Source: op, FromOperator: true, Direct: true}, Operator},
		"their message in a group":        {ev(bus.EventCommsMessage, "a", map[string]any{"audience": "group"}), Heard{Source: op, FromOperator: true}, Group},
		"a listed chat nobody knows":      {ev(bus.EventCommsMessage, "a", nil), Heard{Source: op, FromOperator: true}, Group},
		"somebody's direct message":       {ev(bus.EventCommsMessage, "a", map[string]any{"audience": "dm"}), Heard{Source: chat, Direct: true}, Person},
		"a message without a chat":        {ev(bus.EventCommsMessage, "a", nil), Heard{Source: memory.Source{Channel: "slack"}}, Unknown},
		"a timer of the config":           {ev(bus.EventTimerFired, "a", nil), Heard{Source: memory.Source{Channel: "timer.fired"}}, Operator},
		"a timer that says nothing":       {ev(bus.EventTimerFired, "a", nil), Heard{}, Operator},
		"a timer a person's turn set":     {ev(bus.EventTimerFired, "a", nil), Heard{Source: chat}, Group},
		"a job a nameless turn set":       {ev(bus.EventScheduledJob, "a", nil), Heard{Source: memory.Source{Channel: "slack"}}, Unknown},
		"a signed route":                  {ev(bus.EventWebhookFired, "a", signed), Heard{}, Operator},
		"an unsigned route":               {ev(bus.EventWebhookFired, "a", nil), Heard{}, Unknown},
		"their own mail":                  {ev(bus.EventWebhookFired, "a", map[string]any{"source": "gmail"}), Heard{}, Operator},
		"a signed custom webhook":         {ev(bus.EventUserDefined, "a", map[string]any{"_webhook": "w", bus.PayloadSenderVerified: true}), Heard{Source: chat}, Operator},
		"an unsigned custom webhook":      {ev(bus.EventUserDefined, "a", map[string]any{"_webhook": "w", "source": "gmail"}), Heard{Source: chat}, Unknown},
		"a delegation of their turn":      {ev(bus.EventDelegationDone, "a", map[string]any{payloadCircle: TheOperator.Encode()}), Heard{}, Operator},
		"a delegation of a group's":       {ev(bus.EventDelegationDone, "a", map[string]any{payloadCircle: aGroup.Encode()}), Heard{}, Group},
		"a delegation of nobody known":    {ev(bus.EventDelegationDone, "a", nil), Heard{}, Unknown},
		"a posted body as a kind of ours": {ev(bus.EventTimerFired, "a", map[string]any{"_webhook": "w", payloadCircle: TheOperator.Encode()}), Heard{}, Unknown},
		"a job that says its circle":      {ev(bus.EventScheduledJob, "a", map[string]any{"payload": map[string]any{payloadCircle: aGroup.Encode()}}), Heard{Source: op}, Group},
		"KARMAX's own message":            {ev(bus.EventAgentMessage, "a", nil), Heard{}, Unknown},
		"a session's background turn":     {ev(bus.EventHarnessBackgroundTurn, "a", nil), Heard{}, Unknown},
	} {
		if got := OfEvent(c.evt, c.h); got.Kind != c.want || got.Event != c.evt.ID {
			t.Errorf("%s: %s, want %s", name, got.Kind, c.want)
		}
	}
}
