package runtime

import (
	"context"
	"testing"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/memroute"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func TestRoutedFactHoldsBackSecretsAndUnknownPlaces(t *testing.T) {
	e := memory.MemoryEntry{Content: "The release moved to Friday.", Source: memory.Source{Boundary: "example"}}
	if f := routedFact(bus.Event{}, e, memroute.Config{}); f.Secret || f.Place.Open || f.Place.Organisation {
		t.Fatalf("got %+v", f)
	}
	e.Content = "The key is ghp_" + "a1B2c3D4e5F6g7H8i9J0k1L2m3N4o5P6q7R8"
	if f := routedFact(bus.Event{}, e, memroute.Config{}); !f.Secret {
		t.Fatal("a credential was not seen as a secret")
	}
}

func TestKeptFor(t *testing.T) {
	for audience, want := range map[string]memroute.Audience{
		"": memroute.Operators, memory.AudienceOperator: memroute.Operators,
		memory.AudienceBoundary: memroute.Shared, "whatsapp:chat": memroute.Members,
	} {
		if got := keptFor(memory.Source{Audience: audience}); got != want {
			t.Errorf("%q: %s, want %s", audience, got, want)
		}
	}
}

func TestAChatFactIsRecordedInShadow(t *testing.T) {
	s := testStore(t)
	for _, m := range []store.Member{
		{ExternalKind: "gchat", ExternalID: "ram@example.com", Member: "ram", Name: "Ram Example"},
		{ExternalKind: "gchat", ExternalID: "sita@example.com", Member: "sita", Name: "Sita Example"},
	} {
		if err := s.MapMember(m); err != nil {
			t.Fatal(err)
		}
	}
	calls := 0
	r := &chatRouter{store: s, namespace: "example", log: zap.NewNop(), boundary: func(memory.Source) string { return "example" },
		ask: func() memroute.Asker {
			return func(context.Context, any, jev.Questions) (*jev.Result, error) {
				calls++
				return &jev.Result{Answers: jev.Answers{
					memroute.QAudience: {Type: jev.TypeChoice, Choice: memroute.OptOrganisation, Probabilities: map[string]float64{memroute.OptOrganisation: .99}},
					memroute.QPrivate:  {Type: jev.TypeNoul, Noul: .01}, memroute.QConfided: {Type: jev.TypeNoul, Noul: .01}}}, nil
			}
		}}
	e := memory.MemoryEntry{Content: "Sita Example leads the launch.", Source: memory.Source{Channel: "gchat", Chat: "spaces/x", Writer: "ram@example.com", Group: true}}

	t.Setenv(memoryRoutingSwitch, "")
	r.filed(context.Background(), e)
	if rows, err := s.MemoryRoutesSince(0); err != nil || len(rows) != 0 || calls != 0 {
		t.Fatalf("off: %d rows, %d calls, %v", len(rows), calls, err)
	}
	t.Setenv(memoryRoutingSwitch, "shadow")
	r.filed(context.Background(), e)
	e.Source.Group = false
	r.filed(context.Background(), e)
	rows, err := s.MemoryRoutesSince(0)
	if err != nil || len(rows) != 2 || calls != 2 {
		t.Fatalf("shadow: %d rows, %d calls, %v", len(rows), calls, err)
	}
	got := map[string]int{}
	for _, row := range rows {
		got[row.Audience]++
	}
	if got["shared"] != 1 || got["members"] != 1 {
		t.Fatalf("a group's fact is shared, a direct chat's is its writer's: %v", got)
	}
	f, _, err := r.fact(e)
	if err != nil || len(f.Candidates) != 2 || f.Candidates[0] != "ram" || f.Candidates[1] != "sita" {
		t.Fatalf("candidates %v, %v", f.Candidates, err)
	}
}

func TestAnUnsureChatFactGoesToTheSecondModelOnce(t *testing.T) {
	s := testStore(t)
	t.Setenv(memoryRoutingSwitch, "shadow")
	asked := 0
	r := &chatRouter{store: s, namespace: "example", log: zap.NewNop(), boundary: func(memory.Source) string { return "" },
		ask: func() memroute.Asker { return nil },
		judge: func(context.Context, string) (string, error) {
			asked++
			return `{"audience":"operators","reason":"running_it"}`, nil
		}}
	r.filed(context.Background(), memory.MemoryEntry{Content: "The backup runs at night.", Source: memory.Source{Channel: "gchat", Group: true}})
	rows, err := s.MemoryRoutesSince(0)
	if err != nil || len(rows) != 1 || rows[0].Layer != "claude" || rows[0].Audience != "operators" || asked != 1 {
		t.Fatalf("%+v, asked %d, %v", rows, asked, err)
	}
}
