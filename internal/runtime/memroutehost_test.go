package runtime

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/memroute"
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
