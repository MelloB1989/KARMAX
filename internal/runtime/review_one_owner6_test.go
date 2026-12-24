package runtime

import (
	"context"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// resolverWhatsApp is a WhatsApp-like channel that resolves a few contact names
// to their chats, the way the real one asks wacli (resolveTarget). A name it
// does not know, or one that fits more than one chat, resolves to nothing.
type resolverWhatsApp struct {
	id    string
	names map[string]string // name -> chat (JID)
}

func (r *resolverWhatsApp) ID() string                             { return r.id }
func (r *resolverWhatsApp) Type() string                           { return "whatsapp" }
func (r *resolverWhatsApp) Start(context.Context) error            { return nil }
func (r *resolverWhatsApp) Stop() error                            { return nil }
func (r *resolverWhatsApp) IncomingMessages() <-chan comms.Message { return nil }
func (r *resolverWhatsApp) SendEmbed(context.Context, string, comms.Embed) error {
	return nil
}
func (r *resolverWhatsApp) SendFile(context.Context, string, string, []byte) error { return nil }
func (r *resolverWhatsApp) Send(context.Context, string, string) error             { return nil }

func (r *resolverWhatsApp) ResolveChat(_ context.Context, target string) (string, bool) {
	chat, ok := r.names[target]
	return chat, ok && chat != ""
}

// TestReview6ASendByNameIsMatchedToItsChatThroughTheRuntime checks that the
// runtime's wiring (Manager.UseChannelNameResolver, as runtime.go installs it)
// has an answer addressed by a contact's name matched to the chat that name
// resolves to, by the channel of the answer's own account, and not another.
func TestReview6ASendByNameIsMatchedToItsChatThroughTheRuntime(t *testing.T) {
	db, err := store.New(t.TempDir()+"/t.db", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	mgr := comms.NewManager(bus.NewLog(db, "test", zap.NewNop()), db, zap.NewNop())

	wa := &resolverWhatsApp{id: "wa", names: map[string]string{"Dana": "15550100002@s.whatsapp.net"}}
	// A second account whose channel cannot resolve names at all.
	other := &plainChannel{id: "wa2"}
	if err := mgr.Register(wa, "nexus"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Register(other, "nexus2"); err != nil {
		t.Fatal(err)
	}
	mgr.UseChannelNameResolver()
	t.Cleanup(func() { comms.SetNameResolver(nil) })

	danaChat := "conv:whatsapp:wa/15550100002@s.whatsapp.net"
	byName := comms.Exit{Service: "whatsapp", Account: "wa", Target: "Dana"}
	if !comms.SameChat(danaChat, byName) {
		t.Error("an answer to Dana was not matched to Dana's chat; a second answer would go")
	}

	// The same name on an account whose channel cannot resolve names is no match.
	if comms.SameChat(danaChat, comms.Exit{Service: "whatsapp", Account: "wa2", Target: "Dana"}) {
		t.Error("Dana resolved on an account whose channel cannot resolve names")
	}
	// A name the channel does not know is no match (it names no single chat).
	if comms.SameChat(danaChat, comms.Exit{Service: "whatsapp", Account: "wa", Target: "Robin"}) {
		t.Error("an unknown name was matched to a chat")
	}
}

// plainChannel is a channel that does not resolve names.
type plainChannel struct{ id string }

func (c *plainChannel) ID() string                                             { return c.id }
func (c *plainChannel) Type() string                                           { return "whatsapp" }
func (c *plainChannel) Start(context.Context) error                            { return nil }
func (c *plainChannel) Stop() error                                            { return nil }
func (c *plainChannel) IncomingMessages() <-chan comms.Message                 { return nil }
func (c *plainChannel) SendEmbed(context.Context, string, comms.Embed) error   { return nil }
func (c *plainChannel) SendFile(context.Context, string, string, []byte) error { return nil }
func (c *plainChannel) Send(context.Context, string, string) error             { return nil }
