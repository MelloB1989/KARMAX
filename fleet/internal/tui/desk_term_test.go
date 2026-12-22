package tui

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/clipboard"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

const (
	pasteOpen  = "\x1b[200~"
	pasteClose = "\x1b[201~"
)

// pasteText is n bytes of lines, as a long paste is.
func pasteText(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "line %06d of a long paste, the quick brown fox jumps over the lazy dog\n", i)
	}
	return b.String()[:n]
}

// bracketing has the session's program ask for bracketed pastes, as nano and Claude Code do.
func bracketing(r *deskRig, ft *fleetapi.FakeTerm, name string) {
	r.t.Helper()
	ft.Emit([]byte("\x1b[?2004hbracketing\r\n"))
	eventually(r.t, "the program's paste mode", func() bool {
		return strings.Contains(ansi.Strip(r.d.term(name).emu.Render()), "bracketing")
	})
}

// fastRetry makes a lost terminal come back at once.
func fastRetry(t *testing.T) {
	lo, hi := minBackTerm, maxBackTerm
	minBackTerm, maxBackTerm = 10*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() { minBackTerm, maxBackTerm = lo, hi })
}

// pasteRig is a desk rig whose terminals stop with the test, so none redials into the next.
func pasteRig(t *testing.T) *deskRig {
	r := newRig(t, 120, 30)
	t.Cleanup(func() {
		r.d.mgr.mu.Lock()
		ts := make([]*deskTerm, 0, len(r.d.mgr.terms))
		for _, tm := range r.d.mgr.terms {
			ts = append(ts, tm)
		}
		r.d.mgr.mu.Unlock()
		for _, tm := range ts {
			r.d.mgr.drop(tm)
		}
	})
	return r
}

// notices is what tm's outbox says, from now on.
func notices(tm *deskTerm) <-chan string {
	ch := make(chan string, 16)
	tm.box.mu.Lock()
	tm.box.say = func(s string) { ch <- s }
	tm.box.mu.Unlock()
	return ch
}

func heard(t *testing.T, ch <-chan string) string {
	t.Helper()
	select {
	case s := <-ch:
		return s
	case <-time.After(3 * time.Second):
		t.Fatal("no notice")
	}
	return ""
}

// newTerm waits for name's terminal after old to be live: the link back.
func newTerm(r *deskRig, name string, old *fleetapi.FakeTerm) *fleetapi.FakeTerm {
	r.t.Helper()
	var ft *fleetapi.FakeTerm
	eventually(r.t, name+"'s new terminal", func() bool {
		ft = r.f.DeskTermOf(name)
		st, _, _ := r.d.term(name).status()
		return ft != nil && ft != old && st == termLive
	})
	return ft
}

// halves is how many pastes a terminal got the start of without the end.
func halves(ft *fleetapi.FakeTerm) int {
	s := ft.TypedText()
	return strings.Count(s, pasteOpen) - strings.Count(s, pasteClose)
}

func typedSummary(ft *fleetapi.FakeTerm) string {
	s := ft.TypedText()
	return fmt.Sprintf("%d bytes in %d messages, %d opens, %d closes", len(s), len(ft.Sends()), strings.Count(s, pasteOpen), strings.Count(s, pasteClose))
}

func waitTyped(ft *fleetapi.FakeTerm, want string, d time.Duration) bool {
	for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if strings.Contains(ft.TypedText(), want) {
			return true
		}
	}
	return false
}

// A link cut 50 KB into a 200 KB paste: whole on one connection, half on none (half is the hang).
func TestALongPasteSurvivesASlowLinkThatDrops(t *testing.T) {
	// Not parallel: sets minBackTerm, maxBackTerm.
	fastRetry(t)
	r := pasteRig(t)
	r.press("enter")
	ft := r.term("api")
	bracketing(r, ft, "api")
	r.f.SlowTerm(time.Millisecond)
	ft.Close() // the next terminal is on the slow link
	ft2 := newTerm(r, "api", ft)
	ft2.CutAt(50 << 10)
	text := pasteText(200 << 10)
	r.send(tea.PasteMsg{Content: text})
	ft3 := newTerm(r, "api", ft2)
	want := pasteOpen + text + pasteClose
	waitTyped(ft3, want, 5*time.Second)
	whole := 0
	for i, f := range []*fleetapi.FakeTerm{ft2, ft3} {
		whole += strings.Count(f.TypedText(), want)
		if halves(f) != 0 {
			t.Errorf("connection %d got half a paste (%s): its program waits for the rest", i+1, typedSummary(f))
		}
	}
	if whole != 1 {
		t.Errorf("the paste arrived whole %d times, want once: the dropped link got %s; the next one %s", whole, typedSummary(ft2), typedSummary(ft3))
	}
}

