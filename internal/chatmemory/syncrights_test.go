package chatmemory

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// What somebody writes in a chat goes to the sync's model, so the sync has the
// rights of that chat and no more: its model is not shown the operator's private
// facts or another chat's, and what it says of them changes none. The operator's
// chat with themselves may change everything.
func TestTheSyncChangesWhatItsChatMayChange(t *testing.T) {
	const operator, member = "910000000001", "910000000002"
	private := memory.ChatSource("whatsapp", "", operator+"@s.whatsapp.net", operator, "m", time.Now())
	private.Operator, private.Direct, private.Audience = true, true, memory.AudienceOperator
	facts := map[string]memory.Source{
		"the operator's": private,
		"another chat's": memory.ChatSource("whatsapp", "", "910000000003@s.whatsapp.net", "910000000003", "m", time.Now()),
		"the chat's own": memory.ChatSource("whatsapp", "", member+"@s.whatsapp.net", member, "m", time.Now()),
	}
	for name, scopes := range map[string]memory.Scoping{"off": memory.ScopesOff, "shadow": memory.ScopesShadow, "count": memory.ScopesCount, "on": memory.ScopesOn} {
		for _, op := range []string{"forget", "update"} {
			for whose, from := range facts {
				for _, chat := range []string{member, operator} {
					t.Run(fmt.Sprintf("scopes %s, %s of %s in the chat of %s", name, op, whose, chat), func(t *testing.T) {
						f, m, s := realMemory(t)
						f.UseScopes(scopes)
						s.operators[operator] = true
						keep(t, m, paid, from)
						asked := ""
						s.ask = func(_ context.Context, prompt string) (string, error) {
							asked = prompt
							return `{"ops":[{"op":"` + op + `","memory":1,"fact":"The new hire starts in Pune.","subject":"hire"}]}`, nil
						}
						msg := Message{ID: "m1", Sender: chat + "@s.whatsapp.net", Content: "Priya", At: time.Now()}
						var res Result
						if err := s.extract(context.Background(), Chat{ID: chat + "@s.whatsapp.net"}, []Message{msg}, []string{msg.Content}, time.Now(), &res); err != nil {
							t.Fatal(err)
						}
						f.UseScopes(memory.ScopesOff)
						left, err := m.Recall(context.Background(), memory.Query{Text: paid, TopK: 5}, memory.TheOperator)
						if err != nil {
							t.Fatal(err)
						}
						shown := strings.Contains(asked, "90k")
						if gone := !strings.Contains(fmt.Sprint(left.Results), "90k"); gone != (shown && (chat == operator || whose == "the chat's own")) {
							t.Errorf("gone %v, shown %v", gone, shown)
						}
						// With scopes on, what the operator's chat is shown is for Recall to say.
						want := chat == member && whose == "the chat's own" || chat == operator
						if shown != want && (chat == member || scopes != memory.ScopesOn) {
							t.Errorf("shown to the model %v, want %v", shown, want)
						}
					})
				}
			}
		}
	}
}
