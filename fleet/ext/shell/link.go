package shell

import (
	"image/color"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/kit"
)

// slowAfter is how long an answer may take before the line says so.
const slowAfter = 3 * time.Second

// Linked is a screen with requests of its own that tells how they go. The
// line at the top then shows the worst of what the program and its visible
// screens know: "live", "slow" or "offline since 15:12". Link is read after
// every message and every second, so it only hands out what the screen has
// noted. A screen that is no longer visible no longer counts.
type Linked interface{ Link() Link }

// Link is what a screen knows of its requests, by Ctx.Now. The zero Link
// reports nothing. A refusal is an answer too: a *screen.StatusError is not a
// failure here.
type Link struct {
	// Sent is when the oldest request that has no answer yet was sent; zero
	// when none is out. Leave out one that waits on purpose, like a stream.
	Sent time.Time
	// OK is when the last answer came, and Took how long that one took.
	OK   time.Time
	Took time.Duration
	// Failed is when the last request failed without an answer. Set it at
	// every failure and keep it afterwards: a later answer, this screen's or
	// anyone's, outdates it.
	Failed time.Time
}

// late is a request that has been slow, kept until it is known how it ended:
// that a screen starts another one is no answer.
type late struct{ sent time.Time }

func (s *late) slow(l Link, now time.Time) bool {
	if !l.Sent.IsZero() && now.Sub(l.Sent) > slowAfter {
		s.sent = l.Sent
		return true
	}
	if l.OK.After(s.sent) || l.Failed.After(s.sent) {
		s.sent = time.Time{}
	}
	return !s.sent.IsZero() || l.Took > slowAfter && !l.Failed.After(l.OK)
}

// weigh works out the state of the link from the program's own asks and from
// what the visible screens report.
func (a *app) weigh() {
	own := a.own
	if a.asking {
		own.Sent = a.asked
	}
	a.reported, a.slow = false, a.late.slow(own, a.now)
	links := []Link{own}
	for _, t := range a.tabs {
		s, ok := t.s.(Linked)
		if !ok || !t.started || !a.sees(t) {
			t.late = late{}
			continue
		}
		l := s.Link()
		if l == (Link{}) && t.late == (late{}) {
			continue
		}
		a.reported = true
		a.slow = t.late.slow(l, a.now) || a.slow
		links = append(links, l)
	}
	var ok, failed time.Time
	for _, l := range links {
		if l.OK.After(ok) {
			ok = l.OK
		}
	}
	for _, l := range links {
		if !l.Failed.IsZero() && !ok.After(l.Failed) && (failed.IsZero() || l.Failed.Before(failed)) {
			failed = l.Failed
		}
	}
	switch {
	case failed.IsZero():
		a.since = time.Time{}
	case a.since.IsZero() || ok.After(a.since):
		a.since = failed
	}
}

// away: the fleet cannot be reached, as far as the program's own asks tell
// and no screen has had an answer since.
func (a *app) away() bool {
	return a.err != nil && refused(a.err) == nil && !(a.reported && a.since.IsZero())
}

// link is the state of the link: its dot, its word, and the word with more
// to it where there is room.
func (a *app) link() (dot, word, long string, c color.Color) {
	t := a.theme
	switch {
	case a.reported && !a.since.IsZero():
		return "●", "offline", "offline since " + a.since.In(a.now.Location()).Format("15:04"), t.Alert
	case a.away():
		return "●", "offline", "offline", t.Alert
	case refused(a.err) != nil:
		return "●", "refused", "refused", t.Alert
	case !a.known:
		return "○", "connecting", "connecting", t.Dim
	case a.reported && a.slow:
		return "●", "slow", "slow", t.Amber
	}
	return "●", "live", "live", t.Green
}

// state is the link as the bar shows it beside tabs that are bar wide. When
// screens report, a word always stays: the dot alone says it by color only.
func (a *app) state(bar, w int) string {
	dot, word, long, c := a.link()
	dot = kit.Paint(c, dot)
	least := dot
	if a.reported {
		least += a.theme.Muted.Render(" " + word)
	}
	if s := dot + a.theme.Muted.Render(" "+long); bar+kit.Width(s)+1 <= w {
		return s
	}
	return least
}
