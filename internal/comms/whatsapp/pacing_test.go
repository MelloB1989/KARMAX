package whatsapp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/identity"
	"go.uber.org/zap"
)

const (
	operatorChat = "15550100001@s.whatsapp.net"
	contactChat  = "15550100002@s.whatsapp.net"
)

// pacedRig is a WhatsApp channel whose wacli is a script that records what it
// is asked to send, whose presence endpoint is an httptest server, and whose
// pacer runs on a fake clock. Nothing real is called and nothing really waits.
type pacedRig struct {
	w      *WhatsAppChannel
	calls  string
	mu     sync.Mutex
	typing []string // "<chat>:on|off", in order
	sleeps []time.Duration
	// sendsAtSleep is how many sends had reached wacli at each wait.
	sendsAtSleep []int
	// typingAtSleep is how many presence calls had been made at each wait.
	typingAtSleep []int
}

func newPacedRig(t *testing.T) *pacedRig {
	t.Helper()
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "wacli")
	// One line per send: its text, base64, so a multi-line text stays one line.
	if err := os.WriteFile(bin, []byte("#!/bin/bash\nprintf '%s' \"${@: -1}\" | base64 -w0 >> "+calls+"\necho >> "+calls+"\necho sent\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &pacedRig{calls: calls}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		var body struct {
			Chat   string `json:"chat"`
			Typing bool   `json:"typing"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		if req.URL.Path != "/presence" || req.Method != http.MethodPost {
			http.NotFound(rw, req)
			return
		}
		state := "off"
		if body.Typing {
			state = "on"
		}
		r.mu.Lock()
		r.typing = append(r.typing, body.Chat+":"+state)
		r.mu.Unlock()
		rw.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)

	r.w = New("wa", bin, operatorChat, "", zap.NewNop())
	r.w.SetIdentity(identity.New("Priya", []string{"15550100001"}))
	r.w.apiURL = srv.URL
	r.w.SetPacing(comms.DefaultPacing())
	p := r.w.pacer
	p.Jitter = func() float64 { return 0.5 }
	p.Sleep = func(ctx context.Context, d time.Duration) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		n := r.sent()
		r.mu.Lock()
		r.sleeps = append(r.sleeps, d)
		r.typingAtSleep = append(r.typingAtSleep, len(r.typing))
		r.sendsAtSleep = append(r.sendsAtSleep, n)
		r.mu.Unlock()
		return nil
	}
	return r
}

func (r *pacedRig) sent() int {
	b, _ := os.ReadFile(r.calls)
	return strings.Count(string(b), "\n")
}

func (r *pacedRig) presence() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.typing...)
}

func (r *pacedRig) texts(t *testing.T) []string {
	t.Helper()
	b, _ := os.ReadFile(r.calls)
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(l)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, string(b))
	}
	return out
}

func TestAReplyToSomeoneElseShowsTypingBeforeAndClearsItAfterEachPart(t *testing.T) {
	r := newPacedRig(t)
	text := "Hi Sam, thanks for waiting.\n\nThe invoice went out on Friday.\n\nShout if it has not arrived."
	if err := r.w.Send(context.Background(), contactChat, text); err != nil {
		t.Fatal(err)
	}
	want := []string{contactChat + ":on", contactChat + ":off", contactChat + ":on", contactChat + ":off", contactChat + ":on", contactChat + ":off"}
	if got := r.presence(); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("presence = %v, want on/off for each of three parts", got)
	}
	got := r.texts(t)
	if len(got) != 3 || got[0] != "Hi Sam, thanks for waiting." || got[2] != "Shout if it has not arrived." {
		t.Errorf("wacli was asked to send %q, want the three paragraphs in order", got)
	}
	// Per part: pause, then typing already on and nothing sent yet, then the send.
	if len(r.sleeps) != 6 {
		t.Fatalf("%d waits, want a pause and a typing wait for each part: %v", len(r.sleeps), r.sleeps)
	}
	if r.typingAtSleep[1] != 1 || r.sendsAtSleep[1] != 0 {
		t.Errorf("while typing the first part: %d presence calls, %d sends; want typing on and nothing sent", r.typingAtSleep[1], r.sendsAtSleep[1])
	}
	if r.sendsAtSleep[2] != 1 {
		t.Errorf("before the second part had %d sends, want 1", r.sendsAtSleep[2])
	}
}

func TestTheOperatorsOwnChatIsNotPaced(t *testing.T) {
	r := newPacedRig(t)
	for _, target := range []string{operatorChat, "15550100001:7@s.whatsapp.net"} {
		if err := r.w.Send(context.Background(), target, "One.\n\nTwo.\n\nThree."); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.sleeps) != 0 || len(r.presence()) != 0 {
		t.Errorf("the operator's chat was paced: waits %v, presence %v", r.sleeps, r.presence())
	}
	// Whole, in one send each: it is not cut into parts either.
	if got := r.texts(t); len(got) != 2 || got[0] != "One.\n\nTwo.\n\nThree." {
		t.Errorf("sends = %q", got)
	}
}

func TestAnEmbedIsAStructuredNoticeAndIsNotPaced(t *testing.T) {
	r := newPacedRig(t)
	if err := r.w.SendEmbed(context.Background(), contactChat, comms.Embed{Title: "Build", Description: "green"}); err != nil {
		t.Fatal(err)
	}
	if len(r.sleeps) != 0 || len(r.presence()) != 0 {
		t.Errorf("an embed was paced: %v %v", r.sleeps, r.presence())
	}
}

func TestPacingSwitchedOffSendsAtOnce(t *testing.T) {
	r := newPacedRig(t)
	off := comms.DefaultPacing()
	off.Enabled = false
	r.w.SetPacing(off)
	if err := r.w.Send(context.Background(), contactChat, "One.\n\nTwo."); err != nil {
		t.Fatal(err)
	}
	if got := r.texts(t); len(got) != 1 || len(r.presence()) != 0 {
		t.Errorf("sends %q presence %v, want one send and no typing", got, r.presence())
	}
}

func TestAWebhookMessageFromThePersonMakesTheConversationFlowing(t *testing.T) {
	r := newPacedRig(t)
	route(t, r.w, `{"event":"incoming_message","payload":{
		"chat":{"jid":"`+contactChat+`","name":"Sam"},
		"message":{"id":"m1","chat_jid":"`+contactChat+`","sender_jid":"`+contactChat+`","content":"any news?"},
		"source":"whatsapp_event"}}`)
	if err := r.w.Send(context.Background(), contactChat, "Not yet."); err != nil {
		t.Fatal(err)
	}
	if want := comms.DefaultPacing().WarmPause; r.sleeps[0] != want {
		t.Errorf("pause after an inbound message = %v, want the warm pause %v", r.sleeps[0], want)
	}
}

func TestChannelPresenceFailureDoesNotStopTheMessage(t *testing.T) {
	r := newPacedRig(t)
	r.w.apiURL = "http://127.0.0.1:1" // nothing listens
	if err := r.w.Send(context.Background(), contactChat, "Hello there."); err != nil {
		t.Fatalf("a presence failure failed the send: %v", err)
	}
	if got := r.texts(t); len(got) != 1 {
		t.Errorf("sends = %q", got)
	}
}

// The daemon stopping while a reply waits: nothing more is sent and typing is
// cleared.
func TestStoppingTheChannelDuringThePauseSendsNothingAndClearsTyping(t *testing.T) {
	r := newPacedRig(t)
	ctx, stop := context.WithCancel(context.Background())
	r.w.ctx = ctx // what Start sets and Stop cancels
	p := r.w.pacer
	inner := p.Sleep
	n := 0
	p.Sleep = func(c context.Context, d time.Duration) error {
		n++
		if n == 2 { // typing
			stop()
			<-c.Done() // the delivery's own context follows the channel's
		}
		return inner(c, d)
	}
	err := r.w.Send(context.Background(), contactChat, "One.\n\nTwo.")
	if err == nil {
		t.Fatal("a stopped delivery reported success")
	}
	if got := r.texts(t); len(got) != 0 {
		t.Errorf("sent after the channel stopped: %q", got)
	}
	if got := r.presence(); len(got) != 2 || !strings.HasSuffix(got[1], ":off") {
		t.Errorf("presence = %v, want on then off", got)
	}
}

func TestTwoOverlappingSendsToOneChatAreDeliveredOneAfterTheOther(t *testing.T) {
	r := newPacedRig(t)
	var wg sync.WaitGroup
	for _, text := range []string{"A1\n\nA2", "B1\n\nB2"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := r.w.Send(context.Background(), contactChat, text); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got := strings.Join(r.texts(t), " ")
	if got != "A1 A2 B1 B2" && got != "B1 B2 A1 A2" {
		t.Errorf("sent %q: the two replies interleaved", got)
	}
}
