package chatmemory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

type heard struct {
	e memory.MemoryEntry
	c AudienceClaim
}

// asksAudience is a harness whose facts are looked at by the test.
func asksAudience(t *testing.T) (*harness, *[]heard) {
	t.Helper()
	got := &[]heard{}
	return newHarness(t, Config{Audience: func(_ context.Context, e memory.MemoryEntry, c AudienceClaim) { *got = append(*got, heard{e, c}) }}), got
}

func (h *harness) says(t *testing.T, group bool, replies ...string) string {
	t.Helper()
	h.src.chats = []Chat{{ID: "c1", Name: "Fennel", IsGroup: group, LastMessageAt: t0.Add(3 * time.Minute)}}
	h.src.msgs["|c1"] = []Message{
		msg("1", "c1", "asha", "The Fennel project ships on Monday.", t0.Add(time.Minute), false),
		msg("2", "c1", "ravi", "   ", t0.Add(90*time.Second), false),
		msg("3", "c1", "ravi", "Between us, the invoice is late.", t0.Add(2*time.Minute), false),
		msg("4", "c1", "me", "Noted, thanks.", t0.Add(3*time.Minute), true),
	}
	h.ask.replies = replies
	if _, err := h.s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(h.ask.prompts) != 1 {
		t.Fatalf("%d calls of the model, want one", len(h.ask.prompts))
	}
	return h.ask.prompts[0]
}

func TestTheReaderIsAskedWhoAFactIsForInTheSameCall(t *testing.T) {
	h, got := asksAudience(t)
	h.s.src = rosterSource{h.src, &memory.Room{Members: []string{"me", "asha", "ravi"}}}
	p := h.says(t, true, `{"ops":[{"op":"add","fact":"The Fennel project ships on Monday 2026-10-05.","subject":"Fennel","category":"project","importance":"high",
		"lines":["m1"],"audience":"Shared","for":[],"private":false,"confided":"no","when":"2026-10-05"}]}`)
	for _, want := range []string{"Who may know it.", `"audience":"…"`, "\nm1 ", "\nm2 ", "\nm3 "} {
		if !strings.Contains(p, want) {
			t.Errorf("the prompt has no %q:\n%s", want, p)
		}
	}
	if strings.Contains(p, "\nm4 ") || strings.Contains(p, "%!") {
		t.Errorf("the prompt:\n%s", p)
	}
	if len(*got) != 1 || len(h.mem.writes) != 1 {
		t.Fatalf("%d looked at, %d written", len(*got), len(h.mem.writes))
	}
	c, e := (*got)[0].c, (*got)[0].e
	if c.Audience != "shared" || c.Private == nil || *c.Private || c.Confided == nil || *c.Confided || c.Narrowed ||
		len(c.Said) != 1 || c.Said[0].Writer != "asha" || len(c.Wrote) != 3 {
		t.Errorf("%+v", c)
	}
	if !e.Source.Group || !e.Source.Several || e.Content != h.mem.writes[0].Content {
		t.Errorf("%+v", e)
	}
}

// An answer in a shape nobody asked for costs the batch none of its facts.
func TestAnOddAudienceLosesNoFact(t *testing.T) {
	h, got := asksAudience(t)
	h.says(t, false, `{"ops":[
		{"op":"add","fact":"Fennel ships on Monday.","subject":"Fennel","audience":["people"],"for":"Asha Lind","private":"maybe","confided":null,"lines":3},
		{"op":"add","fact":"The invoice is late.","subject":"Fennel","audience":{"x":1},"lines":"all"},
		{"op":"add","fact":"Asha said thanks.","subject":"Asha"}]}`)
	if len(h.mem.writes) != 3 || len(*got) != 3 {
		t.Fatalf("%d written, %d looked at", len(h.mem.writes), len(*got))
	}
	a, b, none := (*got)[0].c, (*got)[1].c, (*got)[2].c
	if a.Audience != "people" || len(a.For) != 1 || a.Private == nil || !*a.Private || a.Confided != nil || len(a.Said) != 2 {
		t.Errorf("%+v", a) // message 3, and the one it is likest to
	}
	if b.Audience != "" || len(b.Said) != 3 || none.Audience != "" || none.Private != nil || len(none.Said) != 3 {
		t.Errorf("%+v\n%+v", b, none)
	}
	if (*got)[0].e.Source.Several {
		t.Error("a direct chat is kept as one of several people")
	}
}

func TestWhatKarmaxSentIsNobodysWord(t *testing.T) {
	h, got := asksAudience(t)
	h.sent["c1|Noted, thanks."] = true
	h.says(t, true, `{"ops":[{"op":"add","fact":"It was noted.","subject":"Fennel","lines":["m3"]}]}`)
	if c := (*got)[0].c; c.Said[0].Writer != "" || len(c.Wrote) != 2 {
		t.Errorf("%+v", c)
	}
}

func TestACorrectionCarriesWhatItReplaced(t *testing.T) {
	h, got := asksAudience(t)
	h.mem.hits = []memory.SearchResult{{Entry: memory.MemoryEntry{ID: "facts/fennel.md", Content: "Between us, Fennel ships on Friday."}}}
	h.says(t, true, `{"ops":[{"op":"update","memory":1,"fact":"Fennel ships on Monday.","subject":"Fennel","lines":["m1"],"audience":"shared"}]}`)
	if len(*got) != 1 {
		t.Fatalf("%+v", *got)
	}
	c := (*got)[0].c
	if last := c.Said[len(c.Said)-1]; last.Writer != "" || !strings.Contains(last.Text, "Between us") || !c.Narrowed {
		t.Errorf("%+v", c) // the memory was the operator's alone
	}
}

func TestNothingIsAskedOrKeptDifferentlyWithoutIt(t *testing.T) {
	h := newHarness(t, Config{})
	p := h.says(t, true, `{"ops":[{"op":"add","fact":"Fennel ships on Monday.","subject":"Fennel","audience":"shared"}]}`)
	if strings.Contains(p, "Who may know it") || strings.Contains(p, "\nm1 ") {
		t.Errorf("the prompt asks:\n%s", p)
	}
	if len(h.mem.writes) != 1 || h.mem.writes[0].Source.Several {
		t.Errorf("%+v", h.mem.writes)
	}
}

func TestSeveralNeedsThreeKnownPeople(t *testing.T) {
	three := &memory.Room{Members: []string{"me", "asha", "ravi"}}
	for name, c := range map[string]struct {
		chat Chat
		room *memory.Room
		want bool
	}{
		"three":                       {Chat{IsGroup: true}, three, true},
		"no roster's answer":          {Chat{IsGroup: true}, nil, false},
		"a type nobody knows":         {Chat{IsGroup: true, Untyped: true}, three, false},
		"a direct chat":               {Chat{}, three, false},
		"one of them twice":           {Chat{IsGroup: true}, &memory.Room{Members: []string{"me", "asha", "asha", ""}}, false},
		"the operator's two logins":   {Chat{IsGroup: true}, &memory.Room{Members: []string{"me", "me2", "asha"}}, false},
		"three beside a second login": {Chat{IsGroup: true}, &memory.Room{Members: []string{"me", "me2", "asha", "ravi"}}, true},
	} {
		h := newHarness(t, Config{IsOperator: func(id string) bool { return id == "me" || id == "me2" }})
		h.s.src = rosterSource{h.src, c.room}
		if got := h.s.several(context.Background(), c.chat); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	h := newHarness(t, Config{})
	if h.s.several(context.Background(), Chat{IsGroup: true}) {
		t.Error("a source without a roster knows who is there")
	}
}
