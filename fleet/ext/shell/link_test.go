package shell

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/ext/kit"
	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

// linked is a page that reports its link.
type linked struct {
	page
	l Link
}

func (p *linked) Link() Link { return p.l }

func linkedTab(p *linked) Tab { return Tab{New: func() screen.Screen { return p }} }

// bars is the line with the tabs and the link, without color.
func (s *stage) bars() string { return strings.Split(s.shot(), "\n")[1] }

func (s *stage) says(want string) {
	s.t.Helper()
	if got := strings.TrimRight(s.bars(), " │"); !strings.HasSuffix(got, " "+want) {
		s.t.Errorf("at %s want %q at the end of %q", s.at.Format("15:04:05"), want, got)
	}
}

func TestTheLinkOfAScreen(t *testing.T) {
	p := &linked{page: page{title: "Chat"}}
	s := newStage(t, as("ram", false), nil, linkedTab(p))
	s.says("● live")
	sent := func() { p.l.Sent = s.at }
	ok := func() { p.l = Link{OK: s.at, Took: s.at.Sub(p.l.Sent), Failed: p.l.Failed} }
	fail := func() { p.l.Sent, p.l.Failed = time.Time{}, s.at }
	const tick = time.Second

	sent()
	s.pass(3 * tick)
	s.says("● live") // not over the limit
	s.pass(tick)
	s.says("● slow")
	sent() // another request is no answer
	s.pass(tick)
	s.says("● slow")
	p.l.Sent = time.Time{} // nor is giving up
	s.pass(tick)
	s.says("● slow")
	sent()
	s.pass(tick)
	ok()
	s.pass(tick)
	s.says("● live")

	sent()
	s.pass(5 * tick)
	ok()
	s.pass(10 * tick)
	s.says("● slow") // the last answer took that long
	sent()
	s.pass(tick)
	s.says("● slow")
	ok()
	s.pass(tick)
	s.says("● live")

	sent()
	s.pass(5 * tick)
	s.says("● slow")
	fail()
	s.pass(tick)
	s.says("● chat offline since 15:04")
	s.lacks("▲") // the program's own ask is fine
	sent()
	s.pass(5 * tick)
	s.says("● chat offline since 15:04") // worse than slow
	ok()
	s.pass(tick)
	s.says("● slow")
	sent()
	ok()
	s.pass(tick)
	s.says("● live")

	fail() // from live at once
	s.send(tea.FocusMsg{})
	s.says("● chat offline since 15:04")
	s.pass(tick)
	sent()
	ok()
	s.pass(tick)
	s.says("● live")
}

func TestOfflineSinceTheFirstFailure(t *testing.T) {
	p := &linked{page: page{title: "Chat"}}
	s := newStage(t, as("ram", false), nil, linkedTab(p))
	s.err = errors.New("dial tcp: connection refused")
	s.pass(time.Minute) // 15:05:05, the program's own ask fails
	p.l.Failed = s.at
	for range 5 {
		s.pass(time.Minute)
		p.l.Failed = s.at
	}
	s.says("● offline since 15:05")
	s.has("▲ cannot reach the fleet")

	// The screen has an answer after the program's last ask.
	s.next = s.at.Add(time.Hour)
	s.pass(time.Second)
	p.l.OK = s.at
	s.pass(time.Second)
	s.says("● live")
	s.lacks("▲")

	// The next failure counts from its own time.
	s.pass(2 * time.Minute)
	p.l.Failed = s.at
	s.pass(time.Second)
	s.says("● chat offline since 15:12")
	s.next = s.at // and the program's own ask fails again
	s.pass(time.Second)
	s.says("● offline since 15:12")
	s.has("▲ cannot reach the fleet")

	// Its own answer ends its own failure only.
	s.err, s.next = nil, s.at
	s.pass(20 * time.Second)
	s.says("● chat offline since 15:12")
	s.lacks("▲")
	p.l.OK = s.at
	s.pass(time.Second)
	s.says("● live")
}

