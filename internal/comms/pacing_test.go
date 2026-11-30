package comms

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// rig is a pacer on a fake clock: Sleep advances time instead of waiting, and
// every wait, typing change and send lands in one ordered log.
type rig struct {
	*Pacer
	mu      sync.Mutex
	now     time.Time
	log     []string
	sleeps  []time.Duration
	onSleep func(n int, d time.Duration) // called before the nth sleep (1-based)
}

func newRig(t *testing.T, cfg Pacing) *rig {
	t.Helper()
	r := &rig{now: time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)}
	r.Pacer = NewPacer(cfg)
	r.Pacer.Jitter = func() float64 { return 0.5 } // no variation
	r.Pacer.Now = func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }
	r.Pacer.Sleep = func(ctx context.Context, d time.Duration) error {
		r.mu.Lock()
		r.sleeps = append(r.sleeps, d)
		n := len(r.sleeps)
		hook := r.onSleep
		r.mu.Unlock()
		if hook != nil {
			hook(n, d)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		r.mu.Lock()
		r.now = r.now.Add(d)
		r.mu.Unlock()
		r.add("sleep " + d.String())
		return nil
	}
	return r
}

func (r *rig) add(s string) { r.mu.Lock(); r.log = append(r.log, s); r.mu.Unlock() }
func (r *rig) events() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.log...)
}

type fakeTyping struct{ r *rig }

func (f fakeTyping) SetTyping(_ context.Context, target string, on bool) error {
	if on {
		f.r.add("typing on " + target)
	} else {
		f.r.add("typing off " + target)
	}
	return nil
}

func (r *rig) delivery(text string, typing bool) Delivery {
	d := Delivery{
		Chat: "chat1", Target: "chat1@example.com", Text: text, Paced: true,
		Send: func(_ context.Context, part string) error { r.add("send " + part); return nil },
	}
	if typing {
		d.Typing = fakeTyping{r}
	}
	return d
}

func (r *rig) sent() []string {
	var out []string
	for _, e := range r.events() {
		if p, ok := strings.CutPrefix(e, "send "); ok {
			out = append(out, p)
		}
	}
	return out
}

func TestTypingIsOnBeforeTheSendAndOffAfterIt(t *testing.T) {
	r := newRig(t, DefaultPacing())
	if err := r.Deliver(context.Background(), r.delivery("hello", true)); err != nil {
		t.Fatal(err)
	}
	want := []string{"sleep 2s", "typing on chat1@example.com", "sleep 800ms", "send hello", "typing off chat1@example.com"}
	if got := r.events(); strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("events = %v, want %v", got, want)
	}
}

func TestPauseAndTypingForA20AndA600CharacterReplyAreWithinTheBounds(t *testing.T) {
	cfg := DefaultPacing()
	cases := []struct {
		name       string
		text       string
		wantTyping time.Duration
	}{
		{"20 characters", strings.Repeat("a", 20), 2857142857 * time.Nanosecond},
		{"600 characters", strings.Repeat("a", 600), cfg.MaxTyping}, // 600/7 = 86s, capped
	}
	for _, c := range cases {
		r := newRig(t, cfg)
		if err := r.Deliver(context.Background(), r.delivery(c.text, true)); err != nil {
			t.Fatal(err)
		}
		if len(r.sleeps) != 2 {
			t.Fatalf("%s: %d waits, want a pause then typing: %v", c.name, len(r.sleeps), r.sleeps)
		}
		if r.sleeps[0] != cfg.ColdPause {
			t.Errorf("%s: pause = %v, want the cold pause %v", c.name, r.sleeps[0], cfg.ColdPause)
		}
		if r.sleeps[1] != c.wantTyping {
			t.Errorf("%s: typing = %v, want %v", c.name, r.sleeps[1], c.wantTyping)
		}
		if r.sleeps[1] < cfg.MinTyping || r.sleeps[1] > cfg.MaxTyping {
			t.Errorf("%s: typing %v is outside [%v, %v]", c.name, r.sleeps[1], cfg.MinTyping, cfg.MaxTyping)
		}
	}
}

