package shell

import (
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

type moody struct {
	linked
	boom bool
}

func (m *moody) Link() Link {
	if m.boom {
		panic("boom")
	}
	return m.l
}

func TestProbe2PanicFailsUntilALaterOK(t *testing.T) {
	m := &moody{linked: linked{page: page{title: "Chat"}}}
	s := newStage(t, as("ram", false), nil, Tab{New: func() screen.Screen { return m }})
	m.l.OK = s.at
	s.pass(time.Second)
	s.says("● live")
	m.boom = true
	s.pass(time.Second)
	s.says("offline since 15:04")
	m.boom = false
	s.pass(time.Second)
	s.says("offline since 15:04")
	m.l.OK = s.at
	s.pass(time.Second)
	s.says("● live")
}

func TestProbe2FutureTimes(t *testing.T) {
	a, _, s := probeTwo(t)
	const h = time.Hour
	a.l = Link{OK: s.at.Add(h)}
	s.pass(time.Second)
	for i := 0; i < 3; i++ {
		a.l.Failed = s.at.Add(h)
		s.pass(3 * time.Second)
		s.says("offline since 15:04")
		a.l.OK = s.at.Add(h)
		s.pass(3 * time.Second)
		s.says("● live")
	}
	a.l.Failed = s.at
	s.pass(2 * h) // the clock passes the old OK
	s.says("offline since 15:04")
}

func TestProbe2SlowEndsOnlyUnderTwoSeconds(t *testing.T) {
	a, _, s := probeTwo(t)
	for _, c := range []struct {
		took time.Duration
		want string
	}{{2900, "● live"}, {3100, "● slow"}, {2900, "● slow"}, {2000, "● slow"}, {1999, "● live"}, {2900, "● live"}} {
		s.pass(5 * time.Second)
		a.l = Link{OK: s.at, Took: c.took * time.Millisecond}
		s.pass(time.Second)
		s.says(c.want)
	}
	a.l.Sent = s.at // slow, then a failure, then an old and a quick answer
	s.pass(4 * time.Second)
	a.l.Sent, a.l.Failed = time.Time{}, s.at
	s.pass(time.Second)
	s.says("offline since 15:04")
	a.l.OK, a.l.Took = s.at, 2500*time.Millisecond
	s.pass(time.Second)
	s.says("● slow")
	a.l.OK, a.l.Took = s.at, time.Second
	s.pass(time.Second)
	s.says("● live")
}
