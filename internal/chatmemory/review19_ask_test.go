package chatmemory

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// With scopes off the store's own agent answers a group from every note there
// is, a direct chat's too.
func TestReview19TheStoresAgentDoesNotTellAGroupWhatADirectChatSaid(t *testing.T) {
	for name, scopes := range map[string]memory.Scoping{"off": memory.ScopesOff, "shadow": memory.ScopesShadow, "on": memory.ScopesOn} {
		t.Run("scopes "+name, func(t *testing.T) {
			st := &linkedStore{files: map[string]string{}}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.Contains(r.URL.RawQuery, "mode=agentic") {
					st.ServeHTTP(w, r)
					return
				}
				st.mu.Lock()
				defer st.mu.Unlock()
				var hits []map[string]any
				for _, p := range st.order {
					hits = append(hits, map[string]any{"path": p, "content": st.files[p], "score": 0.9})
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{"mode": "agentic", "answer": paid, "memories": hits})
			}))
			t.Cleanup(srv.Close)
			f, m, _ := realMemory(t)
			f.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "a", Timeout: 5 * time.Second})
			f.UseScopes(scopes)
			keepAbout(t, m, "salary", paid, memory.ChatSource("slack", "work", "D1", "U1", "m", time.Now()))
			group := review17Group()
			ctx := memory.InTurn(memory.WithSource(context.Background(), group), new(memory.Turn))
			got, err := m.As(group.Asker()).Ask(ctx, "What is the salary?", 5)
			if err == nil && strings.Contains(got.Answer, "90k") {
				t.Errorf("the group is answered %q", got.Answer)
				if s := group.AfterTurn(ctx); !s.Apart {
					t.Errorf("and its turn does not know it: %+v", s)
				}
			}
		})
	}
}
