package builtin

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/toolscope"
	"go.uber.org/zap"
)

func TestAFactIsFiledWithItsDateAndSource(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_RECONCILE", "")
	r := writesOn(t, false)
	own := memory.WithOwnToken(context.Background())
	say := func(ctx context.Context, more map[string]any) (memory.Source, memory.Date, error) {
		in := map[string]any{"content": "Kestrel is in Go.", "category": "project"}
		for k, v := range more {
			in[k] = v
		}
		return r.ingest.given(ctx, in)
	}

	src, about, err := say(own, map[string]any{"date": "2026-03-02", "source_channel": "Slack", "source_chat": "C1"})
	if want := memory.ChatSource("slack", "", "C1", "", "", about.At); err != nil || src.Conversation != want.Conversation || src.Audience != want.Audience || src.Operator {
		t.Errorf("a chat's source is %+v, %v", src, err)
	}
	if src.Writer != "C1" {
		t.Errorf("the chat is with %q", src.Writer)
	}
	if !about.Day || about.At.Format(time.DateOnly) != "2026-03-02" {
		t.Errorf("it is about %+v", about)
	}
	src, _, err = say(own, map[string]any{"source_channel": "claude-code", "source_chat": "s-1", "source_dir": "/home/op/code"})
	if err != nil || !src.Operator || src.Audience != memory.AudienceOperator || src.Conversation != "claude-code:s-1" {
		t.Errorf("a session's source is %+v, %v", src, err)
	}
	if src.Writer != "" {
		t.Errorf("a session is with %q", src.Writer)
	}

	// Without them it is the turn's own.
	turn := memory.ChatSource("slack", "", "C9", "U9", "m9", time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	src, about, err = say(memory.WithSource(context.Background(), turn), nil)
	if err != nil || src.Chat != "C9" || !about.At.Equal(turn.At) || about.Day {
		t.Errorf("a turn's fact is from %+v about %+v, %v", src, about, err)
	}

	for name, bad := range map[string]map[string]any{
		"no date":            {"date": "last week"},
		"no such day":        {"date": "2026-02-30"},
		"not text":           {"date": 20260302},
		"two dates":          {"date": "2026-03-02", "occurred_at": "2026-03-02"},
		"no channel":         {"source_chat": "C1"},
		"the review page's":  {"source_channel": " Correction "},
		"a chat's directory": {"source_channel": "slack", "source_dir": "/home/op/code"},
		"a relative path":    {"source_channel": "claude-code", "source_dir": "code"},
	} {
		if _, _, err := say(own, bad); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestOnlyTheOwnTokenGivesASource(t *testing.T) {
	r := writesOn(t, false)
	stranger := memory.ChatSource("slack", "", "C9", "U9", "m9", time.Now())
	operator := memory.Source{Channel: "whatsapp", Operator: true, Chat: "me"}
	for name, ctx := range map[string]context.Context{
		"nobody known":        context.Background(),
		"a stranger's turn":   memory.WithSource(context.Background(), stranger),
		"the operator's turn": memory.WithSource(context.Background(), operator),
	} {
		for arg, v := range map[string]string{"source_channel": "slack", "source_chat": "C1", "source_dir": "/home/op/code"} {
			res, err := r.ingest.Execute(ctx, map[string]any{"content": "Kestrel is in Go.", "category": "project", arg: v})
			if err != nil || !res.IsError || !strings.Contains(res.Error, "own token") {
				t.Errorf("%s gave %s: %v %v %v", name, arg, res.Output, res.Error, err)
			}
		}
	}
	if got, _ := r.m.SearchSemantic("Kestrel", 5); len(got) != 0 {
		t.Errorf("it was filed: %+v", got)
	}
	toolscope.Set(toolscope.Rules{People: true})
	t.Cleanup(func() { toolscope.Set(toolscope.Rules{}) })
	who := stranger.Asker()
	in := map[string]any{"content": "x", "category": "project", "source_channel": "slack"}
	if why := toolscope.RefuseCall(memory.WithAsker(context.Background(), who), false, "memory.ingest", in); why == "" {
		t.Error("a session for somebody else may give a source")
	}
}

func TestCorrectRefusesAWrongDate(t *testing.T) {
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := memory.NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(f.StopAll)
	if err := db.AddMemoryEntry(store.StoredMemoryEntry{ID: "a", Namespace: "agent", Content: "Kestrel ships on Friday."}, nil, nil); err != nil {
		t.Fatal(err)
	}
	tool := &MemoryCorrectTool{Store: db, MemoryMgr: f.For("agent", "agent"), AgentID: "agent"}
	for _, date := range []any{"soon", "2026-02-30", "", 5.0} {
		res, err := tool.Execute(context.Background(), map[string]any{"id": "a", "content": "Kestrel ships on Monday.", "date": date})
		if err != nil || !res.IsError || !strings.Contains(res.Error, "date") {
			t.Errorf("%v: %v %v %v", date, res.Output, res.Error, err)
		}
	}
	if got, err := db.ListMemoryEntries("agent", 5); err != nil || len(got) != 1 || got[0].Content != "Kestrel ships on Friday." {
		t.Errorf("the note is %+v, %v", got, err)
	}
}

// In the direct chat of somebody known, a first name of the operator is theirs,
// and who the chat is with changes neither what is stored nor who may read it.
func TestAGivenChatSaysWhoItIsWith(t *testing.T) {
	r := writesOn(t, false)
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	p, err := db.CreatePerson(store.Person{Name: "Omar Haddad"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.LinkHandle(store.PersonHandle{PersonID: p.ID, Channel: "whatsapp", ID: "omar@s.whatsapp.net", Verified: "test"}); err != nil {
		t.Fatal(err)
	}
	reg := &memory.StoreSubjects{DB: db, People: memory.StoreRegister{DB: db}, Operator: []string{"Quinn"}}
	for chat, want := range map[string]bool{"omar@s.whatsapp.net": true, "zed@s.whatsapp.net": false, "1@g.us": false} {
		src, about, err := r.ingest.given(memory.WithOwnToken(context.Background()), map[string]any{"source_channel": "whatsapp", "source_chat": chat, "date": "2026-03-02"})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := reg.Person(memory.MemoryEntry{Content: "Quinn moves in May.", Source: src}, "Quinn"); ok != want {
			t.Errorf("%s: names the operator %v, want %v", chat, ok, want)
		}
		before := memory.ChatSource("whatsapp", "", chat, "", "", about.At)
		is, _ := json.Marshal(src)
		was, _ := json.Marshal(before)
		if string(is) != string(was) || !reflect.DeepEqual(src.Asker(), before.Asker()) {
			t.Errorf("%s: stored as %s, was %s", chat, is, was)
		}
	}
}

// A turn in a group that saves again what it was shown of a direct chat.
func TestIngestFollowsWhatTheTurnWasShown(t *testing.T) {
	r := writesOn(t, false)
	direct := memory.ChatSource("slack", "work", "D1", "U1", "m", time.Now())
	if err := r.m.Write(memory.MemoryEntry{Role: "system", Content: "Kestrel ships on Friday.", Category: "project", Source: direct}); err != nil {
		t.Fatal(err)
	}
	group := memory.ChatSource("whatsapp", "work", "1@g.us", "U1", "m", time.Now())
	saved := func(ctx context.Context, content string) memory.Source {
		r.save(t, ctx, map[string]any{"content": content, "category": "project"})
		all, err := r.m.As(memory.TheOperator).Survey(context.Background(), 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range all {
			if strings.Contains(e.Content, content) {
				return r.m.SourceOfFacts([]string{e.ID})
			}
		}
		t.Fatalf("%q was not saved", content)
		return memory.Source{}
	}
	ctx := memory.WithSource(memory.InTurn(context.Background(), new(memory.Turn)), group)
	if s := saved(ctx, "Heron is written in Go."); s.Apart || s.Unsure {
		t.Errorf("nothing was shown yet: %+v", s)
	}
	if got, err := r.m.As(memory.TheOperator).Search(ctx, memory.Query{Text: "Kestrel", TopK: 5, Exact: true}); err != nil || len(got) == 0 {
		t.Fatal(got, err)
	}
	if s := saved(ctx, "The release of Kestrel is at the end of the week."); !s.Apart {
		t.Errorf("what a direct chat said is a group's now: %+v", s)
	}
}