func TestTypingStaysWithinTheBoundsWhateverTheJitter(t *testing.T) {
	cfg := DefaultPacing()
	for _, j := range []float64{0, 0.5, 0.999999} {
		r := newRig(t, cfg)
		r.Pacer.Jitter = func() float64 { return j }
		for _, n := range []int{0, 1, 20, 600, 100000} {
			d := r.TypingFor(strings.Repeat("a", n))
			if d < cfg.MinTyping || d > cfg.MaxTyping {
				t.Errorf("jitter %v, %d chars: %v outside [%v, %v]", j, n, d, cfg.MinTyping, cfg.MaxTyping)
			}
		}
	}
}

// The worst a single message can be held before it is handed to wacli, which
// the duplicate guard, `karmax send` and a workflow's tool call must outlast.
func TestTheLongestHoldIsBoundedAndTheGuardOutlastsIt(t *testing.T) {
	p := NewPacer(DefaultPacing())
	max := p.MaxPacedDelay()
	// queue wait 90s + cold pause 2s*1.15 + 3s presence call + 8s typing
	if want := 90*time.Second + 2300*time.Millisecond + 3*time.Second + 8*time.Second; max != want {
		t.Errorf("MaxPacedDelay = %v, want %v", max, want)
	}
	if inflightMax < max+30*time.Second+3*time.Second {
		t.Errorf("the in-flight guard (%v) expires before a paced send plus its transport timeout and typing-off call can finish (%v)", inflightMax, max)
	}
}

func TestAConversationThatIsFlowingGetsTheShorterPause(t *testing.T) {
	cfg := DefaultPacing()
	r := newRig(t, cfg)
	r.NoteInbound("chat1") // they wrote just now
	if err := r.Deliver(context.Background(), r.delivery("ok", true)); err != nil {
		t.Fatal(err)
	}
	if r.sleeps[0] != cfg.WarmPause {
		t.Errorf("pause = %v, want the warm pause %v", r.sleeps[0], cfg.WarmPause)
	}

	r2 := newRig(t, cfg)
	r2.NoteInbound("chat1")
	r2.mu.Lock()
	r2.now = r2.now.Add(cfg.WarmWindow + time.Second)
	r2.mu.Unlock()
	if err := r2.Deliver(context.Background(), r2.delivery("ok", true)); err != nil {
		t.Fatal(err)
	}
	if r2.sleeps[0] != cfg.ColdPause {
		t.Errorf("pause = %v, want the cold pause %v", r2.sleeps[0], cfg.ColdPause)
	}
}

