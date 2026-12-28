package api

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

func TestRecallForAPerson(t *testing.T) {
	dir := t.TempDir()
	db, err := store.New(filepath.Join(dir, "s.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	stubTailnet(t)
	reg := agent.NewRegistry(nil, db, zap.NewNop())
	if _, err := reg.Register(agent.AgentDef{ID: "a"}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	f, cfg := memory.NewFactory(dir, db, zap.NewNop()), &config.KarmaxConfig{}
	t.Cleanup(f.StopAll)
	srv := New("127.0.0.1:0", 0, "full", "browser", reg, db, nil, f, cfg, zap.NewNop())
	if err := f.For("a", srv.defaultNamespace()).Write(memory.MemoryEntry{Role: "system", Content: "Kestrel is private.", Source: memory.Internal("test")}); err != nil {
		t.Fatal(err)
	}
	ask := func(token, body string) (int, map[string]any) {
		r := httptest.NewRequest("POST", "/api/memory/recall-for", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.httpSrv.Handler.ServeHTTP(w, r)
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	body := func(reach string) string {
		return `{"query":"Kestrel","asker":{"login":"ada@example.com","reach":"` + reach + `"}}`
	}
	for _, token := range []string{"browser", "none", ""} {
		if code, out := ask(token, body("all")); code == 200 || out["memories"] != nil {
			t.Errorf("token %q: %d %v", token, code, out)
		}
	}
	for _, bad := range []string{body(""), body("everything"), `{"query":"Kestrel"}`, `{"query":"Kestrel","asker":{"login":"a","reach":"shared","boundary":"nobody"}}`, `{"asker":{"login":"a","reach":"all"}}`, `{`} {
		if code, out := ask("full", bad); code != 400 || out["memories"] != nil {
			t.Errorf("%s: %d %v", bad, code, out)
		}
	}
	if code, out := ask("full", body("all")); code != 200 || len(out["memories"].([]any)) != 0 {
		t.Errorf("the operator's memory with memory.people off: %d %v", code, out)
	}
	cfg.Memory.People = true
	for reach, n := range map[string]int{"shared": 0, "own": 0, "organisation": 0, "all": 1} {
		code, out := ask("full", body(reach))
		if got, _ := out["memories"].([]any); code != 200 || out["asker_applied"] != true || len(got) != n {
			t.Errorf("%s: %d %v, want %d", reach, code, out, n)
		}
	}
	cfg.Memory.Shared = map[string]string{"acme": srv.defaultNamespace()} // the private memory as a shared section
	if code, out := ask("full", body("organisation")); code == 200 {
		t.Errorf("a shared section that is the private memory: %d %v", code, out)
	}
}
