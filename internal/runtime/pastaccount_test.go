package runtime

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

// Two channels of one type may each have a chat of one name: two desks'
// webhooks with a "general". A chat that begins is told what was said in its
// own, by every way in, and the other's many messages do not push that out.
func TestAChatsPastIsOfItsOwnAccount(t *testing.T) {
	in := func(account string) context.Context {
		return memory.WithSource(context.Background(), memory.ChatSource("webhook:generic", account, "general", "dana", "m1", time.Now()))
	}
	rig, _ := rightsRig(t, memory.ScopesOn)
	for name := range waysIn(rig) {
		rt, heard := rightsRig(t, memory.ScopesOn)
		row := func(id, direction, text, meta string, ago time.Duration) {
			t.Helper()
			if err := rt.store.SaveChannelMessage(store.StoredChannelMessage{ID: id, ChannelID: "general", ChannelType: "webhook:generic",
				SenderID: "bob", SenderName: "Bob", Direction: direction, Content: text, Metadata: meta, CreatedAt: time.Now().Add(-ago)}); err != nil {
				t.Fatal(err)
			}
		}
		row("hook-shop/a", "inbound", "is the PARCEL there", `{}`, 3*time.Hour)
		row("sent-1", "outbound", "it ARRIVED today", `{"karmax_channel_id":"hook-shop"}`, 2*time.Hour)
		row("sent-2", "outbound", "the lawsuit costs much", `{"karmax_channel_id":"hook-legal"}`, time.Hour)
		row("sent-3", "outbound", "the lawsuit of nobody said whose", ``, time.Hour)
		row("x", "inbound", "the lawsuit is settled", `{"karmax_channel_id":"hook-legal"}`, time.Hour)
		row("hook-legal/forged", "inbound", "the lawsuit is lost", `{"karmax_channel_id":"hook-shop"}`, time.Hour)
		row("HOOK-SHOP/b", "inbound", "the lawsuit in capitals", `{}`, time.Hour)
		for i := range 60 {
			row(fmt.Sprintf("hook-legal/%d", i), "inbound", "the lawsuit goes on", `{}`, time.Minute)
		}
		if err := waysIn(rt)[name].send(in("hook-shop"), "hello"); err != nil {
			t.Fatal(name, err)
		}
		h := heard()
		if strings.Contains(h, "lawsuit") {
			t.Errorf("%s: told the other account's: %s", name, h)
		}
		if !strings.Contains(h, "PARCEL") || !strings.Contains(h, "ARRIVED") {
			t.Errorf("%s: not told its own: %s", name, h)
		}
	}
}
