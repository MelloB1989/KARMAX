package circle

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
)

// Two chats never share a session: ids that differ only in case, in unicode
// form or past the readable length keep their own keys; the channel's case
// does not make two.
func TestTwoChatsNeverShareASession(t *testing.T) {
	key := func(channel, id string) string {
		return Of(memory.Source{Channel: channel, Conversation: bus.Conversation{Channel: channel, ID: id}.Key()}, "group", false).Key()
	}
	long := "T1/C-" + string(make([]byte, 0))
	for i := 0; i < 80; i++ {
		long += "a"
	}
	pairs := [][2][2]string{
		{{"slack", "T1/Cabc"}, {"slack", "T1/CABC"}},
		{{"slack", "T1/café"}, {"slack", "T1/cafe\u0301"}},
		{{"slack", long + "1"}, {"slack", long + "2"}},
		{{"slack", "T1/C1"}, {"gchat", "T1/C1"}},
		{{"whatsapp", "acct/123@g.us"}, {"whatsapp", "acct2/123@g.us"}},
	}
	for _, p := range pairs {
		if a, b := key(p[0][0], p[0][1]), key(p[1][0], p[1][1]); a == b {
			t.Errorf("%v and %v share %q", p[0], p[1], a)
		}
	}
	if key("Slack", "T1/C1") != key("slack", "T1/C1") {
		t.Error("the channel's case makes two sessions of one chat")
	}
	if k := (Circle{Kind: Unknown}).Key(); k != "" {
		t.Errorf("nobody's circle has a key %q", k)
	}
}

// A chat's circle follows what the chat is now: a direct chat that becomes a
// group is another session, so what the person said alone is never read to
// the group.
func TestADirectChatThatBecomesAGroupIsAnotherSession(t *testing.T) {
	src := memory.Source{Channel: "whatsapp", Conversation: "conv:whatsapp:acct/123"}
	if Of(src, "dm", false).Key() == Of(src, "group", false).Key() {
		t.Error("the direct chat's session is the group's")
	}
}

// A loop's run that names no chat is nobody's: what makes one the operator's is
// said by whoever starts it (Own), never by saying nothing.
func TestALoopRunThatNamesNobodyIsNobodys(t *testing.T) {
	if c := FromSource(t.Context()); c.Kind != Unknown {
		t.Errorf("a run with no source is %s", c.Kind)
	}
	ctx := memory.WithSource(t.Context(), memory.Source{Channel: "slack", Person: "U1"})
	if c := FromSource(ctx); c.Kind != Unknown {
		t.Errorf("a run from a source naming no chat is %s", c.Kind)
	}
}
