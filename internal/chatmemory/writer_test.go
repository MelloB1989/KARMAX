package chatmemory

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// An extracted note says who wrote what it was read from, and nothing else
// about it changes: not what is stored, nor who may read it.
func TestAnExtractedNoteSaysWhoWroteIt(t *testing.T) {
	const zed, group = "222@s.whatsapp.net", "1@g.us"
	theirs := func(id, chat, from string) Message {
		return msg(id, chat, from, "Quinn is moving to another city", t0, false)
	}
	mine := func(id, chat string) Message {
		return msg(id, chat, "", "I am moving to another city", t0.Add(time.Second), true)
	}
	bot := func(chat string) Message {
		return msg("k", chat, "", "sent by the assistant", t0.Add(2*time.Second), true)
	}
	for _, c := range []struct {
		name     string
		chat     string
		msgs     []Message
		writer   string
		operator bool
	}{
		{"a stranger", zed, []Message{theirs("a", zed, zed)}, zed, false},
		{"both", zed, []Message{theirs("a", zed, zed), mine("b", zed)}, zed, false},
		{"the operator to a stranger", zed, []Message{mine("b", zed)}, "", true},
		{"the operator, and KARMAX", zed, []Message{mine("b", zed), bot(zed)}, "", true},
		{"KARMAX alone", zed, []Message{bot(zed)}, "", false},
		{"nobody named", zed, []Message{theirs("a", zed, "")}, "", false},
		{"two others", zed, []Message{theirs("a", zed, zed), msg("c", zed, "333@s.whatsapp.net", "hello", t0.Add(time.Second), false)}, "", false},
		{"a group", group, []Message{theirs("a", group, zed)}, "", false},
		{"a group and the operator", group, []Message{theirs("a", group, zed), mine("b", group)}, "", false},
		{"the operator in a group", group, []Message{mine("b", group)}, "", true},
	} {
		for _, mode := range []string{"", "shadow", "on"} {
			t.Run(c.name+"/"+mode, func(t *testing.T) {
				t.Setenv("KARMAX_MEMORY_FACTCHECK", mode)
				h := newHarness(t, Config{})
				h.sent[c.chat+"|sent by the assistant"] = true
				h.chat(c.chat, "Zed", c.chat == group, c.msgs...)
				h.ask.replies = []string{`{"ops":[{"op":"add","fact":"Quinn is moving to another city.","subject":"Quinn","category":"relationship","importance":"medium"}]}`}
				if _, err := h.s.Tick(context.Background()); err != nil {
					t.Fatal(err)
				}
				if len(h.mem.writes) != 1 {
					t.Fatalf("writes = %d, want 1", len(h.mem.writes))
				}
				got := h.mem.writes[0].Source
				if got.Writer != c.writer || got.WriterOperator != c.operator {
					t.Errorf("written by %q, operator %v; want %q, %v", got.Writer, got.WriterOperator, c.writer, c.operator)
				}
				if got.Group != (c.chat == group) {
					t.Errorf("a group: %v", got.Group)
				}
				before := memory.ChatSource("whatsapp", "", c.chat, "", "", c.msgs[len(c.msgs)-1].At)
				is, err := json.Marshal(got)
				if err != nil {
					t.Fatal(err)
				}
				was, err := json.Marshal(before)
				if err != nil {
					t.Fatal(err)
				}
				if string(is) != string(was) {
					t.Errorf("stored as %s, was %s", is, was)
				}
				before.Group = got.Group // checked above; an asker knows it, see memory.OwnText
				if !reflect.DeepEqual(got.Asker(), before.Asker()) {
					t.Errorf("recalls as %+v, was %+v", got.Asker(), before.Asker())
				}
			})
		}
	}
}
