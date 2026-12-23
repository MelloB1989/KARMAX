package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/workroute"
)

func TestReviewingRoutes(t *testing.T) {
	h, e, srv := workServer(t, work.Shadow)
	r := workroute.New(e, srv.store, workroute.Options{})
	ev := workroute.Event{Event: work.Event{ID: "e1", Title: "the lift is broken", What: "message",
		Arrival: work.Arrival{Chats: []string{work.ChatKey("conv:gchat:x")}}}, BusID: "b1"}
	if _, err := r.Route(t.Context(), ev); err != nil {
		t.Fatal(err)
	}
	list := func(q string) []any {
		t.Helper()
		code, out := askCall(t, h, "op-token", "GET", "/api/work/routes"+q, "")
		if code != http.StatusOK {
			t.Fatalf("%d %v", code, out)
		}
		rs, _ := out["routes"].([]any)
		return rs
	}
	all := list("")
	if len(all) != 1 || len(list("?joins=1")) != 0 {
		t.Fatalf("%v", all)
	}
	srv.SetWorkWords(func(context.Context, string) (workroute.Event, bool) {
		return workroute.Event{Text: "it is broken, key k-1", From: "Asha"}, true
	}, func(s string) string { return strings.ReplaceAll(s, "k-1", "[secret]") })
	if w := list("")[0].(map[string]any)["words"]; w != nil {
		t.Errorf("words nobody asked for: %v", w)
	}
	if w, _ := json.Marshal(list("?words=1")[0].(map[string]any)["words"]); !strings.Contains(string(w), "it is broken, key [secret]") {
		t.Errorf("words %s", w)
	}
	line := all[0].(map[string]any)
	if line["event_title"] != "the lift is broken" || line["item_title"] != "the lift is broken" || line["how"] != "new" {
		t.Fatalf("%v", line)
	}
	if err := r.Skipped(t.Context(), "b2", time.Now(), workroute.SkipNoSubject); err != nil {
		t.Fatal(err)
	}
	_, got := askCall(t, h, "op-token", "GET", "/api/work/routes?days=1", "")
	if c, _ := got["counts"].([]any); len(c) != 1 || c[0].(map[string]any)["how"] != "not routed" || c[0].(map[string]any)["reason"] == "" {
		t.Errorf("the gap is not counted: %v", got["counts"])
	}
	id := line["id"].(string)
	for _, bad := range []string{`{"id":"` + id + `","verdict":"maybe"}`, `{"id":"rt_none","verdict":"right"}`} {
		if code, out := askCall(t, h, "op-token", "POST", "/api/work/routes/mark", bad); code == http.StatusOK {
			t.Errorf("%s: %v", bad, out)
		}
	}
	if code, out := askCall(t, h, "op-token", "POST", "/api/work/routes/mark", `{"id":"`+id+`","verdict":"wrong"}`); code != http.StatusOK {
		t.Fatalf("%d %v", code, out)
	}
	if len(list("?unmarked=1")) != 0 || list("")[0].(map[string]any)["verdict"] != "wrong" {
		t.Error("the mark was not kept")
	}
}
