package shell

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/ext/kit"
	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

func probeTwo(t *testing.T) (*linked, *linked, *stage) {
	a, b := &linked{page: page{title: "Chat"}}, &linked{page: page{title: "Mail"}}
	m := linkedTab(b)
	m.Needs = "mail"
	return a, b, newStage(t, as("ram", false, "mail"), nil, linkedTab(a), m)
}

func TestProbeOtherScreensOKDoesNotClear(t *testing.T) {
	a, b, s := probeTwo(t)
	b.l.Failed = s.at
	s.pass(time.Second)
	a.l.OK = s.at
	s.pass(time.Second)
	s.says("offline since 15:04")
}

func TestProbeShellsOKDoesNotClear(t *testing.T) {
	_, b, s := probeTwo(t)
	b.l.Failed = s.at
	s.pass(2 * time.Second)
	s.run(s.ask())
	s.pass(time.Second)
	s.says("offline since 15:04")
}

func TestProbeOutstandingWhileOlderFails(t *testing.T) {
	a, _, s := probeTwo(t)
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
func TestProbeOldOKAfterFailure(t *testing.T) {
	a, _, s := probeTwo(t)
	old := s.at
	s.pass(5 * time.Second)
	a.l.Failed = s.at
	s.pass(time.Second)
	a.l.OK = old
	s.pass(time.Second)
	s.says("offline since 15:04")
}

func TestProbeFutureOKHidesFailure(t *testing.T) {
	a, _, s := probeTwo(t)
	a.l.OK = s.at.Add(time.Hour)
	s.pass(time.Second)
	a.l.Failed = s.at
	s.pass(time.Second)
	s.says("offline since 15:04")
}

func TestProbeFutureOKOfOneHidesOther(t *testing.T) {
	a, b, s := probeTwo(t)
	a.l.OK = s.at.Add(time.Hour)
	b.l.Failed = s.at
	s.pass(time.Second)
	s.says("offline since 15:04")
}

func TestProbeFutureFailureIsClearedByOK(t *testing.T) {
	a, _, s := probeTwo(t)
	a.l.Failed = s.at.Add(time.Hour)
	s.pass(2 * time.Second)
	if strings.Contains(s.bars(), "16:0") {
		t.Errorf("offline since a time to come: %q", s.bars())
	}
	a.l.OK = s.at
	s.pass(time.Second)
	s.says("● live")
}

func TestProbeFutureSentIsNeverSlow(t *testing.T) {
	a, _, s := probeTwo(t)
	a.l.Sent = s.at.Add(time.Hour)
	s.pass(time.Minute)
	if strings.Contains(s.bars(), "live") {
		t.Errorf("a minute without an answer: %q", s.bars())
	}
}

func TestProbeClockSetBackScreen(t *testing.T) {
	a, _, s := probeTwo(t)
	a.l.OK = s.at
	s.pass(time.Second)
	s.at = s.at.Add(-time.Hour)
	s.next = s.at.Add(time.Hour)
	s.pass(time.Second)
	a.l.Failed = s.at
	s.pass(time.Second)
	s.says("offline since 14:04")
}

func TestProbeClockSetBackOwn(t *testing.T) {
	a, _, s := probeTwo(t)
	a.l.OK = s.at
	s.pass(time.Second)
	s.run(s.ask())
	s.at = s.at.Add(-time.Hour)
	s.err = errors.New("dial tcp: connection refused")
	s.run(s.ask())
	s.pass(time.Second)
	if strings.Contains(s.bars(), "live") {
		t.Errorf("the program's own ask failed: %q", s.bars())
	}
	s.has("▲ cannot reach")
}

func TestProbeSinceAfterTheOlderFailureCloses(t *testing.T) {
	a, b, s := probeTwo(t)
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

type probePanics struct{ linked }

func (p *probePanics) Link() Link { panic("boom") }

func TestProbePanicInLink(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Errorf("a panic in Link ends the program: %v", r)
		}
	}()
	s := newStage(t, as("ram", false), nil, Tab{New: func() screen.Screen { return &probePanics{} }})
	_ = s
}

func TestProbeNoFlicker(t *testing.T) {
	for _, took := range []time.Duration{2900 * time.Millisecond, 3100 * time.Millisecond} {
		a, _, s := probeTwo(t)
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

func TestProbeWidths(t *testing.T) {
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

func TestProbeForgottenSlownessIsKept(t *testing.T) {
	a, _, s := probeTwo(t)
	a.l = Link{OK: s.at, Took: 5 * time.Second}
	s.pass(time.Second)
	s.says("● slow")
	a.l = Link{}
	s.pass(time.Second)
	s.says("● slow")
}

func TestProbeAlternating(t *testing.T) {
	a, _, s := probeTwo(t)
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
	t.Logf("20 answers, %d changes of the word", flips)
}

var _ = fmt.Sprint