// A path typed while the link is down (an upload ending mid-reconnect) is typed once it is back.
func TestWhatIsTypedWhileTheLinkIsDownGoesOnceItIsBack(t *testing.T) {
	// Not parallel: sets minBackTerm, maxBackTerm.
	fastRetry(t)
	r := pasteRig(t)
	r.press("enter")
	ft := r.term("api")
	r.f.TermDown(true)
	ft.Close()
	tm := r.d.term("api")
	eventually(t, "the terminal down", func() bool { st, _, _ := tm.status(); return st == termDown })
	path := "/home/op/.karmax/fleet/desk-paste/clipboard-120000.png"
	r.send(deskPastedMsg{session: "api", kind: "image", paths: []string{path}, names: []string{"clipboard-120000.png"}, bytes: 2048})
	r.f.TermDown(false)
	r.d.mgr.retryNow(tm) // as Enter does
	ft2 := newTerm(r, "api", ft)
	if !waitTyped(ft2, path, 3*time.Second) {
		t.Fatalf("the path typed while the link was down never arrived: the new terminal got %q", ft2.TypedText())
	}
}

// A paste is one message, and keys typed while it is on its way go in one more.
func TestAPasteIsOneMessageAndKeysQueuedBehindItAnother(t *testing.T) {
	// Not parallel: sets minBackTerm, maxBackTerm.
	fastRetry(t)
	r := pasteRig(t)
	r.press("enter")
	ft := r.term("api")
	bracketing(r, ft, "api")
	r.f.SlowTerm(5 * time.Millisecond) // the paste takes a second: the keys come meanwhile
	ft.Close()
	ft2 := newTerm(r, "api", ft)
	text := pasteText(200 << 10)
	before := len(ft2.Sends())
	r.send(tea.PasteMsg{Content: text})
	r.press("h", "e", "l", "l", "o")
	want := pasteOpen + text + pasteClose + "hello"
	if !waitTyped(ft2, want, 3*time.Second) {
		t.Fatalf("the paste and the keys did not arrive in order: %s", typedSummary(ft2))
	}
	if n := len(ft2.Sends()) - before; n > 2 {
		t.Fatalf("%d messages for a paste and five keys behind it, want 2 at most", n)
	}
}

// A 2 MB paste is a few messages under 1 MiB; in 32 KB pieces it overran fleetd's 64 pending writes.
func TestABigPasteIsAFewMessagesUnderFleetdsLimit(t *testing.T) {
	t.Parallel()
	r := pasteRig(t)
	r.press("enter")
	ft := r.term("api")
	bracketing(r, ft, "api")
	text := pasteText(2 << 20)
	before := len(ft.Sends())
	r.send(tea.PasteMsg{Content: text})
	if !waitTyped(ft, pasteOpen+text+pasteClose, 5*time.Second) {
		t.Fatalf("the 2 MB paste did not arrive whole: %s", typedSummary(ft))
	}
	sends := ft.Sends()[before:]
	if len(sends) > 4 {
		t.Errorf("%d messages for a 2 MB paste, want 4 at most", len(sends))
	}
	for _, n := range sends {
		if n >= 1<<20 {
			t.Errorf("a %d-byte message: fleetd reads 1 MiB at most", n)
		}
	}
}

// A paste that waited goes after the answers to tmux's attach queries, or tmux drops its bracket.
func TestAPasteThatWaitedGoesAfterTmuxsQueriesAreAnswered(t *testing.T) {
	// Not parallel: sets minBackTerm, maxBackTerm.
	fastRetry(t)
	r := pasteRig(t)
	r.press("enter")
	ft := r.term("api")
	bracketing(r, ft, "api")
	r.f.TermDown(true)
	ft.Close()
	tm := r.d.term("api")
	eventually(t, "the terminal down", func() bool { st, _, _ := tm.status(); return st == termDown })
	r.send(tea.PasteMsg{Content: "pasted while down\n"})
	if !strings.Contains(r.d.toast.Text, "once its link is back") {
		t.Errorf("toast %q: the operator is not told the paste waits", r.d.toast.Text)
	}
	r.f.TermGreeting("\x1b[c") // DA1, as tmux asks
	r.f.TermDown(false)
	r.d.mgr.retryNow(tm)
	ft2 := newTerm(r, "api", ft)
	want := pasteOpen + "pasted while down\n" + pasteClose
	if !waitTyped(ft2, want, 3*time.Second) {
		t.Fatalf("the paste never arrived: %q", ft2.TypedText())
	}
	got := ft2.TypedText()
	if a, p := strings.Index(got, "\x1b[?"), strings.Index(got, pasteOpen); a < 0 || a > p {
		t.Fatalf("the paste went before the answer to tmux's query: %q", got)
	}
}