func TestADeliveryThatIsNotPacedIsSentAtOnce(t *testing.T) {
	r := newRig(t, DefaultPacing())
	d := r.delivery("hi", true)
	d.Paced = false // the operator's own chat, a notice
	if err := r.Deliver(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if got := r.events(); len(got) != 1 || got[0] != "send hi" {
		t.Errorf("events = %v, want one immediate send with no pause and no typing", got)
	}
}

func TestPacingSwitchedOffSendsAtOnce(t *testing.T) {
	cfg := DefaultPacing()
	cfg.Enabled = false
	r := newRig(t, cfg)
	if err := r.Deliver(context.Background(), r.delivery("hi", true)); err != nil {
		t.Fatal(err)
	}
	if got := r.events(); len(got) != 1 {
		t.Errorf("events = %v, want one immediate send", got)
	}
}

func TestWithoutPacingSendsAtOnce(t *testing.T) {
	r := newRig(t, DefaultPacing())
	if err := r.Deliver(WithoutPacing(context.Background()), r.delivery("hi", true)); err != nil {
		t.Fatal(err)
	}
	if got := r.events(); len(got) != 1 {
		t.Errorf("events = %v", got)
	}
}

// Nothing here changes what is said: line breaks, indentation, a bold span
// across two sentences and blank lines go out exactly as given, in one message.
func TestTheTextIsSentExactlyAsGivenInOneMessage(t *testing.T) {
	r := newRig(t, DefaultPacing())
	text := "Dear Dev.\n  Thanks for the *quick. And careful* review.\n\n\n```\nmake build\n\nmake test\n```\n- a\n- b\nRegards.\nKARMAX"
	if err := r.Deliver(context.Background(), r.delivery(text, true)); err != nil {
		t.Fatal(err)
	}
	if got := r.sent(); len(got) != 1 || got[0] != text {
		t.Errorf("sent %q, want exactly %q", got, text)
	}
}

func TestTwoOverlappingSendsToOneChatDoNotInterleave(t *testing.T) {
	r := newRig(t, DefaultPacing())
	inFirstSend := make(chan struct{})
	release := make(chan struct{})

	first := r.delivery("A", false)
	first.Paced = false
	first.Send = func(_ context.Context, part string) error {
		r.add("begin " + part)
		close(inFirstSend)
		<-release // the first delivery is mid-send
		r.add("send " + part)
		return nil
	}
	second := r.delivery("B", true)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = r.Deliver(context.Background(), first) }()
	<-inFirstSend
	go func() { defer wg.Done(); _ = r.Deliver(context.Background(), second) }()
	r.waitQueued(t, "chat1", 2)
	close(release)
	wg.Wait()

	ev := r.events()
	if ev[0] != "begin A" || ev[1] != "send A" {
		t.Errorf("events = %v: B began before A finished", ev)
	}
	if got := r.sent(); strings.Join(got, " ") != "A B" {
		t.Errorf("sent %q, want A B", got)
	}
	if len(r.Pacer.lanes) != 0 {
		t.Errorf("%d chat lanes left over", len(r.Pacer.lanes))
	}
}

func (r *rig) waitQueued(t *testing.T, chat string, n int) {
	t.Helper()
	for i := 0; ; i++ {
		r.Pacer.mu.Lock()
		l := r.Pacer.lanes[chat]
		ok := l != nil && l.refs == n
		r.Pacer.mu.Unlock()
		if ok {
			return
		}
		if i > 1e6 {
			t.Fatalf("%d never queued on %s", n, chat)
		}
		runtime.Gosched()
	}
}

func TestAnExclusiveActionTakesItsTurnInOrder(t *testing.T) {
	r := newRig(t, DefaultPacing())
	inSend := make(chan struct{})
	release := make(chan struct{})
	first := r.delivery("A", false)
	first.Paced = false
	first.Send = func(context.Context, string) error { close(inSend); <-release; r.add("send A"); return nil }
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = r.Deliver(context.Background(), first) }()
	<-inSend
	go func() {
		defer wg.Done()
		_ = r.Exclusive(context.Background(), "chat1", func(context.Context) error { r.add("file"); return nil })
	}()
	r.waitQueued(t, "chat1", 2)
	close(release)
	wg.Wait()
	if got := strings.Join(r.events(), "|"); got != "send A|file" {
		t.Errorf("events = %s, want the file after the text", got)
	}
}

func TestADifferentChatIsNotHeldUpByAnotherChatsDelivery(t *testing.T) {
	r := newRig(t, DefaultPacing())
	hold := make(chan struct{})
	slow := r.delivery("x", false)
	slow.Send = func(context.Context, string) error { <-hold; return nil }
	done := make(chan struct{})
	go func() { _ = r.Deliver(context.Background(), slow); close(done) }()

	other := r.delivery("y", false)
	other.Chat = "chat2"
	if err := r.Deliver(context.Background(), other); err != nil {
		t.Fatal(err)
	}
	close(hold)
	<-done
}

