package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

const wideFill = "The canteen serves lunch from noon and the lift is slow in the morning. "

func wideRig(t *testing.T, texts map[string]memory.Source) (*store.Store, *memory.Manager, func(memory.Asker, string) string) {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(f.StopAll)
	f.UseScopes(memory.ScopesOn)
	m := f.For("a", "a")
	for text, src := range texts {
		if err := m.Write(memory.MemoryEntry{Content: text, Category: "context", Source: src}); err != nil {
			t.Fatal(err)
		}
	}
	return db, m, func(who memory.Asker, q string) string {
		t.Helper()
		res, err := (&memSearchTool{mem: m}).Execute(memory.WithAsker(context.Background(), who), map[string]any{"query": q})
		if err != nil || res.IsError {
			t.Fatalf("%v %s", err, res.Error)
		}
		return fmt.Sprint(res.Output)
	}
}

// Unset, a result is its first 260 characters, as before; on, the answer late
// in the text is there, and the whole is no more than searchWideMore longer.
func TestMemSearchWide(t *testing.T) {
	texts := map[string]memory.Source{}
	for i := range 10 {
		texts[fmt.Sprintf("Kite note %d. %s The Kite launch %d is on 14 March 2027. %s", i, strings.Repeat(wideFill, 12), i, strings.Repeat(wideFill, 12))] = memory.Internal("app")
	}
	_, m, read := wideRig(t, texts)
	const q = "Kite launch"
	res, err := m.As(memory.TheOperator).Search(context.Background(), memory.Query{Text: q, TopK: 12})
	if err != nil || len(res) != 10 {
		t.Fatal(err, len(res))
	}
	var today strings.Builder
	for _, r := range res {
		fmt.Fprintf(&today, "- [org | stored %s] (%.0f%%) %s…\n", humanAge(r.Entry.CreatedAt), r.Score*100, strings.TrimSpace(strings.ReplaceAll(r.Entry.Content, "\n", " "))[:260])
	}
	off := read(memory.TheOperator, q)
	// How well a result matches falls with its age, so it may differ by the read.
	score := regexp.MustCompile(`\(\d+%\)`)
	if score.ReplaceAllString(off, "") != score.ReplaceAllString(today.String(), "") {
		t.Errorf("unset:\n%s\nnot\n%s", off, today.String())
	}
	t.Setenv("KARMAX_MEMORY_SEARCH_WIDE", "on")
	on := read(memory.TheOperator, q)
	if n := strings.Count(on, "is on 14 March 2027"); n != 10 {
		t.Errorf("%d answers of 10 in %s", n, on)
	}
	if more := len(on) - len(off); more <= 0 || more > searchWideMore {
		t.Errorf("%d longer", more)
	}
	for i, l := range strings.Split(strings.TrimSpace(on), "\n- ") {
		text, _, _ := strings.Cut(l[strings.Index(l, "%) ")+3:], "\n")
		if most := map[bool]int{true: searchWideChars, false: searchChars}[i < searchWideFirst]; len(text) > most {
			t.Errorf("result %d has %d characters", i+1, len(text))
		}
	}
}

// The line of a cut result names a call that does read it whole, and there is
// none where that call would not.
func TestMemSearchWideSaysHowToReadItWhole(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SEARCH_WIDE", "on")
	long := "Kite note. " + strings.Repeat(wideFill, 15) + "The last word is xylophone."
	db, m, read := wideRig(t, map[string]memory.Source{long: memory.Internal("app"), "Kite is short.": memory.Internal("app")})
	if got := read(memory.TheOperator, "Kite"); strings.Contains(got, "(cut; whole: ") {
		t.Errorf("not in the index yet: %s", got)
	}
	res, err := m.As(memory.TheOperator).Search(context.Background(), memory.Query{Text: "Kite", TopK: 5})
	if err != nil {
		t.Fatal(err)
	}
	var nodes []store.PageIndexNode // as the manager's own rebuild writes them
	for _, x := range res {
		nodes = append(nodes, store.PageIndexNode{ID: x.Entry.ID, Namespace: "a", NodeID: x.Entry.ID, Title: "Kite", SearchText: "Kite " + x.Entry.Content})
	}
	if err := db.SavePageIndexNodes("a", nodes); err != nil {
		t.Fatal(err)
	}
	got := read(memory.TheOperator, "Kite")
	if first, _, _ := strings.Cut(got, "\n- "); strings.Count(first, "(cut; whole: ") != 1 { // the index's own copies follow
		t.Fatalf("%s", got)
	}
	_, id, _ := strings.Cut(got, `tree_navigate node_id="`)
	id, _, _ = strings.Cut(id, `"`)
	opened, err := (&treeNavigateTool{mem: m}).Execute(memory.WithAsker(context.Background(), memory.TheOperator), map[string]any{"node_id": id})
	if err != nil || !strings.Contains(fmt.Sprint(opened.Output), "xylophone") {
		t.Errorf("%s reads %v, %v", id, opened.Output, err)
	}
	r := memory.SearchResult{Entry: memory.MemoryEntry{ID: "facts/people/meera.md", Content: long}}
	if _, whole := (&memSearchTool{mem: m}).wide(m.As(memory.TheOperator), m, r, "Kite", 1); whole != "" {
		t.Errorf("a file the tool cannot open: %q", whole)
	}
}

// Break: more of a text is shown, and to nobody more than they may read.
func TestMemSearchWideKeepsTheRule(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SEARCH_WIDE", "on")
	chat := memory.ChatSource("whatsapp", "main", "team@g.us", "", "", time.Now())
	long := func(end string) string { return "Harbour review note. " + strings.Repeat(wideFill, 12) + end }
	_, _, read := wideRig(t, map[string]memory.Source{
		long("The harbour review found a private matter."): memory.Internal("me"),
		long("The harbour review is on Friday."):           chat,
	})
	stranger := memory.ChatSource("whatsapp", "main", "else@g.us", "", "", time.Now()).Asker()
	for name, c := range map[string]struct {
		who             memory.Asker
		private, friday bool
	}{
		"the operator": {memory.TheOperator, true, true},
		"a member":     {chat.Asker(), false, true},
		"a stranger":   {stranger, false, false},
		"nobody":       {memory.Asker{}, false, false},
	} {
		got := read(c.who, "harbour review")
		if strings.Contains(got, "private") != c.private || strings.Contains(got, "Friday") != c.friday {
			t.Errorf("%s reads %s", name, got)
		}
		if !c.who.Operator && strings.Contains(got, "tree_navigate") {
			t.Errorf("%s is told of a tool that is closed to them: %s", name, got)
		}
	}
}

// The lines beside a memory stay whole and take none of its room.
func TestMemSearchWideKeepsLiveLines(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_LIVE", "1")
	_, m, _ := wideRig(t, nil)
	const line = "[Now, from KARMAX's own record, newer than the memory below: PR 41 is merged (KARMAX).]"
	r := memory.SearchResult{Entry: memory.MemoryEntry{ID: "x", Content: line + "\n" + strings.Repeat(wideFill, 20) + "Kite launches in May."}}
	got, _ := (&memSearchTool{mem: m}).wide(m.As(memory.TheOperator), m, r, "Kite", 4)
	if !strings.HasPrefix(got, line+" ") || !strings.Contains(got, "Kite launches") || len(got) > len(line)+1+searchChars {
		t.Errorf("%d: %q", len(got), got)
	}
}