// A multi-part paste cut after its first part goes on, on the next connection, where it stopped.
func TestABigPasteCutBetweenPartsGoesOnWhereItStopped(t *testing.T) {
	// Not parallel: sets partMax, minBackTerm, maxBackTerm.
	fastRetry(t)
	old := partMax
	partMax = 64 << 10
	t.Cleanup(func() { partMax = old })
	r := pasteRig(t)
	r.press("enter")
	ft := r.term("api")
	bracketing(r, ft, "api")
	r.f.SlowTerm(time.Millisecond)
	ft.Close()
	ft2 := newTerm(r, "api", ft)
	ft2.CutAt(100 << 10) // the first 64 KB read, the second part lost on its way
	text := pasteText(200 << 10)
	r.send(tea.PasteMsg{Content: text})
	ft3 := newTerm(r, "api", ft2)
	want := pasteOpen + text + pasteClose
	end := time.Now().Add(5 * time.Second)
	for ft2.TypedText()+ft3.TypedText() != want && time.Now().Before(end) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := ft2.TypedText() + ft3.TypedText(); got != want {
		t.Fatalf("the two connections got %s and %s: not the paste once, in order", typedSummary(ft2), typedSummary(ft3))
	}
	if len(ft2.Sends()) != 1 {
		t.Fatalf("the cut link got %s, want the first part alone", typedSummary(ft2))
	}
}

// A paste the link keeps failing is given up after three tries, its bracket closed, and said.
func TestAPasteTheLinkKeepsFailingIsClosedAndSaid(t *testing.T) {
	// Not parallel: sets partMax, minBackTerm, maxBackTerm.
	fastRetry(t)
	old := partMax
	partMax = 64 << 10
	t.Cleanup(func() { partMax = old })
	r := pasteRig(t)
	r.press("enter")
	ft := r.term("api")
	bracketing(r, ft, "api")
	r.f.SlowTerm(time.Millisecond)
	ft.Close()
	ft2 := newTerm(r, "api", ft)
	ft2.CutAt(100 << 10)
	r.f.CutTermsAt(10 << 10) // the links after it fail every part
	said := notices(r.d.term("api"))
	r.send(tea.PasteMsg{Content: pasteText(200 << 10)})
	if note := heard(t, said); !strings.Contains(note, "check it arrived whole") {
		t.Fatalf("notice %q, want the link lost just as the first part landed", note)
	}
	if note := heard(t, said); !strings.Contains(note, "cut short at 64 KB") {
		t.Fatalf("notice %q", note)
	}
	var last *fleetapi.FakeTerm
	eventually(t, "the paste closed", func() bool {
		last = r.f.DeskTermOf("api")
		return strings.Contains(last.TypedText(), pasteClose)
	})
	if halves(ft2) != 1 || last.TypedText() != pasteClose {
		t.Fatalf("the opened paste was not closed alone: the first link got %s, the last %q", typedSummary(ft2), last.TypedText())
	}
	r.d.mgr.note("api", "a paste was cut short")
	r.send(deskPaintMsg{})
	if r.d.toast.Text != "api: a paste was cut short" || !r.d.toast.Err {
		t.Fatalf("a notice's toast: %+v", r.d.toast)
	}
}

// A paste into a session another terminal holds, or too long, says so at once.
func TestAPasteThatCannotBeTypedSaysWhy(t *testing.T) {
	// Not parallel: sets maxPaste.
	r := pasteRig(t)
	r.press("enter")
	ft := r.term("api")
	old := maxPaste
	maxPaste = 1 << 10
	t.Cleanup(func() { maxPaste = old })
	r.send(tea.PasteMsg{Content: pasteText(2 << 10)})
	if !strings.Contains(r.d.toast.Text, "too long to type") || !r.d.toast.Err {
		t.Errorf("a paste too long: toast %+v", r.d.toast)
	}
	ft.EmitFrame(fleetapi.TermFrame{Type: fleetapi.FrameReleased, Holder: "op (laptop)"})
	eventually(t, "released", func() bool { st, _, _ := r.d.term("api").status(); return st == termReleased })
	r.send(tea.PasteMsg{Content: "words"})
	if !strings.Contains(r.d.toast.Text, "op (laptop) has api's keyboard") || !r.d.toast.Err {
		t.Errorf("a paste into a watched session: toast %+v", r.d.toast)
	}
	if strings.Contains(ft.TypedText(), "words") {
		t.Error("typed into a session another terminal holds")
	}
}

