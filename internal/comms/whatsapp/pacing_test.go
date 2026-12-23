package whatsapp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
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
	script := "#!/bin/bash\nt=; r=\nwhile [ $# -gt 0 ]; do case \"$1\" in --text) t=\"$2\";; --reply-to) r=\"$2\";; esac; shift; done\n" +
		"printf '%s' \"$t\" | base64 -w0 >> " + calls + "\necho >> " + calls + "\necho \"$r\" >> " + calls + ".replies\n" +
		"echo '{\"ok\": true, \"resolved_to\": {\"jid\": \"x\"}, \"message\": {\"id\": \"3EB0AAA\"}}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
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

func TestAReplyToSomeoneElseShowsTypingBeforeAndClearsItAfter(t *testing.T) {
	r := newPacedRig(t)
	text := "Hi Sam, thanks for waiting.\n\nThe invoice went out on Friday.\n  Shout if it has not arrived."
	if err := r.w.Send(context.Background(), contactChat, text); err != nil {
		t.Fatal(err)
	}
	want := []string{contactChat + ":on", contactChat + ":off"}
	if got := r.presence(); strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("presence = %v, want on then off", got)
	}
	if got := r.texts(t); len(got) != 1 || got[0] != text {
		t.Errorf("wacli was asked to send %q, want the text once, exactly as given", got)
	}
	// Pause, then typing already on and nothing sent yet, then the send.
	if len(r.sleeps) != 2 {
		t.Fatalf("%d waits, want a pause and a typing wait: %v", len(r.sleeps), r.sleeps)
	}
	if r.typingAtSleep[1] != 1 || r.sendsAtSleep[1] != 0 {
		t.Errorf("while typing: %d presence calls, %d sends; want typing on and nothing sent", r.typingAtSleep[1], r.sendsAtSleep[1])
	}
}

// Who is paced: one other person, known by phone number — nothing else.
func TestOnlyAPersonToPersonSendToAKnownNumberIsPaced(t *testing.T) {
	r := newPacedRig(t)
	for target, want := range map[string]bool{
		contactChat:                    true,
		"15550100002":                  true,
		"+15550100002":                 true,
		"15550100002:9@s.whatsapp.net": true,
		operatorChat:                   false,
		"+15550100001":                 false,
		"15550100001:7@s.whatsapp.net": false,
		"120363000000000001@g.us":      false, // a group is not one person
		"987654321@lid":                false, // may be the operator's own, not yet learned
		"Sam":                          false, // did not resolve to an address
		"":                             false,
	} {
		if got := r.w.shouldPace(target); got != want {
			t.Errorf("shouldPace(%q) = %v, want %v", target, got, want)
		}
	}
}

func TestTheOperatorsGroupsLIDsAndUnresolvedNamesAreSentAtOnce(t *testing.T) {
	r := newPacedRig(t)
	for _, target := range []string{operatorChat, "+15550100001", "15550100001:7@s.whatsapp.net", "120363000000000001@g.us", "987654321@lid"} {
		if err := r.w.Send(context.Background(), target, "One.\n\nTwo."); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.sleeps) != 0 || len(r.presence()) != 0 {
		t.Errorf("paced where it must not be: waits %v, presence %v", r.sleeps, r.presence())
	}
	if got := r.texts(t); len(got) != 5 || got[0] != "One.\n\nTwo." {
		t.Errorf("sends = %q", got)
	}
}

