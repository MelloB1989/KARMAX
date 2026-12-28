package runtime

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
)

func groupAfter(ctx context.Context) memory.Source {
	return memory.ChatSource("whatsapp", "", "1@g.us", "u", "m", time.Now()).AfterTurn(ctx)
}

// What a session reads by the API, as the karmax command does, is before it
// from then on: in the turns after, and not in another session's.
func TestWhatASessionReadsByTheAPIStaysBeforeIt(t *testing.T) {
	rt := sessionRuntime(t)
	mgr := rt.memory.For("a", "a")
	if _, err := mgr.Save(t.Context(), memory.MemoryEntry{Content: "zebra is told in private", Source: memory.ChatSource("slack", "w", "D1", "u", "m", time.Now())}); err != nil {
		t.Fatal(err)
	}
	b := bus.NewLog(rt.store, "test", zap.NewNop())
	rt.bus, rt.agents = b, agent.NewRegistry(b, rt.store, zap.NewNop())
	if _, err := rt.agents.Register(agent.AgentDef{ID: "a", Name: "A", Provider: "none", Model: "none"}, rt.memory.For("a", "a"), nil, nil); err != nil {
		t.Fatal(err)
	}
	srv := api.New("127.0.0.1:0", 0, madeUpFull, madeUpSession, rt.agents, rt.store, nil, rt.memory, rt.cfg, zap.NewNop())
	srv.SetWorkerToken(madeUpWorker)
	srv.SetSessionSource(func(string) memory.Source { return memory.Internal("app") }, false)
	srv.SetSessionShown(rt.sessionShown)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	rt.harness = rt.startHarness()
	t.Cleanup(rt.harness.Shutdown)

	dir := t.TempDir()
	turn := func(key, dir string) context.Context {
		t.Helper()
		ctx := memory.InTurn(t.Context(), new(memory.Turn))
		if _, err := rt.harness.SendWith(ctx, key, "agent", "hi", harness.Options{Workdir: dir}); err != nil {
			t.Fatal(err)
		}
		return ctx
	}
	if s := groupAfter(turn("agent:a", dir)); s.Apart || s.Unsure {
		t.Fatalf("a new session: %+v", s)
	}
	token, who := tokenIn(readEnv(t, dir))
	req, _ := http.NewRequest("GET", ts.URL+"/api/memory/entries?limit=25&q=zebra", nil)
	req.Header.Set("Authorization", "Bearer "+sessiontoken.ForSession(token, who.Session))
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("%+v %v", res, err)
	}
	res.Body.Close()
	if s := groupAfter(turn("agent:a", dir)); !s.Apart {
		t.Errorf("the next turn: %+v", s)
	}
	if s := groupAfter(turn("agent:b", t.TempDir())); s.Apart || s.Unsure {
		t.Errorf("another session: %+v", s)
	}
}

func TestWhatACallLooksUpCountsAsShown(t *testing.T) {
	rt := sessionRuntime(t)
	mgr := rt.memory.For("a", "a")
	if _, err := mgr.Save(t.Context(), memory.MemoryEntry{Content: "zebra is told in private", Source: memory.ChatSource("slack", "w", "D1", "u", "m", time.Now())}); err != nil {
		t.Fatal(err)
	}
	for name, read := range map[string]func(*voiceBrain) bool{
		"a lookup": func(b *voiceBrain) bool {
			return len((&voiceMemoryLookup{mem: mgr, who: memory.TheOperator, shown: b.shown}).search("zebra", 3)) > 0
		},
		"what it starts with": func(b *voiceBrain) bool {
			// The local store's recent notes have no importance, so the brief is
			// empty here; what was read for it counts all the same.
			memoryBrief(memory.InTurn(context.Background(), b.shown), mgr, memory.TheOperator)
			return true
		},
	} {
		b := &voiceBrain{shown: new(memory.Turn)}
		if !read(b) {
			t.Fatalf("%s found nothing", name)
		}
		if s := groupAfter(b.whose(t.Context())); !s.Apart {
			t.Errorf("%s: %+v", name, s)
		}
	}
}
