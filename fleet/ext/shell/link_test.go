package shell

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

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
