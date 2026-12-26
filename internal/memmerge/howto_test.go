package memmerge

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

func TestHowtosAreNotMerged(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/tree" {
			_, _ = w.Write([]byte(`{"tree":{"path":"","children":[{"path":"skills/howto/kestrel.md","title":"Kestrel"},{"path":"facts/projects/kestrel.md","title":"Kestrel"}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"memories":[{"path":"skills/howto/kestrel.md","content":"# Kestrel"},{"path":"facts/projects/kestrel.md","content":"Kestrel is a bird"}]}`))
	}))
	defer srv.Close()
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	m := memory.NewManager("a", "ns", t.TempDir(), db, zap.NewNop())
	defer m.Stop()
	m.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns"})
	got, err := (&Merger{mem: m}).listEntries(context.Background(), 2000)
	if err != nil || len(got) != 1 || got[0].ID != "facts/projects/kestrel.md" {
		t.Fatalf("%+v %v", got, err)
	}
}
