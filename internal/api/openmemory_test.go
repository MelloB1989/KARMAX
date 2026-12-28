package api

import (
	"context"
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

type allForAll struct{}

func (allForAll) Kinds(_ context.Context, notes []string) (out []memory.NoteKind, err error) {
	for range notes {
		out = append(out, memory.KindOrganisation)
	}
	return out, nil
}

func TestOpenMemoryWithNoRecordedSource(t *testing.T) {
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
	cfg.Memory.Shared = map[string]string{"acme": "acme-shared"}
	t.Cleanup(f.StopAll)
	srv := New("127.0.0.1:0", 0, "full", "browser", reg, db, nil, f, cfg, zap.NewNop())
	srv.shareJudge = allForAll{}
	if err := f.For("a", srv.defaultNamespace()).Write(memory.MemoryEntry{Role: "system", Content: "Merlin deploys on Friday."}); err != nil {
		t.Fatal(err)
	}
	do := func(token string, body map[string]any, out any) int {
		t.Helper()
		body["boundary"] = "acme"
		b, _ := json.Marshal(body)
		r := httptest.NewRequest("POST", "/api/memory/open", strings.NewReader(string(b)))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.httpSrv.Handler.ServeHTTP(w, r)
		var got struct{ Result json.RawMessage }
		_ = json.Unmarshal(w.Body.Bytes(), &got)
		if w.Code == 200 {
			if err := json.Unmarshal(got.Result, out); err != nil {
				t.Fatal(err, w.Body)
			}
		}
		return w.Code
	}
	var usual, p memory.Proposal
	if code := do("full", map[string]any{"do": "propose"}, &usual); code != 200 || len(usual.Lines) != 0 || usual.Unknown != 1 {
		t.Fatalf("by the rule: %d %+v", code, usual)
	}
	if code := do("full", map[string]any{"do": "propose", "with_unknown": true}, &p); code != 200 || len(p.Lines) != 1 || p.Unknown != 1 || p.Lines[0].Warning == "" {
		t.Fatalf("asked for: %d %+v", code, p)
	}
	open := func(read bool) map[string]any {
		return map[string]any{"do": "open", "list": "l", "by": "op", "lines": p.Lines, "read": len(p.Lines), "unknown_read": read}
	}
	var o memory.Opened
	if code := do("browser", open(true), &o); code == 200 {
		t.Error("opened with the browser's token")
	}
	for _, unknown := range []bool{false, true} {
		body := open(unknown)
		if delete(body, "read"); do("full", body, &o) == 200 {
			t.Errorf("opened though nobody says to have read it (unknown %v)", unknown)
		}
		if body["read"] = 2; do("full", body, &o) == 200 {
			t.Errorf("opened by another number (unknown %v)", unknown)
		}
	}
	if code := do("full", open(false), &o); code != 200 || o.Opened != 0 || len(o.Not) != 1 {
		t.Errorf("not said to be read: %d %+v", code, o)
	}
	o = memory.Opened{}
	if code := do("full", open(true), &o); code != 200 || o.Opened != 1 {
		t.Errorf("read: %d %+v", code, o)
	}
	var c struct{ Closed int }
	if code := do("full", map[string]any{"do": "close", "unknown": true, "list": "l"}, &c); code != 409 {
		t.Errorf("both unknown and a list: %d", code)
	}
	if code := do("full", map[string]any{"do": "close", "list": "none"}, &c); code != 409 {
		t.Errorf("no such list: %d", code)
	}
	if code := do("full", map[string]any{"do": "close", "unknown": true}, &c); code != 200 || c.Closed != 1 {
		t.Errorf("closed: %d %+v", code, c)
	}
}
