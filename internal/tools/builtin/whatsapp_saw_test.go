package builtin

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/tools"
)

func TestAReadChatIsNotedForTheTurn(t *testing.T) {
	group := memory.ChatSource("whatsapp", "wa", "1@g.us", "u", "m", time.Now())
	for name, x := range map[string]struct {
		out           string
		in            map[string]any
		apart, unsure bool
	}{
		"its own group":       {`[{"chat_jid":"1@g.us","text":"a"}]`, nil, false, false},
		"a direct chat":       {`[{"chat_jid":"1@g.us","text":"a"},{"chat_jid":"1555@s.whatsapp.net","text":"b"}]`, nil, true, false},
		"another group":       {`{"messages":[{"chat_jid":"2@g.us","text":"a"}]}`, nil, false, true},
		"one that is unnamed": {`[{"text":"a"}]`, nil, false, true},
		"no JSON":             {`hello`, nil, false, true},
		"the list of chats":   {`[{"jid":"1555@s.whatsapp.net"}]`, map[string]any{"list_chats": true}, false, true},
	} {
		bin := filepath.Join(t.TempDir(), "wacli")
		if err := os.WriteFile(bin, []byte("#!/bin/sh\ncat <<'X'\n"+x.out+"\nX\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		ctx := memory.InTurn(memory.WithSource(context.Background(), group), new(memory.Turn))
		if res, err := tools.Run(ctx, &WhatsAppReadTool{WacliPath: bin}, x.in); err != nil || res.IsError {
			t.Fatalf("%s: %+v %v", name, res, err)
		}
		if s := group.AfterTurn(ctx); s.Apart != x.apart || s.Unsure != x.unsure {
			t.Errorf("%s: %+v", name, s)
		}
	}
}
