package store

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/withheld"
)

// sentKeeper withholds one word and records what was read as sent.
type sentKeeper struct{ word, sent string }

func (k *sentKeeper) Mask(text string) string {
	return strings.ReplaceAll(text, k.word, "•••••")
}
func (k *sentKeeper) Out(text string) (string, bool) {
	k.sent += text
	return k.Mask(text), strings.Contains(text, k.word)
}

// An edit of a message KARMAX sent is read as sent, so that a code it names
// is void from then on, as it is for a new message.
func TestAnEditOfWhatWasSentIsReadAsSent(t *testing.T) {
	k := &sentKeeper{word: "K7QMX"}
	withheld.Set(k)
	t.Cleanup(func() { withheld.Set(nil) })
	s := newTestStore(t)
	if err := s.SaveChannelMessage(StoredChannelMessage{ID: "acct-a/m1", ChannelID: "C1", ChannelType: "slack", Direction: "outbound", Content: "lunch on Friday?"}); err != nil {
		t.Fatal(err)
	}
	key := MessageKey{Service: "slack", Account: "acct-a", Chat: "C1", ID: "m1"}
	read, err := s.ReadFate(key, []string{"acct-a/m1"})
	if err != nil {
		t.Fatal(err)
	}
	k.sent = ""
	edit := "Lunch on Friday? Reply: yes K7QMX"
	if err := s.WriteFate(read, []string{"acct-a/m1"}, FateWrite{Content: &edit}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(k.sent, "K7QMX") {
		t.Error("the edit was not read as sent")
	}
}