func TestTheOwnAnswerDoesNotClearAScreensFailure(t *testing.T) {
	p := &linked{page: page{title: "Chat"}}
	s := newStage(t, as("ram", false), nil, linkedTab(p))
	s.pass(time.Second)
	p.l.Failed = s.at
	s.suspect.Store(true) // as its transport does
	n := s.n
	s.pass(5 * time.Minute)
	if s.n == n || s.own.OK.Before(p.l.Failed) {
		t.Fatal("the program did not ask after the failure")
	}
	s.says("● chat offline since 15:04")
	s.lacks("live", "▲")
	p.l = Link{} // forgetting it is no answer
	s.pass(time.Second)
	s.says("● chat offline since 15:04")

	p.l = Link{OK: s.at}
	s.pass(time.Second)
	s.says("● live")

	p.l.Sent = s.at
	s.pass(4 * time.Second)
	p.l.Sent = time.Time{}
	s.pass(5 * time.Minute) // nor does it clear slowness
	s.says("● slow")
	p.l.OK = s.at
	s.pass(time.Second)
	s.says("● live")
}

func TestTheProgramsOwnAskIsSlow(t *testing.T) {
	p := &linked{page: page{title: "Chat"}}
	s := newStage(t, as("ram", false), nil, linkedTab(p))
	p.l.OK = s.at
	s.asking, s.asked = true, s.at // no answer yet
	s.pass(3 * time.Second)
	s.says("● live")
	s.pass(time.Second)
	s.says("● slow")
	s.send(seenMsg{seen: s.see})
	s.says("● slow") // it took 4 s
	s.pass(time.Second)
	s.run(s.ask())
	s.says("● live")

	s.err = &screen.StatusError{Status: 401, Text: "token expired"}
	s.run(s.ask())
	s.says("● refused")
	s.has("sign in again")
}

func TestScreensThatDisagree(t *testing.T) {
	chat, mail := &linked{page: page{title: "Chat"}}, &linked{page: page{title: "Mail"}}
	m := linkedTab(mail)
	m.Needs = "mail"
	s := newStage(t, as("ram", false, "mail"), nil, linkedTab(chat), m)
	chat.l.OK = s.at
	mail.l.Sent = s.at
	s.pass(4 * time.Second)
	s.says("● slow")
	chat.l.OK = s.at // one quick answer does not make the other one quick
	s.pass(time.Second)
	s.says("● slow")

	mail.l = Link{Failed: s.at}
	s.pass(time.Second)
	s.says("● mail offline since 15:04")
	chat.l.OK = s.at // another screen's answer
	s.pass(time.Second)
	s.says("● mail offline since 15:04")
	chat.l.Failed = s.at
	s.pass(time.Second)
	s.says("● chat +1 offline since 15:04")
	chat.l.OK = s.at
	s.pass(time.Second)
	s.says("● mail offline since 15:04")

	// The tab closes, and what it knew goes with it.
	s.see = as("ram", false)
	s.run(s.ask())
	s.lacks("Mail")
	s.says("● live")
}

func TestAClosedScreenTakesItsLinkWithIt(t *testing.T) {
	chat, mail := &linked{page: page{title: "Chat"}}, &linked{page: page{title: "Mail"}}
	m := linkedTab(mail)
	m.Needs = "mail"
	s := newStage(t, as("ram", false, "mail"), nil, linkedTab(chat), m)
	s.pass(time.Second)
	chat.l.OK, mail.l.Failed = s.at, s.at
	s.pass(time.Second)
	s.says("● mail offline since 15:04")
	s.see = as("ram", false)
	s.run(s.ask())
	s.says("● live")
}

func TestWithoutAReportTheLineStaysAsItWas(t *testing.T) {
	quiet := &linked{page: page{title: "Conversations"}} // reports the zero Link
	s := newStage(t, as("ram", false), nil, linkedTab(quiet))
	s.asking, s.asked = true, s.at
	s.pass(10 * time.Second)
	s.says("● live")
	s.err = errors.New("dial tcp: connection refused")
	s.run(s.ask())
	s.says("● offline")
	s.send(tea.WindowSizeMsg{Width: 24, Height: 24})
	s.says("●")
}

func TestTheLinkIsAWordInANarrowWindow(t *testing.T) {
	p := &linked{page: page{title: "Conversations"}}
	s := newStage(t, as("ram", false), nil, linkedTab(p), tabOf(&page{title: "Releases"}), tabOf(&page{title: "Settings"}))
	at := s.at
	for _, c := range []struct {
		l          Link
		wide, slim string
	}{
		{Link{OK: at}, "● live", "● live"},
		{Link{OK: at, Took: 4 * time.Second}, "● slow", "● slow"},
		{Link{Failed: at.Add(time.Second)}, "● conversations offline since 15:04", "● offline"},
	} {
		p.l = c.l
		for w := 24; w <= 100; w++ {
			s.send(tea.WindowSizeMsg{Width: w, Height: 24})
			switch {
			case w >= 90:
				s.says(c.wide)
			case w <= 48:
				s.says(c.slim)
			}
			for _, l := range strings.Split(strings.TrimSuffix(s.shot(), "\n"), "\n") {
				if n := len([]rune(l)); n != w {
					t.Fatalf("a line of %d cells in a window of %d: %q", n, w, l)
				}
			}
		}
	}
}

