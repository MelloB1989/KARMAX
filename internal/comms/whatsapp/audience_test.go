package whatsapp

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
)

// Every WhatsApp message says who can read its chat and whether it speaks to
// KARMAX: a direct chat always does, a group only when KARMAX is mentioned or
// answered.
func TestAWhatsAppMessageSaysItsAudienceAndWhetherItSpeaksToUs(t *testing.T) {
	cases := []struct {
		name, body string
		audience   comms.Audience
		addressed  bool
	}{
		{"dm", `{"event":"incoming_message","payload":{"chat":{"jid":"15550009999@s.whatsapp.net"},
			"message":{"id":"d1","chat_jid":"15550009999@s.whatsapp.net","sender_jid":"15550009999@s.whatsapp.net","content":"hi"}}}`,
			comms.AudienceDM, true},
		{"group", `{"event":"incoming_message","payload":{"chat":{"jid":"120363000000000002@g.us","is_group":true},
			"message":{"id":"g1","chat_jid":"120363000000000002@g.us","sender_jid":"15550009999@s.whatsapp.net","content":"hi all"}}}`,
			comms.AudienceGroup, false},
		{"group mention", `{"event":"incoming_message","payload":{"chat":{"jid":"120363000000000002@g.us","is_group":true},
			"message":{"id":"g2","chat_jid":"120363000000000002@g.us","sender_jid":"15550009999@s.whatsapp.net","content":"@bot hi","mentions_me":true}}}`,
			comms.AudienceGroup, true},
		{"group reply", `{"event":"incoming_message","payload":{"chat":{"jid":"120363000000000002@g.us","is_group":true},
			"message":{"id":"g3","chat_jid":"120363000000000002@g.us","sender_jid":"15550009999@s.whatsapp.net","content":"yes","quoted_is_from_me":true}}}`,
			comms.AudienceGroup, true},
		{"broadcast", `{"event":"incoming_message","payload":{"chat":{"jid":"120363000000000003@newsletter"},
			"message":{"id":"n1","chat_jid":"120363000000000003@newsletter","sender_jid":"120363000000000003@newsletter","content":"news"}}}`,
			comms.AudienceUnknown, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := channelFor(t)
			m := route(t, w, c.body)
			if m.Audience != c.audience || m.AddressedToUs != c.addressed {
				t.Fatalf("audience %q addressed %v, want %q %v", m.Audience, m.AddressedToUs, c.audience, c.addressed)
			}
		})
	}
}
