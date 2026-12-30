package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

var newFields = regexp.MustCompile(`"(at|subject)":"[^"]*",?|"left_out":\d+,?|"tags":\[[^\]]*\],?`)

// asBefore is an answer without the fields an older app does not know.
func asBefore(body string) string {
	return strings.ReplaceAll(newFields.ReplaceAllString(strings.TrimSpace(body), ""), ",}", "}")
}

func graphServer(t *testing.T) *Server {
	t.Helper()
	srv := newScopeTestServer(t, "", "")
	srv.mem = memory.NewFactory(t.TempDir(), srv.store, zap.NewNop())
	t.Cleanup(srv.mem.StopAll)
	return srv
}

func graphAnswer(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	w := httptest.NewRecorder()
	h(w, operatorsOwn(httptest.NewRequest(http.MethodGet, "/", nil)))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	return w.Body.String()
}

func TestTheStoresGraphKeepsItsShape(t *testing.T) {
	loom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/graph":
			_, _ = w.Write([]byte(`{"nodes":[{"path":"facts/projects/atlas.md","tier":"facts"},{"path":"facts/people/ada.md","tier":"facts","title":"Ada"}],
				"edges":[{"src":"facts/people/ada.md","dst":"facts/projects/atlas.md","label":"works on"}]}`))
		case "/v1/tree":
			_, _ = w.Write([]byte(`{"tree":{"path":"","children":[{"path":"facts/people/ada.md","summary":"Ada keeps bees."},{"path":"facts/projects/atlas.md"}]}}`))
		case "/v1/retrieve":
			_, _ = w.Write([]byte(`{"memories":[{"path":"facts/people/ada.md","created_at":1777627800,"updated_at":1777800000}]}`))
		}
	}))
	t.Cleanup(loom.Close)
	srv := graphServer(t)
	srv.mem.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: loom.URL, Namespace: "ns", PrimaryLocal: srv.defaultNamespace()})

	const nodes = `"nodes":[{"id":"facts/people/ada.md","title":"Ada","content":"Ada keeps bees.","category":"facts"},` +
		`{"id":"facts/projects/atlas.md","title":"atlas","content":"atlas","category":"facts"}]`
	const links = `"links":[{"from":"facts/people/ada.md","to":"facts/projects/atlas.md","relation":"works on"}]`
	for name, c := range map[string]struct {
		h    http.HandlerFunc
		want string
	}{
		"graph":   {srv.handleMemoryGraph, `{"capped":false,` + links + `,` + nodes + `,"shown":2,"total":2}`},
		"rebuild": {srv.handleRebuildGraph, `{` + links + `,` + nodes + `,"note":"read from the memory store, which maintains its own graph","total":2}`},
	} {
		body := graphAnswer(t, c.h)
		if got := asBefore(body); got != c.want {
			t.Errorf("%s: an older app reads\n%s\nwant\n%s", name, got, c.want)
		}
		for _, field := range []string{`"category":"facts","subject":"atlas"}`, `"category":"facts","at":"2026-05-01T09:30:00Z","subject":"ada"}`} {
			if !strings.Contains(body, field) {
				t.Errorf("%s: no %s in %s", name, field, body)
			}
		}
	}
}

func TestTheLocalGraphKeepsItsShape(t *testing.T) {
	srv := graphServer(t)
	ns := srv.defaultNamespace()
	for _, e := range []store.StoredMemoryEntry{
		{ID: "m1", Namespace: ns, Content: "[project][high] Atlas ships in June", Tags: `["project","Atlas"]`},
		{ID: "m2", Namespace: ns, Content: "[context][low] The kettle is blue", Tags: `[]`},
		{ID: "m3", Namespace: ns, Content: "ok", Tags: `["Atlas"]`},
	} {
		if err := srv.store.InsertMemoryEntry(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := srv.store.ReplaceMemoryLinks([]store.MemoryLink{{FromID: "m1", ToID: "m2", Relation: "beside"}}); err != nil {
		t.Fatal(err)
	}
	for name, h := range map[string]http.HandlerFunc{"graph": srv.handleMemoryGraph, "rebuild": srv.handleRebuildGraph} {
		body := graphAnswer(t, h)
		for _, want := range []string{
			`{"category":"project","content":"[project][high] Atlas ships in June","id":"m1","title":"Atlas ships in June"}`,
			`{"category":"context","content":"[context][low] The kettle is blue","id":"m2","title":"The kettle is blue"}`,
			`"links":[{"from":"m1","to":"m2","relation":"beside"}]`,
		} {
			if !strings.Contains(asBefore(body), want) {
				t.Errorf("%s: an older app does not find %s in %s", name, want, asBefore(body))
			}
		}
		var got struct{ Nodes []map[string]string }
		if err := json.Unmarshal([]byte(body), &got); err != nil || len(got.Nodes) != 2 {
			t.Fatalf("%s: %v in %s", name, err, body)
		}
		for _, n := range got.Nodes {
			if n["at"] == "" {
				t.Errorf("%s: %s has no date", name, n["id"])
			}
			if _, has := n["subject"]; has != (n["id"] == "m1") || has && n["subject"] != "atlas" {
				t.Errorf("%s: %s has subject %q", name, n["id"], n["subject"])
			}
		}
	}
}