func two(t *testing.T) (*linked, *linked, *stage) {
	a, b := &linked{page: page{title: "Chat"}}, &linked{page: page{title: "Mail"}}
	m := linkedTab(b)
	m.Needs = "mail"
	return a, b, newStage(t, as("ram", false, "mail"), nil, linkedTab(a), m)
}

func TestLinkOtherScreensOKDoesNotClear(t *testing.T) {
	a, b, s := two(t)
	b.l.Failed = s.at
	s.pass(time.Second)
	a.l.OK = s.at
	s.pass(time.Second)
	s.says("offline since 15:04")
}

func TestLinkShellsOKDoesNotClear(t *testing.T) {
	_, b, s := two(t)
	b.l.Failed = s.at
	s.pass(2 * time.Second)
	s.run(s.ask())
	s.pass(time.Second)
	s.says("offline since 15:04")
}

func TestLinkOutstandingWhileOlderFails(t *testing.T) {
	a, _, s := two(t)
	a.l.Sent = s.at.Add(time.Second)
	s.pass(2 * time.Second)
	a.l.Failed = s.at
	s.pass(5 * time.Second)
	s.says("offline since 15:04")
	a.l = Link{OK: s.at, Took: time.Second, Failed: a.l.Failed}
	s.pass(time.Second)
	s.says("● live")
}

// The failed screen's older answer is noted after the failure, with its own time.
func TestLinkOldOKAfterFailure(t *testing.T) {
	a, _, s := two(t)
	old := s.at
	s.pass(5 * time.Second)
	a.l.Failed = s.at
	s.pass(time.Second)
	a.l.OK = old
	s.pass(time.Second)
	s.says("offline since 15:04")
}

func TestLinkFutureOKHidesFailure(t *testing.T) {
	a, _, s := two(t)
	a.l.OK = s.at.Add(time.Hour)
	s.pass(time.Second)
	a.l.Failed = s.at
	s.pass(time.Second)
	s.says("offline since 15:04")
}

func TestLinkFutureOKOfOneHidesOther(t *testing.T) {
	a, b, s := two(t)
	a.l.OK = s.at.Add(time.Hour)
	b.l.Failed = s.at
	s.pass(time.Second)
	s.says("offline since 15:04")
}

func TestLinkFutureFailureIsClearedByOK(t *testing.T) {
	a, _, s := two(t)
	a.l.Failed = s.at.Add(time.Hour)
	s.pass(2 * time.Second)
	if strings.Contains(s.bars(), "16:0") {
		t.Errorf("offline since a time to come: %q", s.bars())
	}
	a.l.OK = s.at
	s.pass(time.Second)
	s.says("● live")
}

func TestLinkFutureSentIsNeverSlow(t *testing.T) {
	a, _, s := two(t)
	a.l.Sent = s.at.Add(time.Hour)
	s.pass(time.Minute)
	if strings.Contains(s.bars(), "live") {
		t.Errorf("a minute without an answer: %q", s.bars())
	}
}

func TestLinkSinceAfterTheOlderFailureCloses(t *testing.T) {
	a, b, s := two(t)
	b.l.Failed = s.at
	s.pass(10 * time.Minute)
	a.l.Failed = s.at
	s.pass(time.Second)
	s.says("offline since 15:04")
	s.see = as("ram", false)
	s.run(s.ask())
	s.pass(time.Second)
	s.says("offline since 15:14")
}

type panics struct{ linked }

func (p *panics) Link() Link { panic("boom") }

func TestLinkPanicInLink(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("a panic in Link ends the program: %v", r)
		}
	}()
	s := newStage(t, as("ram", false), nil, Tab{New: func() screen.Screen { return &panics{linked{page: page{title: "Chat"}}} }})
	s.pass(time.Minute)
	s.says("● chat offline since 15:04")
}

