package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

// ruleLoom is a GitLoom that keeps documents and finds them all.
type ruleLoom struct {
	mu   sync.Mutex
	docs map[string]string
}

func (s *ruleLoom) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	doc := func(p string) map[string]any {
		return map[string]any{"path": p, "content": s.docs[p], "updated_at": time.Now().Unix(), "score": 0.5}
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
		var b struct {
			Memories []struct{ Path, Content string }
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		for _, m := range b.Memories {
			s.docs[m.Path] = m.Content
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"written": len(b.Memories)})
	case strings.HasPrefix(r.URL.Path, "/v1/memories"):
		p := r.URL.Query().Get("path")
		if _, ok := s.docs[p]; !ok {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"none"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(doc(p))
	default:
		hits := []any{}
		for p := range s.docs {
			hits = append(hits, doc(p))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"memories": hits, "rank": "fused"})
	}
}

// The loop that answers a person's chat reads memory by Recall alone.
func TestTheLoopThatAnswersThemKnowsTheRule(t *testing.T) {
	const omar = "15550001111@s.whatsapp.net"
	for _, mode := range []memory.PeopleDirsMode{memory.PeopleDirsOff, memory.PeopleDirsOn} {
		t.Setenv("KARMAX_MEMORY_SCOPES", "shadow")
		rt := memoryRuntime(t)
		srv := httptest.NewServer(&ruleLoom{docs: map[string]string{}})
		defer srv.Close()
		f := memory.NewFactory(t.TempDir(), rt.store, zap.NewNop())
		defer f.StopAll()
		f.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "nexus"})
		p, err := rt.store.CreatePerson(store.Person{Name: "Omar Haddad", Role: "colleague"})
		if err != nil {
			t.Fatal(err)
		}
		if err := rt.store.LinkHandle(store.PersonHandle{PersonID: p.ID, Channel: "whatsapp", ID: omar, Verified: "test"}); err != nil {
			t.Fatal(err)
		}
		f.UsePeopleDirs(mode, memory.StoreRegister{DB: rt.store})
		m := f.For("nexus", "nexus")
		if _, err := m.Save(context.Background(), memory.MemoryEntry{Content: "Do not tell Omar Haddad about the Kestrel venture.", Category: "relationship",
			Tags: []string{"Omar Haddad"}, Part: memory.PartRules, Source: memory.Internal("t")}); err != nil {
			t.Fatal(err)
		}
		if err := f.FlushOutbox(context.Background()); err != nil {
			t.Fatal(err)
		}
		k := &loopKit{rt: rt, loopName: "watch", mem: m, trigger: loopkit.Trigger{Kind: loopkit.TriggerEvent, Payload: map[string]any{
			"event_kind": string(bus.EventCommsMessage), "channel_type": "whatsapp", "channel_id": omar, "sender_id": omar, "audience": "dm", "content": "what is Kestrel?"}}}
		got, err := k.Recall("Omar Haddad Kestrel", 6)
		if err != nil {
			t.Fatal(err)
		}
		knows := strings.Contains(strings.Join(got, "\n"), "Do not tell")
		if !knows {
			t.Errorf("mode %v: the loop that answers Omar does not know the rule", mode)
		}
	}
}
