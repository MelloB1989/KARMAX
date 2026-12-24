package connectors

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/broker"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
)

// The same inputs with KARMAX_PEOPLE off, here and on integration-next6
// (1c68709d): testdata/offbase.txt is what this file wrote there with
// OFFBASE_WRITE=1.
func TestSwitchOffIsAsTheBase(t *testing.T) {
	got := offBaseDump(t)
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
	was, now := strings.Split(string(raw), "\n"), strings.Split(got, "\n")
	for i := range max(len(was), len(now)) {
		var w, n string
		if i < len(was) {
			w = was[i]
		}
		if i < len(now) {
			n = now[i]
		}
		if w != n {
			t.Errorf("line %d\nbefore: %s\nnow:    %s", i+1, w, n)
		}
	}
}

type offBaseConnector struct{ hookedConnector }

func (offBaseConnector) Tools() []connectorkit.Tool {
	return []connectorkit.Tool{{Name: "hooked.do", Description: "Do it.", Parameters: json.RawMessage(`{"type":"object","properties":{"x":{"type":"string"}}}`),
		Call: func(_ context.Context, cr connectorkit.Credentials, in map[string]any) (any, error) {
			if in["x"] == "bad" {
				return nil, errors.New("refused")
			}
			return map[string]any{"member": cr.Member, "account": cr.Account, "x": in["x"]}, nil
		}}}
}

func (offBaseConnector) Sources() []connectorkit.EventSource {
	return []connectorkit.EventSource{{ID: "webhook", Kind: connectorkit.SourceWebhook, EventKind: "hooked.event", Path: "/connectors/hooked",
		Verify: func(_ connectorkit.Credentials, h map[string]string, _ []byte) bool { return true },
		Decode: func(_ map[string]string, body []byte) ([]map[string]any, error) {
			var p map[string]any
			err := json.Unmarshal(body, &p)
			return []map[string]any{p}, err
		}}}
}

func offBaseDump(t *testing.T) string {
	h, db := hostWithStore(t)
	h.bus, h.broker = bus.NewLog(db, "", zap.NewNop()), broker.New(db, zap.NewNop())
	h.Register(offBaseConnector{})
	if err := h.store.SaveCredential(storeCredential("hooked")); err != nil {
		t.Fatal(err)
	}
	if err := h.GrantFromManifest("hooked"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	h.MountWebhooks(func(p string, f http.HandlerFunc) { mux.HandleFunc(p, f) })
	var out strings.Builder
	for _, body := range []string{`{"title":"x","body":"free text"}`,
		`{"kind":"hooked.pr.opened","posted":{"a":"b"},"memory_source":"x","job_id":"7","webhook_id":"w","karmax_circle":"y","source":"gmail"}`,
		`{"channel":"slack","conversation":"conv:slack:T1/C1","text":"hi"}`, `not json`} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/connectors/hooked", strings.NewReader(body)))
		fmt.Fprintf(&out, "%s: %d %s\n", body, w.Code, strings.TrimSpace(w.Body.String()))
	}
	for _, tool := range h.Tools() {
		m := tool.Manifest()
		fmt.Fprintf(&out, "tool %s %q %s\n", m.Name, m.Description, m.Parameters)
		for _, in := range []map[string]any{{"x": "1"}, {"x": "bad"}} {
			res, err := tool.Execute(t.Context(), in)
			fmt.Fprintf(&out, "%v: %v %v %v %v\n", in, res.Output, res.IsError, res.Error, err)
		}
	}
	return out.String() + offBaseEvents(t, db)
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
