package whatsapp

import "testing"

// A reply names the message it quotes by the id that message was stored
// under, so routing can follow it; a message quoting nothing names none.
func TestAQuotedReplyNamesTheMessageItQuotes(t *testing.T) {
	w := channelFor(t)
	m := route(t, w, `{"event":"incoming_message","payload":{"chat":{"jid":"15550009999@s.whatsapp.net"},
		"message":{"id":"r2","chat_jid":"15550009999@s.whatsapp.net","sender_jid":"15550009999@s.whatsapp.net",
		"content":"yes","quoted_id":"q1"}}}`)
	if want := messageKey("15550009999@s.whatsapp.net", "q1"); m.ReplyToID != want {
		t.Fatalf("reply_to_id %q, want %q", m.ReplyToID, want)
	}
	m = route(t, w, `{"event":"incoming_message","payload":{"chat":{"jid":"15550009999@s.whatsapp.net"},
		"message":{"id":"r3","chat_jid":"15550009999@s.whatsapp.net","sender_jid":"15550009999@s.whatsapp.net","content":"hi"}}}`)
	if m.ReplyToID != "" {
		t.Fatalf("reply_to_id %q for a message quoting nothing", m.ReplyToID)
	}
}
