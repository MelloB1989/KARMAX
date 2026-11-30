package comms

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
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

func TestTypingIsOnBeforeAndOffAfterEachPart(t *testing.T) {
	r := newRig(t, DefaultPacing())
	if err := r.Deliver(context.Background(), r.delivery("One.\n\nTwo.\n\nThree.", true)); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, e := range r.events() {
		switch {
		case strings.HasPrefix(e, "typing on"):
			kinds = append(kinds, "on")
		case strings.HasPrefix(e, "typing off"):
			kinds = append(kinds, "off")
		case strings.HasPrefix(e, "send"):
			kinds = append(kinds, "send")
		}
	}
	want := "on send off on send off on send off"
	if got := strings.Join(kinds, " "); got != want {
		t.Errorf("order = %q, want %q (events %v)", got, want, r.events())
	}
	if !strings.Contains(strings.Join(r.events(), "|"), "typing on chat1@example.com") {
		t.Errorf("typing is shown at the target, not the chat key: %v", r.events())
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

	// Long after, it is cold again.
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

func TestADeliveryThatIsNotPacedIsSentAtOnceAndInOnePiece(t *testing.T) {
	r := newRig(t, DefaultPacing())
	d := r.delivery("One.\n\nTwo.", true)
	d.Paced = false // the operator's own chat
	if err := r.Deliver(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	if got := r.events(); len(got) != 1 || got[0] != "send One.\n\nTwo." {
		t.Errorf("events = %v, want one immediate send with no pause and no typing", got)
	}
}

func TestPacingSwitchedOffSendsAtOnce(t *testing.T) {
	cfg := DefaultPacing()
	cfg.Enabled = false
	r := newRig(t, cfg)
	if err := r.Deliver(context.Background(), r.delivery("One.\n\nTwo.", true)); err != nil {
		t.Fatal(err)
	}
	if got := r.events(); len(got) != 1 {
		t.Errorf("events = %v, want one immediate send", got)
	}
}

func TestAThreeParagraphReplyArrivesAsThreeMessagesInOrder(t *testing.T) {
	r := newRig(t, DefaultPacing())
	text := "Hi Sam, thanks for waiting.\n\nThe invoice went out on Friday.\n\nShout if it has not arrived."
	if err := r.Deliver(context.Background(), r.delivery(text, false)); err != nil {
		t.Fatal(err)
	}
	var sent []string
	for _, e := range r.events() {
		if p, ok := strings.CutPrefix(e, "send "); ok {
			sent = append(sent, p)
		}
	}
	want := []string{"Hi Sam, thanks for waiting.", "The invoice went out on Friday.", "Shout if it has not arrived."}
	if strings.Join(sent, "|") != strings.Join(want, "|") {
		t.Errorf("sent %q, want %q", sent, want)
	}
	// Each part after the first waits only the warm pause.
	if r.sleeps[2] != DefaultPacing().WarmPause {
		t.Errorf("pause before the second part = %v, want the warm pause", r.sleeps[2])
	}
}

func TestAReplyLongerThanTheCapGoesAsTheCapWithTheRestInTheLast(t *testing.T) {
	parts := SplitParts("a\n\nb\n\nc\n\nd\n\ne\n\nf", 4)
	if len(parts) != 4 || parts[0] != "a" || parts[2] != "c" || parts[3] != "d\n\ne\n\nf" {
		t.Errorf("parts = %q", parts)
	}
}

func TestTwoOverlappingSendsToOneChatDoNotInterleave(t *testing.T) {
	r := newRig(t, DefaultPacing())
	inFirstSend := make(chan struct{})
	release := make(chan struct{})

	first := r.delivery("A1\n\nA2", false)
	first.Send = func(_ context.Context, part string) error {
		r.add("send " + part)
		if part == "A1" {
			close(inFirstSend)
			<-release // the first delivery is mid-reply
		}
		return nil
	}
	second := r.delivery("B1\n\nB2", false)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _ = r.Deliver(context.Background(), first) }()
	<-inFirstSend
	go func() { defer wg.Done(); _ = r.Deliver(context.Background(), second) }()
	// Wait until the second is queued behind the first.
	for i := 0; ; i++ {
		r.Pacer.mu.Lock()
		l := r.Pacer.lanes["chat1"]
		queued := l != nil && l.refs == 2
		r.Pacer.mu.Unlock()
		if queued {
			break
		}
		if i > 1e6 {
			t.Fatal("the second delivery never queued")
		}
		runtime.Gosched()
	}
	close(release)
	wg.Wait()

	var sent []string
	for _, e := range r.events() {
		if p, ok := strings.CutPrefix(e, "send "); ok {
			sent = append(sent, p)
		}
	}
	if got := strings.Join(sent, " "); got != "A1 A2 B1 B2" {
		t.Errorf("sent %q, want A1 A2 B1 B2 — one reply finished before the next began", got)
	}
	if len(r.Pacer.lanes) != 0 {
		t.Errorf("%d chat lanes left over", len(r.Pacer.lanes))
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
	// The daemon stops while the first part is being "typed" (the 2nd wait).
	r.onSleep = func(n int, _ time.Duration) {
		if n == 2 {
			cancel()
		}
	}
	err := r.Deliver(ctx, r.delivery("One.\n\nTwo.\n\nThree.", true))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want it to wrap context.Canceled", err)
	}
	ev := strings.Join(r.events(), "|")
	if strings.Contains(ev, "send") {
		t.Errorf("a message was sent after the context ended: %v", r.events())
	}
	if !strings.Contains(ev, "typing on") || !strings.HasSuffix(ev, "typing off chat1@example.com") {
		t.Errorf("typing was not cleared: %v", r.events())
	}
}

func TestAContextCancelledBetweenPartsSendsNoMoreAndSaysHowManyWent(t *testing.T) {
	r := newRig(t, DefaultPacing())
	ctx, cancel := context.WithCancel(context.Background())
	d := r.delivery("One.\n\nTwo.", true)
	d.Send = func(_ context.Context, part string) error { r.add("send " + part); cancel(); return nil }
	err := r.Deliver(ctx, d)
	if err == nil || !strings.Contains(err.Error(), "after 1 of 2 parts") {
		t.Fatalf("err = %v", err)
	}
	n := 0
	for _, e := range r.events() {
		if strings.HasPrefix(e, "send") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("%d sends, want only the one before the cancel", n)
	}
	if last := r.events()[len(r.events())-1]; last != "typing off chat1@example.com" {
		t.Errorf("last event %q: typing left on", last)
	}
}

func TestAFailedSendClearsTypingAndReturnsTheError(t *testing.T) {
	r := newRig(t, DefaultPacing())
	boom := errors.New("bridge down")
	d := r.delivery("One.\n\nTwo.", true)
	d.Send = func(context.Context, string) error { return boom }
	if err := r.Deliver(context.Background(), d); !errors.Is(err, boom) {
		t.Fatalf("err = %v, want the send's own", err)
	}
	ev := r.events()
	if ev[len(ev)-1] != "typing off chat1@example.com" {
		t.Errorf("typing left on after a failed send: %v", ev)
	}
	for _, e := range ev {
		if e == "typing on chat1@example.com" && strings.Count(strings.Join(ev, "|"), "typing on") > 1 {
			t.Errorf("went on to the next part after a failed one: %v", ev)
		}
	}
}

func TestAChannelWithoutPresenceStillPausesAndSends(t *testing.T) {
	r := newRig(t, DefaultPacing())
	if err := r.Deliver(context.Background(), r.delivery("One.\n\nTwo.", false)); err != nil {
		t.Fatal(err)
	}
	ev := strings.Join(r.events(), "|")
	if strings.Contains(ev, "typing") {
		t.Errorf("typing shown without a presence capability: %v", ev)
	}
	if !strings.HasPrefix(ev, "sleep 2s|sleep ") || strings.Count(ev, "send") != 2 {
		t.Errorf("want pauses then two sends, got %v", ev)
	}
}

func TestANewerInboundMessageWhileTypingDoesNotCancelTheSend(t *testing.T) {
	r := newRig(t, DefaultPacing())
	r.onSleep = func(n int, _ time.Duration) {
		if n == 2 {
			r.NoteInbound("chat1") // they wrote again while we are "typing"
		}
	}
	if err := r.Deliver(context.Background(), r.delivery("One.\n\nTwo.", true)); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range r.events() {
		if strings.HasPrefix(e, "send") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d sends, want both parts", n)
	}
}

func TestWithoutPacingSendsAtOnce(t *testing.T) {
	r := newRig(t, DefaultPacing())
	if err := r.Deliver(WithoutPacing(context.Background()), r.delivery("One.\n\nTwo.", true)); err != nil {
		t.Fatal(err)
	}
	if got := r.events(); len(got) != 1 {
		t.Errorf("events = %v", got)
	}
}

func TestSplitPartsNeverCutsACodeBlockAListOrAURL(t *testing.T) {
	code := "Run this:\n\n```\nmake build\n\nmake test\n```\n\nThen tell me."
	if got := SplitParts(code, 10); len(got) != 2 || !strings.Contains(got[0], "make build\n\nmake test") || !strings.HasPrefix(got[0], "Run this:") {
		t.Errorf("code block cut or separated from its intro: %q", got)
	}

	list := "The plan:\n\n- first thing\n\n- second thing\n- third thing\n\nOkay?"
	if got := SplitParts(list, 10); len(got) != 2 || got[0] != "The plan:\n\n- first thing\n\n- second thing\n- third thing" || got[1] != "Okay?" {
		t.Errorf("list cut: %q", got)
	}

	numbered := "1. one\n2. two\n\n3. three"
	if got := SplitParts(numbered, 10); len(got) != 1 {
		t.Errorf("numbered list cut: %q", got)
	}

	// A long paragraph is cut at sentence ends, never inside a URL or after an abbreviation.
	long := "I looked at the dashboard at https://example.com/a.b/c?d=1.5 and the numbers are fine, e.g. the weekly total is stable. " +
		strings.Repeat("The second thing is that the report you asked for is ready and attached below. ", 3) +
		"Let me know if anything looks off to you."
	got := SplitParts(long, 10)
	if len(got) < 2 {
		t.Fatalf("a long paragraph was not split at sentences: %q", got)
	}
	joined := strings.Join(got, " ")
	if !strings.Contains(joined, "https://example.com/a.b/c?d=1.5") || !strings.Contains(joined, "e.g. the weekly total") {
		t.Errorf("cut inside a URL or after an abbreviation: %q", got)
	}
	for _, p := range got {
		if strings.Contains(p, "https://") && !strings.Contains(p, "https://example.com/a.b/c?d=1.5") {
			t.Errorf("URL cut: %q", p)
		}
		if strings.HasPrefix(p, "the weekly") {
			t.Errorf("cut after e.g.: %q", p)
		}
	}
}

func TestShortTextIsOnePart(t *testing.T) {
	for _, s := range []string{"ok", "Sounds good. See you at 3. Bring the laptop.", "  spaced  "} {
		if got := SplitParts(s, 4); len(got) != 1 || got[0] != strings.TrimSpace(s) {
			t.Errorf("%q -> %q", s, got)
		}
	}
	if got := SplitParts("   ", 4); got != nil {
		t.Errorf("blank -> %q", got)
	}
}