// A paste the link never takes is dropped after a while, and said.
func TestAPasteThatWaitsTooLongIsDroppedAndSaid(t *testing.T) {
	// Not parallel: sets pasteKeep, minBackTerm, maxBackTerm.
	old := pasteKeep
	pasteKeep = 50 * time.Millisecond
	t.Cleanup(func() { pasteKeep = old })
	fastRetry(t)
	r := pasteRig(t)
	r.press("enter")
	ft := r.term("api")
	r.f.TermDown(true)
	ft.Close()
	tm := r.d.term("api")
	eventually(t, "the terminal down", func() bool { st, _, _ := tm.status(); return st == termDown })
	said := notices(tm)
	r.send(tea.PasteMsg{Content: "too late"})
	if note := heard(t, said); note != "a paste of 20 B was not typed: no link for 50ms" {
		t.Fatalf("notice %q", note)
	}
}

// Ctrl+V while the link is down still sends the image; its path is typed once the link is back.
func TestCtrlVWhileTheLinkIsDownStillPastes(t *testing.T) {
	// Not parallel: sets minBackTerm, maxBackTerm.
	fastRetry(t)
	r := pasteRig(t)
	r.c.Clipboard = &fakeClip{got: clipboard.Got{Image: "x"}, png: []byte("PNGDATA")}
	r.press("enter")
	ft := r.term("api")
	r.f.TermDown(true)
	ft.Close()
	tm := r.d.term("api")
	eventually(t, "the terminal down", func() bool { st, _, _ := tm.status(); return st == termDown })
	// ctrl+v is the upload and a toast, no timer: its result is waited for however slow a loaded machine makes it.
	r.sendAll(runCmdFor(r.d.Update(deskKey("ctrl+v"), r.c), 10*time.Second))
	if n := len(deskCalls(r.f, "desk paste api clipboard-")); n != 1 {
		t.Fatalf("%d uploads", n)
	}
	if !strings.Contains(r.d.toast.Text, "typed into api once its link is back") {
		t.Errorf("toast %q", r.d.toast.Text)
	}
	r.f.TermDown(false)
	r.d.mgr.retryNow(tm)
	ft2 := newTerm(r, "api", ft)
	if !waitTyped(ft2, "/home/op/.karmax/fleet/desk-paste/clipboard-", 10*time.Second) {
		t.Fatalf("the image's path never arrived: %q", ft2.TypedText())
	}
}

// A paste that would overflow what a terminal holds is dropped whole, and said.
func TestAPasteOverTheQueueIsDroppedWhole(t *testing.T) {
	// Not parallel: sets queueMax.
	old := queueMax
	queueMax = 1 << 10
	t.Cleanup(func() { queueMax = old })
	r := pasteRig(t)
	r.press("enter")
	ft := r.term("api")
	said := notices(r.d.term("api"))
	r.send(tea.PasteMsg{Content: pasteText(2 << 10)})
	if note := heard(t, said); !strings.Contains(note, "not typed") {
		t.Fatalf("notice %q", note)
	}
	r.send(tea.PasteMsg{Content: "after"})
	if !waitTyped(ft, "after", 3*time.Second) || strings.Contains(ft.TypedText(), "line 000000") {
		t.Fatalf("typed %q: want the small paste alone", ft.TypedText())
	}
}

// A link lost just after fleetd read a paste is said once: fleetd may have lost it on the way to tmux.
func TestALinkLostJustAsAPasteLandedIsSaid(t *testing.T) {
	t.Parallel()
	var said []string
	b := newOutbox(func(s string) { said = append(said, s) })
	b.begin(time.Now())
	b.put([]byte(pasteOpen+"x"+pasteClose), time.Now())
	b.seal()
	u, p := b.next(true)
	b.sent(u, len(p))
	b.cut(time.Now())
	b.cut(time.Now())
	if len(said) != 1 || !strings.Contains(said[0], "check it arrived whole") {
		t.Fatalf("said %q", said)
	}
	b.put([]byte("k"), time.Now())
	u, p = b.next(true)
	b.sent(u, len(p))
	b.cut(time.Now().Add(landSettle))
	if len(said) != 1 {
		t.Fatalf("keys, or a paste long landed, said %q", said[1:])
	}
}

// A paste on a terminal tmux has not drawn yet is bracketed all the same: tmux strips them for a program that did not ask.
func TestAPasteBeforeTheFirstDrawIsBracketed(t *testing.T) {
	t.Parallel()
	m := newTermMgr(context.Background(), &stubClient{conns: make(chan *stubConn)})
	tm := m.get("api", 80, 24)
	if err := tm.paste("one\ntwo\n"); err != nil {
		t.Fatal(err)
	}
	tm.box.mu.Lock()
	defer tm.box.mu.Unlock()
	if len(tm.box.q) != 1 || string(tm.box.q[0].b) != pasteOpen+"one\ntwo\n"+pasteClose {
		t.Fatalf("queued %d units, the first %q", len(tm.box.q), tm.box.q[0].b)
	}
}