func TestLinkNoFlicker(t *testing.T) {
	for _, took := range []time.Duration{2900 * time.Millisecond, 3100 * time.Millisecond} {
		a, _, s := two(t)
		var seen []string
		const step = 100 * time.Millisecond
		a.l.Sent = s.at
		for i := 0; i < 600; i++ {
			s.at = s.at.Add(step)
			if s.at.Sub(a.l.Sent) >= took {
				a.l = Link{OK: s.at, Took: s.at.Sub(a.l.Sent), Sent: s.at}
				s.send(tea.FocusMsg{})
			}
			if i%10 == 9 {
				s.send(clockMsg{})
			}
			f := strings.Fields(strings.TrimRight(s.bars(), " │"))
			if w := f[len(f)-1]; len(seen) == 0 || seen[len(seen)-1] != w {
				seen = append(seen, w)
			}
		}
		t.Logf("%s: %v", took, seen)
		if len(seen) > 2 {
			t.Errorf("%s flickers: %v", took, seen)
		}
	}
}

func TestLinkWidths(t *testing.T) {
	for _, name := range []string{"Chat", "会話と通知の一覧", "👩‍👩‍👧 families", "Conversations"} {
		p := &linked{page: page{title: name, count: 120}}
		q := &linked{page: page{title: "設定設定", count: 3}}
		s := newStage(t, as("ram", false), nil, linkedTab(p), linkedTab(q), tabOf(&page{title: "Releases"}))
		for _, l := range []Link{{OK: s.at}, {OK: s.at, Took: 5 * time.Second}, {Failed: s.at.Add(time.Second)}} {
			p.l = l
			for w := 24; w <= 200; w++ {
				s.send(tea.WindowSizeMsg{Width: w, Height: 24})
				for _, r := range strings.Split(s.render(), "\n") {
					if kit.Width(r) != w {
						t.Fatalf("%s w=%d got %d: %q", name, w, kit.Width(r), r)
					}
				}
				_, _, ws := s.link()
				word := ws[len(ws)-1]
				if !strings.Contains(s.bars(), " "+word) {
					t.Fatalf("%s w=%d no %q: %q", name, w, word, s.bars())
				}
			}
		}
	}
}

func TestLinkForgottenSlownessIsKept(t *testing.T) {
	a, _, s := two(t)
	a.l = Link{OK: s.at, Took: 5 * time.Second}
	s.pass(time.Second)
	s.says("● slow")
	a.l = Link{}
	s.pass(time.Second)
	s.says("● slow")
}

func TestLinkAlternating(t *testing.T) {
	a, _, s := two(t)
	flips, last := 0, ""
	for i := 0; i < 20; i++ {
		took := 2900 * time.Millisecond
		if i%2 == 1 {
			took = 3100 * time.Millisecond
		}
		a.l.Sent = s.at
		s.send(tea.FocusMsg{})
		s.at = s.at.Add(took)
		a.l = Link{OK: s.at, Took: took}
		s.send(tea.FocusMsg{})
		f := strings.Fields(strings.TrimRight(s.bars(), " │"))
		if w := f[len(f)-1]; w != last {
			flips, last = flips+1, w
		}
	}
	if flips > 2 { // live, then slow
		t.Errorf("20 answers, %d changes of the word", flips)
	}
}

func TestLinkTimesToComeKeepTheirOrder(t *testing.T) {
	a, _, s := two(t)
	a.l = Link{Failed: s.at.Add(time.Hour), OK: s.at.Add(time.Hour + time.Second)}
	s.pass(time.Second)
	s.says("● live")
	a.l.Failed = s.at.Add(2 * time.Hour)
	s.pass(time.Minute)
	s.says("● chat offline since 15:04")
	a.l.OK = s.at.Add(3 * time.Hour)
	s.pass(time.Second)
	s.says("● live")
}

func TestLinkSlowEndsOnlyWithAQuickAnswer(t *testing.T) {
	a, _, s := two(t)
	for _, c := range []struct {
		took time.Duration
		want string
	}{
		{2900 * time.Millisecond, "● live"}, {3100 * time.Millisecond, "● slow"}, {2900 * time.Millisecond, "● slow"},
		{2 * time.Second, "● slow"}, {1900 * time.Millisecond, "● live"}, {2900 * time.Millisecond, "● live"},
	} {
		a.l = Link{OK: s.at, Took: c.took}
		s.pass(time.Second)
		s.says(c.want)
	}
	a.l = Link{OK: s.at, Took: 4 * time.Second}
	s.pass(time.Second)
	a.l.Failed = s.at
	s.pass(time.Second)
	s.says("● chat offline since 15:04")
	a.l.OK, a.l.Took = s.at, 2500*time.Millisecond // an answer, but not a quick one
	s.pass(time.Second)
	s.says("● slow")
}
