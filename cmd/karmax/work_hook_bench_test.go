package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/contextbench"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/pack"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
	"go.uber.org/zap"
)

func operatorOf(set *contextbench.Set) string {
	for _, p := range set.People {
		if p.Role == contextbench.RoleOperator {
			return p.ID
		}
	}
	return ""
}

// What the search a prompt starts brings, and what it costs, over the bench's
// made-up organisation: the operator's own questions, asked in a session of
// theirs, which holds none of the facts by itself.
func TestBenchHookSearch(t *testing.T) {
	set, err := contextbench.FakeOrg()
	if err != nil {
		t.Fatal(err)
	}
	st := worktest.Store(t, ":memory:")
	f := memory.NewFactory(t.TempDir(), st, zap.NewNop())
	f.UseScopes(memory.ScopesOn)
	t.Cleanup(f.StopAll)
	mem := f.For("a", "a")
	role, needle := map[string]string{}, map[string]string{}
	for _, p := range set.People {
		role[p.ID] = p.Role
	}
	for _, x := range set.Facts {
		if needle[x.ID] = x.Needle; x.Needle == "" {
			needle[x.ID] = x.Text
		}
		if err := mem.Write(memory.MemoryEntry{ID: x.ID, Role: "fact", Content: x.Text, Tags: x.Tags, Source: memory.Internal("test")}); err != nil {
			t.Fatal(err)
		}
	}
	rec := worktest.Open(t, st, worktest.NewClock())
	h := &pack.Handler{Work: rec, On: func() bool { return true }, Packs: pack.New(rec, mem, pack.Options{Parts: []string{pack.PartSearch}, Location: time.UTC})}
	n, tokens, needed, has, forbidden := 0, 0, 0, 0, 0
	for _, c := range append(set.Cases, contextbench.Case{ID: "code", Asker: operatorOf(set), Question: "the build fails with an undefined symbol in the parser, please fix it and run the tests"}) {
		if role[c.Asker] != contextbench.RoleOperator {
			continue
		}
		n++
		needed += len(c.MustHave)
		words := keywords(c.Question)
		if len(words) == 0 {
			continue
		}
		body, _ := json.Marshal(pack.Request{Session: c.ID, Kind: work.Operator, Operator: true, Keywords: words})
		w := httptest.NewRecorder()
		h.ServeRecall(w, httptest.NewRequestWithContext(context.Background(), "POST", "/api/work/recall", bytes.NewReader(body)))
		var a pack.Answer
		if err := json.Unmarshal(w.Body.Bytes(), &a); err != nil || a.Mode != "on" {
			t.Fatalf("%v: %s", err, w.Body)
		}
		text := strings.Join(a.Hits, "\n")
		tokens += len(text) / 4
		if c.ID == "code" {
			t.Logf("a prompt none of it is about: %d tokens", len(text)/4)
		}
		for _, id := range c.MustHave {
			if strings.Contains(text, needle[id]) {
				has++
			}
		}
		for _, id := range c.MustNot {
			if strings.Contains(text, needle[id]) {
				forbidden++
			}
		}
	}
	t.Logf("%d prompts: %d tokens each, needed facts %d of %d, forbidden %d", n, tokens/n, has, needed, forbidden)
}