func TestACancelledContextClearsTypingAndSendsNothingFurther(t *testing.T) {
	r := newRig(t, DefaultPacing())
	ctx, cancel := context.WithCancel(context.Background())
	r.onSleep = func(n int, _ time.Duration) {
		if n == 2 { // while "typing"
			cancel()
		}
	}
	err := r.Deliver(ctx, r.delivery("One.", true))
	var stopped *StoppedError
	if !errors.As(err, &stopped) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want a *StoppedError wrapping context.Canceled", err)
	}
	if isAddressingMistake(err) != true {
		t.Errorf("a stopped delivery would raise an alert")
	}
	ev := strings.Join(r.events(), "|")
	if strings.Contains(ev, "send") {
		t.Errorf("a message was sent after the context ended: %v", r.events())
	}
	if !strings.Contains(ev, "typing on") || !strings.HasSuffix(ev, "typing off chat1@example.com") {
		t.Errorf("typing was not cleared: %v", r.events())
	}
}

// Shutdown ends the pause and typing of a paced send and nothing else.
func TestStopEndsAPacedPauseButNeitherAnUnpacedSendNorOneAlreadyHandedOver(t *testing.T) {
	// During the pause: nothing sent.
	r := newRig(t, DefaultPacing())
	stop, shutdown := context.WithCancel(context.Background())
	r.onSleep = func(n int, _ time.Duration) {
		if n == 1 {
			shutdown()
		}
	}
	d := r.delivery("hi", true)
	d.Stop = stop
	r.Pacer.Sleep = wrapWaitFor(r.Pacer.Sleep, stop)
	var stoppedErr *StoppedError
	if err := r.Deliver(context.Background(), d); !errors.As(err, &stoppedErr) {
		t.Fatalf("err = %v, want stopped", err)
	}
	if got := r.sent(); len(got) != 0 {
		t.Errorf("sent %q after shutdown during the pause", got)
	}

	// An unpaced send (the operator's chat): sent whole although Stop is done.
	r2 := newRig(t, DefaultPacing())
	d2 := r2.delivery("to the operator", false)
	d2.Paced = false
	d2.Stop = stop
	if err := r2.Deliver(context.Background(), d2); err != nil {
		t.Fatal(err)
	}
	if got := r2.sent(); len(got) != 1 {
		t.Errorf("an unpaced send was stopped by shutdown: %q", got)
	}

	// A paced send whose Stop is already done before it starts: nothing is sent.
	r4 := newRig(t, DefaultPacing())
	d4 := r4.delivery("hi", true)
	d4.Stop = stop
	if err := r4.Deliver(context.Background(), d4); !errors.As(err, &stoppedErr) {
		t.Fatalf("err = %v, want stopped", err)
	}
	if got := r4.events(); len(got) != 0 {
		t.Errorf("events %v: a paced send started after shutdown", got)
	}

	// A paced send already handed over: shutdown arrives during the send and
	// the send's own context does not follow it.
	r3 := newRig(t, DefaultPacing())
	stop3, shutdown3 := context.WithCancel(context.Background())
	d3 := r3.delivery("hi", true)
	d3.Stop = stop3
	d3.Send = func(ctx context.Context, text string) error {
		shutdown3()
		<-stop3.Done()
		if ctx.Err() != nil {
			t.Errorf("the send's context ended with shutdown: %v", ctx.Err())
		}
		r3.add("send " + text)
		return nil
	}
	if err := r3.Deliver(context.Background(), d3); err != nil {
		t.Fatal(err)
	}
	if got := r3.sent(); len(got) != 1 {
		t.Errorf("sent %q", got)
	}
}

// wrapWaitFor makes a fake sleep wait until ctx is done once it has been asked
// to stop, so the derived context has followed it (it does so asynchronously).
func wrapWaitFor(inner func(context.Context, time.Duration) error, stop context.Context) func(context.Context, time.Duration) error {
	return func(ctx context.Context, d time.Duration) error {
		if stop.Err() != nil {
			<-ctx.Done()
		}
		return inner(ctx, d)
	}
}

