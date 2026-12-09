package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Pastes reach a desk session whole and in order, over a slow link and one
// that drops, or the operator is told why not.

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

// bracketing has the session's program ask for bracketed pastes, as nano
// and Claude Code do.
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

// A 200 KB paste on a slow link that drops with 50 KB of it across (as
// fleetd drops a client whose pong is stuck behind a long paste): it
// arrives whole on exactly one connection, and half of it on none, whose
// program would wait for the rest of the paste for ever: the hang.
func TestALongPasteSurvivesASlowLinkThatDrops(t *testing.T) {
	fastRetry(t)
	r := newRig(t, 120, 30)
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

// A file's path typed while the link is down (a Ctrl+V upload that ends
// while the terminal reconnects): it is typed once the link is back.
func TestWhatIsTypedWhileTheLinkIsDownGoesOnceItIsBack(t *testing.T) {
	fastRetry(t)
	r := newRig(t, 120, 30)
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

// A paste is one message to fleetd, whole, and keys typed while it is on
// its way go together in one more: not a message per piece the emulator
// wrote.
func TestAPasteIsOneMessageAndKeysQueuedBehindItAnother(t *testing.T) {
	fastRetry(t)
	r := newRig(t, 120, 30)
	r.press("enter")
	ft := r.term("api")
	bracketing(r, ft, "api")
	r.f.SlowTerm(time.Millisecond)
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

// A 2 MB paste on a fast link goes in a few messages, each under fleetd's
// 1 MiB read limit. In 32 KB pieces it outruns the 64 writes fleetd keeps
// pending for tmux (term.Session), which drops the rest: its end with it.
func TestABigPasteIsAFewMessagesUnderFleetdsLimit(t *testing.T) {
	r := newRig(t, 120, 30)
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
