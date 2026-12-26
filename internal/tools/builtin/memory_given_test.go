package builtin

import (
	"context"
	"path/filepath"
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
	if !about.Day || about.At.Format(time.DateOnly) != "2026-03-02" {
		t.Errorf("it is about %+v", about)
	}
	src, _, err = say(own, map[string]any{"source_channel": "claude-code", "source_chat": "s-1", "source_dir": "/home/op/code"})
	if err != nil || !src.Operator || src.Audience != memory.AudienceOperator || src.Conversation != "claude-code:s-1" {
		t.Errorf("a session's source is %+v, %v", src, err)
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
