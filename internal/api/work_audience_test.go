package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

func TestZAudience(t *testing.T) {
	e, _ := worktest.New(t)
	ctx := context.Background()
	th := work.Ref{Kind: work.RefThread, Key: "t"}
	acc := []string{work.AccountKey("gchat", "bot")}
	if _, err := e.SetMapping(ctx, acc[0], "alpha"); err != nil {
		t.Fatal(err)
	}
	a, err := e.Create(ctx, work.Event{ID: "1", Title: "CEO private: layoffs", What: "from chat one", Audience: "conv:one",
		Arrival: work.Arrival{Accounts: acc}, Refs: []work.Ref{th}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sum := "summary of chat one"
	if _, err := e.Update(ctx, a.Item.ID, work.Actor{Kind: work.Operator}, work.Change{Summary: &sum}); err != nil {
		t.Fatal(err)
	}
	srv := &Server{}
	srv.SetWork(e)
	mux := http.NewServeMux()
	srv.registerWorkRoutes(mux)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("GET", "/api/work/items/"+a.Item.ID+"?audience=conv:two", nil))
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	t.Logf("%d %s", w.Code, w.Body.String())
	if strings.Contains(w.Body.String(), "layoffs") || strings.Contains(w.Body.String(), "chat one") {
		t.Fatal("audience conv:two reads chat one's title, summary and last event")
	}
}