func TestAGroupMessageDoesNotMakeAPersonsConversationFlowing(t *testing.T) {
	r := newPacedRig(t)
	route(t, r.w, `{"event":"incoming_message","payload":{
		"chat":{"jid":"120363000000000001@g.us","name":"Contoso founders","is_group":true},
		"message":{"id":"m1","chat_jid":"120363000000000001@g.us","sender_jid":"`+contactChat+`","content":"any news?"},
		"source":"whatsapp_event"}}`)
	if err := r.w.Send(context.Background(), contactChat, "Not yet."); err != nil {
		t.Fatal(err)
	}
	if want := comms.DefaultPacing().ColdPause; r.sleeps[0] != want {
		t.Errorf("pause = %v, want the cold pause %v: a group message is not that person writing", r.sleeps[0], want)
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

// One person is one lane however their number is written.
func TestAPersonWrittenThreeWaysIsOneLane(t *testing.T) {
	r := newPacedRig(t)
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	p := r.w.pacer
	inner := p.Sleep
	first := true
	p.Sleep = func(ctx context.Context, d time.Duration) error {
		if first {
			first = false
			entered <- struct{}{}
			<-release // the first send is mid-pause, holding the lane
		}
		return inner(ctx, d)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = r.w.Send(context.Background(), "+15550100002", "first") }()
	<-entered
	go func() { defer wg.Done(); _ = r.w.Send(context.Background(), contactChat, "second") }()
	for i := 0; p.Queued("15550100002") != 2; i++ {
		if i > 1e6 {
			t.Fatalf("the second send is not queued on the first's lane (queued=%d)", p.Queued("15550100002"))
		}
		runtime.Gosched()
	}
	close(release)
	wg.Wait()
	if got := strings.Join(r.texts(t), " "); got != "first second" {
		t.Errorf("sent %q, want first second", got)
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
	got := r.texts(t)
	if len(got) != 2 || !(got[0] == "A1\n\nA2" && got[1] == "B1\n\nB2" || got[0] == "B1\n\nB2" && got[1] == "A1\n\nA2") {
		t.Errorf("sent %q", got)
	}
}

// Shutdown: a paced send stops in its pause, sends nothing and clears typing.
func TestShutdownDuringAPacedPauseSendsNothingAndClearsTyping(t *testing.T) {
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
	err := r.w.Send(context.Background(), contactChat, "One.")
	var stopped *comms.StoppedError
	if !errors.As(err, &stopped) {
		t.Fatalf("err = %v, want a stopped delivery", err)
	}
	if got := r.texts(t); len(got) != 0 {
		t.Errorf("sent after the channel stopped: %q", got)
	}
	if got := r.presence(); len(got) != 2 || !strings.HasSuffix(got[1], ":off") {
		t.Errorf("presence = %v, want on then off", got)
	}
}

// Shutdown does not touch the operator's own chat.
func TestShutdownDuringAnOperatorSendLetsItFinish(t *testing.T) {
	r := newPacedRig(t)
	ctx, stop := context.WithCancel(context.Background())
	r.w.ctx = ctx
	stop() // shutdown has begun
	if err := r.w.Send(context.Background(), operatorChat, "your answer"); err != nil {
		t.Fatalf("an operator send failed during shutdown: %v", err)
	}
	if got := r.texts(t); len(got) != 1 || got[0] != "your answer" {
		t.Errorf("sent %q", got)
	}
	if len(r.sleeps) != 0 {
		t.Errorf("an operator send waited: %v", r.sleeps)
	}
}

// altChannel is a second WhatsApp-type channel, to see whether an alert went out.
type altChannel struct {
	mu   sync.Mutex
	sent []string
}

func (a *altChannel) ID() string                             { return "alt" }
func (a *altChannel) Type() string                           { return "whatsapp" }
func (a *altChannel) Start(context.Context) error            { return nil }
func (a *altChannel) Stop() error                            { return nil }
func (a *altChannel) IncomingMessages() <-chan comms.Message { return nil }
func (a *altChannel) Send(_ context.Context, _, c string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sent = append(a.sent, c)
	return nil
}
func (a *altChannel) SendEmbed(context.Context, string, comms.Embed) error   { return nil }
func (a *altChannel) SendFile(context.Context, string, string, []byte) error { return nil }

func managerWith(t *testing.T, w *WhatsAppChannel) (*comms.Manager, *altChannel) {
	t.Helper()
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	mgr := comms.NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop())
	alt := &altChannel{}
	if err := mgr.Register(w, "agent"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Register(alt, "agent"); err != nil {
		t.Fatal(err)
	}
	mgr.SetOperatorChats("alt", []string{"operator-chat"})
	return mgr, alt
}

// A send stopped in its pause is not a broken channel: nobody is alerted.
func TestAStoppedSendRaisesNoAlertButARealFailureDoes(t *testing.T) {
	r := newPacedRig(t)
	mgr, alt := managerWith(t, r.w)

	ctx, stop := context.WithCancel(context.Background())
	r.w.ctx = ctx
	p := r.w.pacer
	inner := p.Sleep
	p.Sleep = func(c context.Context, d time.Duration) error {
		stop()
		<-c.Done()
		return inner(c, d)
	}
	if err := mgr.SendFrom("", "wa", contactChat, "hello"); err == nil {
		t.Fatal("a stopped send reported success")
	}
	if len(alt.sent) != 0 {
		t.Errorf("a send stopped by shutdown raised an alert: %q", alt.sent)
	}
	if got := r.texts(t); len(got) != 0 {
		t.Errorf("sent %q", got)
	}

	// Control: a real failure still alerts.
	r2 := newPacedRig(t)
	r2.w.wacliPath = "/nonexistent/wacli"
	mgr2, alt2 := managerWith(t, r2.w)
	if err := mgr2.SendFrom("", "wa", contactChat, "hello"); err == nil {
		t.Fatal("expected a failure")
	}
	if len(alt2.sent) == 0 {
		t.Error("a real send failure raised no alert")
	}
}

// Notices, acks, status, alerts and loop posts are instant even to another person.
func TestNoticesAndStatusToAnotherPersonAreInstantButAReplyIsPaced(t *testing.T) {
	r := newPacedRig(t)
	mgr, _ := managerWith(t, r.w)
	for i, producer := range []string{comms.ProducerStatus, comms.ProducerNotice, comms.ProducerSystem, comms.ProducerLoop} {
		if err := mgr.SendFrom(producer, "wa", contactChat, "notice "+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.sleeps) != 0 || len(r.presence()) != 0 {
		t.Errorf("a notice was paced: %v %v", r.sleeps, r.presence())
	}
	if err := mgr.SendFrom("", "wa", contactChat, "a reply"); err != nil {
		t.Fatal(err)
	}
	if len(r.sleeps) != 2 {
		t.Errorf("a reply was not paced: %v", r.sleeps)
	}
}

func TestAQuotedReplyToAnotherPersonIsPacedAndKeepsItsQuote(t *testing.T) {
	r := newPacedRig(t)
	answer, err := r.w.SendReplying(context.Background(), contactChat, "Sounds good.", "3EB0QUOTED")
	if err != nil {
		t.Fatal(err)
	}
	if len(r.sleeps) != 2 || strings.Join(r.presence(), " ") != contactChat+":on "+contactChat+":off" {
		t.Errorf("a quoted reply was not paced: waits %v, presence %v", r.sleeps, r.presence())
	}
	b, _ := os.ReadFile(r.calls + ".replies")
	if strings.TrimSpace(string(b)) != "3EB0QUOTED" {
		t.Errorf("wacli was asked to quote %q, want 3EB0QUOTED", b)
	}
	if got := r.texts(t); len(got) != 1 || got[0] != "Sounds good." {
		t.Errorf("sent %q", got)
	}
	if !strings.Contains(string(answer), `"id": "3EB0AAA"`) && !strings.Contains(string(answer), `"id":"3EB0AAA"`) {
		t.Errorf("the send did not return wacli's answer: %s", answer)
	}
}

// A long text is one message on the tool's path, and never cut inside a
// character on Send's.
func TestALongHindiTextIsOneMessageOnTheToolPathAndNeverCutMidCharacter(t *testing.T) {
	text := strings.Repeat("नमस्ते दुनिया। ", 400) // ~ 18 KB, 3 bytes a character
	if len(text) <= 4096 {
		t.Fatal("test text too short")
	}
	r := newPacedRig(t)
	if _, err := r.w.SendReplying(context.Background(), contactChat, text, "3EB0Q"); err != nil {
		t.Fatal(err)
	}
	if got := r.texts(t); len(got) != 1 || got[0] != text {
		t.Fatalf("the tool path sent %d message(s), want the text whole in one", len(got))
	}

	r = newPacedRig(t)
	if err := r.w.Send(context.Background(), contactChat, text); err != nil {
		t.Fatal(err)
	}
	got := r.texts(t)
	if len(got) < 2 || strings.Join(got, "") != text {
		t.Fatalf("Send's parts = %d, joined equal = %v", len(got), strings.Join(got, "") == text)
	}
	for i, c := range got {
		if len(c) > 4096 || !utf8.ValidString(c) {
			t.Errorf("part %d: %d bytes, valid UTF-8 = %v", i, len(c), utf8.ValidString(c))
		}
	}
}

// A failure after the first part says how many went, so nothing resends them.
func TestAFailureOnALaterPartSaysHowManyWereSent(t *testing.T) {
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	bin := filepath.Join(dir, "wacli")
	script := "#!/bin/bash\necho x >> " + calls + "\nn=$(wc -l < " + calls + ")\n" +
		"if [ \"$n\" -ge 2 ]; then echo 'send: connection lost'; exit 1; fi\necho '{\"ok\": true}'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	w := New("wa", bin, "", "", zap.NewNop())
	err := w.Send(context.Background(), contactChat, strings.Repeat("a", 5000))
	var partial *PartialSendError
	if !errors.As(err, &partial) || partial.Sent != 1 || partial.Total != 2 {
		t.Fatalf("err = %v, want a PartialSendError for 1 of 2", err)
	}
	if !strings.Contains(err.Error(), "only 1 of 2 parts were sent") {
		t.Errorf("message = %q", err.Error())
	}
}