func TestAFailedSendClearsTypingAndReturnsTheError(t *testing.T) {
	r := newRig(t, DefaultPacing())
	boom := errors.New("bridge down")
	d := r.delivery("One.", true)
	d.Send = func(context.Context, string) error { return boom }
	if err := r.Deliver(context.Background(), d); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the send's own", err)
	}
	ev := r.events()
	if ev[len(ev)-1] != "typing off chat1@example.com" {
		t.Errorf("typing left on after a failed send: %v", ev)
	}
}

func TestAChannelWithoutPresenceStillPausesAndSends(t *testing.T) {
	r := newRig(t, DefaultPacing())
	if err := r.Deliver(context.Background(), r.delivery("One.", false)); err != nil {
		t.Fatal(err)
	}
	ev := strings.Join(r.events(), "|")
	if strings.Contains(ev, "typing") {
		t.Errorf("typing shown without a presence capability: %v", ev)
	}
	if ev != "sleep 2s|sleep 800ms|send One." {
		t.Errorf("want a pause, a typing wait and the send, got %v", ev)
	}
}

func TestANewerInboundMessageWhileTypingDoesNotCancelTheSend(t *testing.T) {
	r := newRig(t, DefaultPacing())
	r.onSleep = func(n int, _ time.Duration) {
		if n == 2 {
			r.NoteInbound("chat1") // they wrote again while we are "typing"
		}
	}
	if err := r.Deliver(context.Background(), r.delivery("One.", true)); err != nil {
		t.Fatal(err)
	}
	if got := r.sent(); len(got) != 1 {
		t.Errorf("%d sends, want 1", len(got))
	}
}

// --- the manager: only a conversational reply is paced ---

type ctxChannel struct {
	*fakeChannel
	unpaced []bool
}

func (c *ctxChannel) Send(ctx context.Context, target, content string) error {
	c.mu.Lock()
	c.unpaced = append(c.unpaced, ctx.Value(unpacedKey{}) != nil)
	c.mu.Unlock()
	return nil
}

func TestOnlyAConversationalReplyIsPacedNoticesStatusAlertsAndLoopPostsAreNot(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mgr := NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop())
	ch := &ctxChannel{fakeChannel: newFakeChannel("wa", "whatsapp")}
	if err := mgr.Register(ch, "agent"); err != nil {
		t.Fatal(err)
	}
	producers := []string{"", ProducerStatus, ProducerNotice, ProducerSystem, ProducerLoop}
	for i, p := range producers {
		if err := mgr.SendFrom(p, "wa", "15550100002@s.whatsapp.net", "message "+string(rune('a'+i))); err != nil {
			t.Fatal(err)
		}
	}
	want := []bool{false, true, true, true, true} // unpaced?
	for i, got := range ch.unpaced {
		if got != want[i] {
			t.Errorf("producer %q: unpaced = %v, want %v", producers[i], got, want[i])
		}
	}
}

// A loop's message to a person is a conversation, though a loop's post is not.
func TestAMessageWrittenToAPersonIsPacedWhoeverProducedIt(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	mgr := NewManager(bus.NewLog(s, store.DefaultWorkspace, zap.NewNop()), s, zap.NewNop())
	ch := &ctxChannel{fakeChannel: newFakeChannel("wa", "whatsapp")}
	if err := mgr.Register(ch, "agent"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SendConversation(ProducerLoop, "wa", "15550100002@s.whatsapp.net", "your report is ready"); err != nil {
		t.Fatal(err)
	}
	if err := mgr.SendFrom(ProducerLoop, "wa", "15550100002@s.whatsapp.net", "a loop's post"); err != nil {
		t.Fatal(err)
	}
	if len(ch.unpaced) != 2 || ch.unpaced[0] || !ch.unpaced[1] {
		t.Errorf("unpaced = %v, want [false true]: a conversation paced, a post not", ch.unpaced)
	}
}
