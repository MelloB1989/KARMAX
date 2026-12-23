package commstest

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"go.uber.org/zap"
)

// RecordProbe is a harness that hands the suite a channel over a fake
// provider that accepts every post, so the suite can send through
// comms.Manager and read what was recorded. files reports how many files the
// provider received.
type RecordProbe interface {
	SendChannel(t *testing.T) (ch comms.Channel, files func() int)
}

// Every send is recorded once, a file included; a send that failed is not
// recorded as sent, and a repeat the duplicate guard refuses is not recorded.
func checkSendRecorded(t *testing.T, h Harness) {
	p, ok := h.(RecordProbe)
	if !ok {
		t.Fatal("declared supported, but the harness cannot send (RecordProbe)")
	}
	r := newRig(t)
	ch, files := p.SendChannel(t)
	mgr := comms.NewManager(r.bus, r.st, zap.NewNop())
	if err := mgr.Register(ch, "agent"); err != nil {
		t.Fatal(err)
	}
	const target = "chat-out"
	want := 0
	if err := mgr.SendFrom("suite", ch.ID(), target, "hello"); err != nil {
		t.Fatalf("send: %v", err)
	}
	want++
	if err := mgr.SendFrom("suite", ch.ID(), target, "hello"); err == nil {
		t.Error("the same text sent twice at once went out twice")
	} else if !errors.Is(err, comms.ErrDuplicateSend) {
		t.Fatalf("repeat: %v", err)
	}
	path := filepath.Join(t.TempDir(), "report.txt")
	if err := os.WriteFile(path, []byte("numbers"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SendFile("suite", ch.ID(), target, path); err == nil {
		if files() != 1 {
			t.Error("a file the provider never received was reported sent")
		}
		want++
	}
	msgs, err := r.st.ListChannelMessages(target, 50)
	if err != nil {
		t.Fatal(err)
	}
	got := 0
	for _, m := range msgs {
		if m.Direction == string(comms.Outbound) {
			got++
		}
	}
	if got != want {
		t.Fatalf("%d sends recorded, want %d (%+v)", got, want, msgs)
	}
}
