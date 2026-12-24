package commstest

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"go.uber.org/zap"
)

// ThreadProbe is a harness that hands the suite a channel over a fake
// provider, and reports the provider's thread each post landed in.
type ThreadProbe interface {
	// ThreadChannel is a channel whose posts landed reports; it is the
	// thread each post went to, in the provider's words.
	ThreadChannel(t *testing.T) (ch comms.Channel, landed func() []string)
	// ThreadOf is the provider's name for the item's thread.
	ThreadOf(it Item) string
}

// A reply to a message in a thread goes to that thread.
func checkThreadReply(t *testing.T, h Harness) {
	p, ok := h.(ThreadProbe)
	if !ok {
		t.Fatal("declared supported, but the harness cannot post (ThreadProbe)")
	}
	it := Item{Account: "acct-a", Chat: "chat-1", ID: "t1", Thread: "th-1", Sender: "p1", Text: "where?", Audience: comms.AudienceGroup, Mention: true}
	c, _ := h.(ChatPipe)
	if c == nil {
		t.Fatal("declared supported, but the harness hands over no message (ChatPipe)")
	}
	msg := chatMessage(t, c, it)
	if msg.ReplyToID == "" {
		t.Fatal("a message in a thread does not name its thread")
	}
	r := newRig(t)
	ch, landed := p.ThreadChannel(t)
	mgr := comms.NewManager(r.bus, r.st, zap.NewNop())
	if err := mgr.Register(ch, "agent"); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.PostThread(context.Background(), ch.ID(), msg.ChannelID, msg.ReplyToID, "here"); err != nil {
		t.Fatalf("reply: %v", err)
	}
	got := landed()
	if len(got) != 1 || got[0] != p.ThreadOf(it) {
		t.Fatalf("reply landed in %v, want thread %q", got, p.ThreadOf(it))
	}
	// A thread KARMAX starts itself: a second post under the id it returned
	// lands in that same thread.
	started, err := mgr.PostThread(context.Background(), ch.ID(), msg.ChannelID, "", "a new topic")
	if err != nil {
		t.Fatalf("start a thread: %v", err)
	}
	if started == "" {
		return // the provider names no thread for a new post; nothing to follow
	}
	if _, err := mgr.PostThread(context.Background(), ch.ID(), msg.ChannelID, started, "more on it"); err != nil {
		t.Fatalf("post in the started thread: %v", err)
	}
	if got := landed(); len(got) != 3 || got[1] != got[2] {
		t.Fatalf("posts in a thread KARMAX started landed in %v, want the last two in one thread", got)
	}
}
