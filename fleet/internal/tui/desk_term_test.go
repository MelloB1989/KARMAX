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
	old := minBackTerm
	minBackTerm = 10 * time.Millisecond
	t.Cleanup(func() { minBackTerm = old })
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

// cutInHalf says whether a terminal got a paste's start without its end.
func cutInHalf(ft *fleetapi.FakeTerm) bool {
	s := ft.TypedText()
	return strings.Count(s, pasteOpen) != strings.Count(s, pasteClose)
}

func typedSummary(ft *fleetapi.FakeTerm) string {
	s := ft.TypedText()
	return fmt.Sprintf("%d bytes in %d sends, %d opens, %d closes", len(s), ft.Sends(), strings.Count(s, pasteOpen), strings.Count(s, pasteClose))
}

// A 200 KB paste on a slow link that drops in the middle of it: the session
// gets it whole on the next connection, and no connection gets half of one
// (its program would wait for the rest of the paste forever: the hang).
func TestALongPasteSurvivesASlowLinkThatDrops(t *testing.T) {
	fastRetry(t)
	r := newRig(t, 120, 30)
	r.press("enter")
	ft := r.term("api")
	bracketing(r, ft, "api")
	r.f.SlowTerm(2 * time.Millisecond) // 200 KB takes 0.4 s
	ft.Close()                         // the next terminal is on the slow link
	ft2 := newTerm(r, "api", ft)
	text := pasteText(200 << 10)
	r.send(tea.PasteMsg{Content: text})
	time.Sleep(100 * time.Millisecond)
	ft2.Close() // the link drops while the paste is on its way
	ft3 := newTerm(r, "api", ft2)
	want := pasteOpen + text + pasteClose
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(ft3.TypedText(), want) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(ft3.TypedText(), want) {
		t.Errorf("the paste never arrived whole: the dropped link got %s; the next one %s", typedSummary(ft2), typedSummary(ft3))
	}
	for i, f := range []*fleetapi.FakeTerm{ft2, ft3} {
		if cutInHalf(f) {
			t.Errorf("connection %d got half a paste (%s): its program waits for the rest", i+1, typedSummary(f))
		}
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
	eventually(t, "the terminal down", func() bool { st, _, _ := r.d.term("api").status(); return st == termDown })
	path := "/home/op/.karmax/fleet/desk-paste/clipboard-120000.png"
	r.send(deskPastedMsg{session: "api", kind: "image", paths: []string{path}, names: []string{"clipboard-120000.png"}, bytes: 2048})
	time.Sleep(50 * time.Millisecond)
	r.f.TermDown(false)
	ft2 := newTerm(r, "api", ft)
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(ft2.TypedText(), path) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !strings.Contains(ft2.TypedText(), path) {
		t.Fatalf("the path typed while the link was down never arrived: the new terminal got %q", ft2.TypedText())
	}
}

// A paste is one message to fleetd, whole, and keys typed while it is on
// its way go together in one more: not one send per piece the emulator
// wrote. A 2 MB paste in 32 KB pieces outruns fleetd's 64 pending writes
// (term.Session) on a fast link, and it drops the paste's end.
func TestAPasteIsOneSendAndKeysQueuedBehindItAnother(t *testing.T) {
	fastRetry(t)
	r := newRig(t, 120, 30)
	r.press("enter")
	ft := r.term("api")
	bracketing(r, ft, "api")
	r.f.SlowTerm(time.Millisecond)
	ft.Close()
	ft2 := newTerm(r, "api", ft)
	text := pasteText(200 << 10)
	before := ft2.Sends()
	r.send(tea.PasteMsg{Content: text})
	r.press("h", "e", "l", "l", "o")
	want := pasteOpen + text + pasteClose + "hello"
	eventually(t, "the paste and the keys", typedIn(ft2, want))
	if n := ft2.Sends() - before; n > 2 {
		t.Fatalf("%d sends for a paste and five keys behind it, want 2 at most", n)
	}
}
