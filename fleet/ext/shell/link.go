package shell

import (
	"fmt"
	"image/color"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/ext/kit"
)

// An answer that takes longer than slowAfter is slow, and the line says so
// until one takes less than quick: the gap keeps it from flickering.
const (
	slowAfter = 3 * time.Second
	quick     = 2 * time.Second
)

// Linked is a screen with requests of its own that tells how they go. The
// line at the top then shows the worst of what the program and its visible
// screens know: "live", "slow" or "offline since 15:12", and "chat offline
// since 15:12" when only the screen with that title fails. What a screen
// reports ends with a later answer of its own, or when the screen is no longer
// visible. Link is read after every message and every second, so it only hands
// out what the screen has noted.
type Linked interface{ Link() Link }

// Link is what a screen knows of its requests, by Ctx.Now. The zero Link
// reports nothing. A refusal is an answer too: a *screen.StatusError is not a
// failure here. A time later than the shell's own counts as the moment the
// shell first saw it. A system clock set back is not made up for: until it has
// caught up, times from before the change can hide newer ones.
type Link struct {
	// Sent is when the oldest request that has no answer yet was sent; zero
	// when none is out. Leave out one that waits on purpose, like a stream.
	Sent time.Time
	// OK is when the last answer came, and Took how long that one took.
	OK   time.Time
	Took time.Duration
	// Failed is when the last request failed without an answer. Set it at
	// every failure and keep it afterwards: this screen's next answer outdates
	// it, nobody else's does.
	Failed time.Time
}

// track is what the shell remembers of one Link, for a screen that starts
// another request, or forgets one, has not had an answer.
type track struct {
	slowed time.Time // when it was last known to be slow, until a quick answer
	since  time.Time // the first failure since the last answer

	sent, ok, failed stamp
}

// stamp is a time as a screen reported it, and as the shell takes it.
type stamp struct{ raw, at time.Time }

// take gives a time to come the moment it was first seen.
func (s *stamp) take(raw, now time.Time) time.Time {
	if raw.IsZero() {
		return raw
	}
	if s.raw.IsZero() || !raw.Equal(s.raw) {
		s.raw, s.at = raw, raw
		if raw.After(now) {
			s.at = now
		}
	}
	return s.at
}

// read asks a screen for its Link. A panic there must not end the program: it
// counts as a failure.
func (k *track) read(s Linked, now time.Time) (l Link) {
	defer func() {
		if recover() != nil {
			l = Link{Failed: now}
		}
	}()
	raw := s.Link()
	l = raw
	l.Sent = k.sent.take(raw.Sent, now)
	l.OK = k.ok.take(raw.OK, now)
	l.Failed = k.failed.take(raw.Failed, now)
	if l.OK.Equal(l.Failed) && raw.OK.After(raw.Failed) && !raw.Failed.Equal(l.Failed) {
		l.Failed = time.Time{} // both were to come: their own order holds
	}
	return l
}

func (k *track) slow(l Link, now time.Time) bool {
	switch {
	case !l.Sent.IsZero() && now.Sub(l.Sent) > slowAfter:
		k.slowed = l.Sent.Add(slowAfter)
	case !l.OK.After(k.slowed):
	case l.Took > slowAfter:
		k.slowed = l.OK
	case l.Took < quick:
		k.slowed = time.Time{}
	}
	return !k.slowed.IsZero()
}

// failing tells whether the last request failed, given the last answer that
// counts for it.
func (k *track) failing(l Link, ok time.Time) bool {
	if ok.After(k.since) {
		k.since = time.Time{}
	}
	if k.since.IsZero() && !l.Failed.IsZero() && !ok.After(l.Failed) {
		k.since = l.Failed
	}
	return !k.since.IsZero()
}

// weigh works out the state of the link from the program's own asks and from
// what the visible screens report. An answer to a screen shows that the fleet
// can be reached, so it outdates a failed ask; an answered ask says nothing
// about a screen's requests.
func (a *app) weigh() {
	own := a.own
	if a.asking {
		own.Sent = a.asked
	}
	a.reported, a.slow = false, a.track.slow(own, a.now)
	a.since, a.failing = time.Time{}, nil
	ok := own.OK
	first := func(since time.Time) {
		if a.since.IsZero() || since.Before(a.since) {
			a.since = since
		}
	}
	for _, t := range a.tabs {
		s, is := t.s.(Linked)
		if !is || !t.started || !a.sees(t) {
			t.track = track{}
			continue
		}
		l := t.track.read(s, a.now)
		if l == (Link{}) && t.track.slowed.IsZero() && t.track.since.IsZero() {
			continue
		}
		a.reported = true
		a.slow = t.track.slow(l, a.now) || a.slow
		if l.OK.After(ok) {
			ok = l.OK
		}
		if t.track.failing(l, l.OK) {
			a.failing = append(a.failing, t)
			first(t.track.since)
		}
	}
	if a.track.failing(own, ok) {
		a.failing = nil // the whole fleet, not a screen's part of it
		first(a.track.since)
	}
}

// away: the fleet cannot be reached, as far as the program's own asks tell
// and no screen has had an answer since.
func (a *app) away() bool {
	return a.err != nil && refused(a.err) == nil && !(a.reported && a.track.since.IsZero())
}

// link is the state of the link: its dot and its words, the longest first and
// the one that always has room last.
func (a *app) link() (dot string, c color.Color, words []string) {
	t := a.theme
	switch {
	case a.reported && !a.since.IsZero():
		since := " since " + a.since.In(a.now.Location()).Format("15:04")
		if len(a.failing) == 0 {
			return "●", t.Alert, []string{"offline" + since, "offline"}
		}
		who := ansi.Truncate(strings.ToLower(line(a.failing[0].s.Title())), 14, "…")
		if n := len(a.failing) - 1; n > 0 {
			who += fmt.Sprintf(" +%d", n)
		}
		return "●", t.Alert, []string{who + " offline" + since, who + " offline", "offline"}
	case a.away():
		return "●", t.Alert, []string{"offline"}
	case refused(a.err) != nil:
		return "●", t.Alert, []string{"refused"}
	case !a.known:
		return "○", t.Dim, []string{"connecting"}
	case a.reported && a.slow:
		return "●", t.Amber, []string{"slow"}
	}
	return "●", t.Green, []string{"live"}
}

// state is the link as the bar shows it beside tabs that are bar wide. The
// tabs make way for a word when screens report, for the dot alone says it by
// color only; and for a screen's name when that leaves them half the bar.
func (a *app) state(bar, w int) string {
	dot, c, words := a.link()
	dot = kit.Paint(c, dot)
	say := func(s string) string { return dot + a.theme.Muted.Render(" "+s) }
	for _, s := range words {
		if bar+kit.Width(say(s))+1 <= w {
			return say(s)
		}
	}
	if !a.reported {
		return dot
	}
	if len(words) > 2 && kit.Width(say(words[1])) <= w/2 {
		return say(words[1])
	}
	return say(words[len(words)-1])
}
