package builtin

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

func fromChat(chat, person string) context.Context {
	return memory.WithSource(context.Background(), memory.ChatSource("slack", "acme", chat, person, "m-"+person, time.Now()))
}

// U1 leaves a note in their own chat; U2, in another chat, forgets it by its id.
func TestNoteOfAnotherStays(t *testing.T) {
	for _, scopes := range []string{"shadow", "on"} {
		for _, how := range []string{"forget", "replaces", "correct"} {
			t.Setenv("KARMAX_MEMORY_SCOPES", scopes)
			r := writesOn(t, false)
			notes, clock := worktest.New(t)
			clock.Add(time.Since(clock.Now()))
			r.f.UseNotes(notes)
			r.save(t, fromChat("D1", "U1"), map[string]any{"content": "Kestrel is frozen this week.", "category": "context", "ttl_days": 5})
			op := memory.WithSource(context.Background(), memory.Internal("app"))
			id := ""
			look := func() bool {
				got, err := r.m.Recall(op, memory.Query{Text: "Kestrel frozen", TopK: 5}, memory.TheOperator)
				if err != nil {
					t.Fatal(err)
				}
				for _, x := range got.Results {
					id = x.Entry.ID
				}
				return len(got.Results) > 0
			}
			if !look() {
				t.Fatal("no note")
			}
			var out string
			switch how {
			case "forget":
				res, err := r.forget.Execute(fromChat("D2", "U2"), map[string]any{"id": id})
				out = fmt.Sprint(res.Output, res.Error, err)
			case "replaces":
				res, err := r.ingest.Execute(fromChat("D2", "U2"), map[string]any{"content": "Lunch is at one.", "category": "context", "replaces": id})
				out = fmt.Sprint(res.Output, res.Error, err)
			case "correct":
				res, err := (&MemoryCorrectTool{MemoryMgr: r.m}).Execute(fromChat("D2", "U2"), map[string]any{"id": id, "content": "Kestrel is not frozen."})
				out = fmt.Sprint(res.Output, res.Error, err)
			}
			there := look()
			t.Logf("scopes=%s %s %s: %.160s; the note is there: %v", scopes, how, id, out, there)
			if !there {
				t.Errorf("scopes=%s %s: another person's note went", scopes, how)
			}
		}
	}
}

// The operator, nobody known, and KARMAX's own work name a fact by its id.
func TestWhoMayForgetAFactByID(t *testing.T) {
	for _, scopes := range []string{"shadow", "on"} {
		for name, ctx := range map[string]context.Context{"operator": memory.WithSource(context.Background(), memory.Internal("app")),
			"the API as the operator": memory.WithAsker(context.Background(), memory.TheOperator), "nobody known": context.Background(),
			"the one who said it": fromChat("D1", "U1"), "another": fromChat("D2", "U2")} {
			t.Setenv("KARMAX_MEMORY_SCOPES", scopes)
			r := writesOn(t, false)
			r.save(t, fromChat("D1", "U1"), map[string]any{"content": "Kestrel ships on Friday.", "category": "context"})
			all, _ := r.m.As(memory.TheOperator).Recent(context.Background(), 10)
			if len(all) != 1 {
				t.Fatal(all)
			}
			res, err := r.forget.Execute(ctx, map[string]any{"id": all[0].ID})
			t.Logf("scopes=%s %s: %.120v %v %v", scopes, name, res.Output, res.Error, err)
		}
	}
}
