package runtime

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sources/googleacct"
	"go.uber.org/zap"
)

// oneGroup is a WhatsApp group in which a colleague wrote one message.
type oneGroup struct {
	chatmemory.Source
	at time.Time
}

func (g oneGroup) Chats(context.Context) ([]chatmemory.Chat, error) {
	return []chatmemory.Chat{{ID: "1@g.us", Name: "Fennel", IsGroup: true, LastMessageAt: g.at}}, nil
}

func (g oneGroup) Messages(context.Context, chatmemory.Chat, chatmemory.Cursor, int) ([]chatmemory.Message, error) {
	return []chatmemory.Message{{ID: "m1", Sender: "15550003333@s.whatsapp.net", SenderName: "Asha", Content: "The Fennel project ships on Monday.", At: g.at}}, nil
}

type keptNotes struct {
	chatmemory.Memory
	sources []memory.Source
}

func (k *keptNotes) Recall(context.Context, memory.Query, memory.Asker) (memory.Recalled, error) {
	return memory.Recalled{}, nil
}

func (k *keptNotes) Write(e memory.MemoryEntry) error {
	k.sources = append(k.sources, e.Source)
	return nil
}

type noCursors map[string]chatmemory.Cursor

func (c noCursors) Get(id string) (chatmemory.Cursor, bool, error) { v, ok := c[id]; return v, ok, nil }
func (c noCursors) Set(id string, v chatmemory.Cursor) error       { c[id] = v; return nil }

// KARMAX may have a WhatsApp number of its own. In a group with it, the
// operator and one colleague are still two people.
func TestReviewTheAssistantsNumberIsNobody(t *testing.T) {
	const operator, assistant = "15550001111@s.whatsapp.net", "15550002222@s.whatsapp.net"
	who := identity.New("Quinn", []string{operator})
	who.SetLinked(assistant)
	var fail error
	m, _, _ := suggester(t, &fail)
	m.setRoster("whatsapp", func(chatmemory.Chat) comms.Roster {
		return membersOf{People: []string{operator, assistant, "15550003333@s.whatsapp.net"}}
	})
	now, notes := time.Now(), &keptNotes{}
	cfg := chatmemory.Config{Name: "whatsapp-memory", Service: "WhatsApp", Tag: "whatsapp", Operator: "Quinn", Since: now.Add(-time.Hour), Location: time.UTC,
		OperatorIDs: []string{operator}, IsOperator: who.IsOperator}
	m.tune(&cfg, func(chatmemory.Chat) string { return "acme" })
	s := chatmemory.New(cfg, m.withRoster("whatsapp", oneGroup{at: now.Add(-10 * time.Minute)}), notes, noCursors{},
		func(chatmemory.Chat, string, time.Time) bool { return false },
		func(context.Context, string) (string, error) {
			return `{"ops":[{"op":"add","fact":"The Fennel project ships on Monday.","subject":"Fennel","lines":["m1"],"audience":"shared"}]}`, nil
		}, zap.NewNop())
	if _, err := s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(notes.sources) != 1 || notes.sources[0].Several {
		t.Errorf("%+v, want one note, not of several", notes.sources)
	}
}

// The operator's account whose Chat is not read, here for want of the grant,
// can be in a space too, and nobody can say which member it is.
func TestReviewALoginThatIsNotReadIsNotForgotten(t *testing.T) {
	host := &googleacct.Host{Gog: "gog", GwsDirs: func() []string { return nil }, Run: func(_ context.Context, _ []string, _ string, args ...string) ([]byte, []byte, int, error) {
		if a := strings.Join(args, " "); strings.Contains(a, "auth list") {
			return []byte(`{"accounts":[{"email":"quinn@example.org","services":["chat"],"auth":"oauth"},{"email":"quinn@example.net","services":["calendar"],"auth":"oauth"}]}`), nil, 0, nil
		}
		return []byte(`{"person":{"resourceName":"people/100","names":[{"displayName":"Quinn"}]}}`), nil, 0, nil
	}}
	g := &googleSources{client: googleacct.NewClient(host, time.UTC)}
	src := g.chatMemorySource(zap.NewNop()).(interface {
		Own(context.Context) ([]string, bool)
	})
	if n := len(host.Accounts(context.Background()).Accounts); n != 2 {
		t.Fatalf("%d accounts", n)
	}
	if own, known := src.Own(context.Background()); known {
		t.Errorf("one of two logins is left out, and yet these are all of them: %v", own)
	}
}
