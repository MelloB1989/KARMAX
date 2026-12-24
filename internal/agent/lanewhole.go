package agent

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
)

// A burst stays whole.
//
// What somebody writes in one go may end in "don't". A turn that takes only
// part of what is waiting in its lane, because the burst was too long, failed,
// or was cut off by a crash, is shown the rest as what came after. A turn that
// cannot be shown all of it only reads: it is told so, and the tools that would
// act are refused.

// laneAfterRunes is how much of what came after a turn may be shown.
const laneAfterRunes = 60_000

var errOnlyReading = errors.New("this turn may only read: later messages could not be shown to it, and one of them may stop or change what it was asked")

// lookAfter finds what came after a turn's events in its lanes, from the same
// party. Held under mu.
func (l *lanes) lookAfter(b *turnBatch) {
	b.after, b.afterAt, b.reading = nil, nil, false
	head, last := b.events[0], b.events[len(b.events)-1]
	if head.alone {
		return // a job's runs are not one burst
	}
	runes := 0
	add := func(ws []*waiting) {
		for _, w := range ws {
			if w.pos > last.pos && w.party == head.party && !w.over {
				line := afterLine(w.evt)
				b.after, b.afterAt = append(b.after, w), append(b.afterAt, line)
				runes += utf8.RuneCountInString(line)
			}
		}
	}
	for _, q := range b.lanes {
		add(q.events)
		for _, other := range q.again {
			if other != b {
				add(other.events)
			}
		}
	}
	// One of them may be what a turn cannot take, or what ends the process.
	bad := head.starts >= laneSoloAfter || (head.part != nil && head.part.unshown)
	b.reading = len(b.after) > 0 && (bad || runes > laneAfterRunes)
}

// withoutTheRest puts a part back that failed again with what came after it in
// view: that may be what it fails on. It is read without it.
func (l *lanes) withoutTheRest(b *turnBatch, cause error) bool {
	if len(b.after) == 0 || b.reading || b.events[0].part == nil {
		return false
	}
	return l.inParts(b, cause, true, b.events)
}

// onlyReads reports a turn that may not act.
func (in turnInput) onlyReads() bool { return in.batch != nil && in.batch.reading }

// afterLine is one later message, whole.
func afterLine(e bus.Event) string {
	v := eventView{of: -1, rev: revisionOf(e)}
	who, _ := e.Payload["sender_name"].(string)
	if who == "" {
		who, _ = e.Payload["title"].(string)
	}
	text := revisionLine(v)
	if text == "" {
		text = strings.TrimSpace(v.text(e))
	}
	if text == "" {
		text = eventHeadline(e)
	}
	return fmt.Sprintf("- %s, %s: %s\n", clock(sentAt(e)), who, strings.ReplaceAll(text, "\n", "\n  "))
}

// afterNote shows a turn what came after its events, or says that it cannot.
func afterNote(b *turnBatch) string {
	if b == nil || len(b.after) == 0 {
		return ""
	}
	if b.reading {
		return fmt.Sprintf("## Only read this\n\n%d later message(s) from the same place could not be shown to you here, and one of them may stop or change what is asked below. "+
			"So read what follows and do nothing about it: send nothing, change nothing, start nothing. Tools that act are refused. "+
			"Answer with what was asked, and that it was read and not done because the messages after it could not be read with it.\n\n", len(b.after))
	}
	var s strings.Builder
	s.WriteString("## What came after\n\nThese came after what is below, from the same place. Read them first: when one of them stops, changes or corrects what is asked below, go by it. " +
		"Do not do or answer what they ask by themselves; they have a turn of their own next.\n\n")
	for _, line := range b.afterAt {
		s.WriteString(line)
	}
	s.WriteString("\n")
	return s.String()
}

// ageNote tells a turn which of its events are old: as old as a restart would
// no longer act on (staleAfter), 15 minutes for a message and a day for the rest.
func (l *lanes) ageNote(b *turnBatch) string {
	var s strings.Builder
	for _, w := range b.events {
		if age := l.ageOf(w); age > staleAfter(w.evt) {
			fmt.Fprintf(&s, "- %s ago, at %s: %s\n", outageLength(age), l.clock.Now().Add(-age).Local().Format("Mon 15:04"), truncateStr(eventHeadline(w.evt), 200))
		}
	}
	if s.Len() == 0 {
		return ""
	}
	return "## Not new\n\nThese waited before you could read them. The time for what they ask may have passed, or somebody may have done it: " +
		"look before you act, and when it no longer makes sense, say so instead.\n\n" + s.String() + "\n"
}

// ageOf is how long ago an event was sent, or came in when that is not known.
func (l *lanes) ageOf(w *waiting) time.Duration {
	age := l.clock.Now().Sub(w.at)
	if at := sentAt(w.evt); !at.IsZero() {
		age = max(age, w.at.Sub(at)+age)
	}
	return age
}

// operatorsOwnChat reports a turn on the operator's own direct chat.
func (a *Agent) operatorsOwnChat(b *turnBatch) bool {
	if len(b.events) == 0 {
		return false
	}
	lead := b.events[0].evt
	group, _ := lead.Payload["is_group"].(bool)
	return lead.Kind == bus.EventCommsMessage && !group && a.InOperatorChat(lead) && a.isOperatorMessage(lead)
}

// laneNotes is what a lane's turn is told before its events.
// Each note is for the circles contextCircles names.
func (a *Agent) laneNotes(b *turnBatch, who circle.Circle, on bool) string {
	l := a.laneSet()
	if b == nil || l == nil {
		return ""
	}
	return told(who, on, "beforeNote", func() string { return beforeNote(b) }) +
		told(who, on, "openNote", func() string {
			return openNote(b.open, len(b.open)+countOpen(b.before), b.openHere, a.operatorsOwnChat(b))
		}) +
		told(who, on, "foldedNote", func() string { return foldedNote(b) }) +
		told(who, on, "ageNote", func() string { return l.ageNote(b) }) +
		told(who, on, "afterNote", func() string { return afterNote(b) })
}

// guardOf is the guard of the tools of a turn (mayRun), which refuses one that
// acts to a turn that may only read.
func (a *Agent) guardOf(b *turnBatch) karmahelper.Guard {
	return func(t tools.Tool) error {
		if b != nil && b.reading && !t.Manifest().ReadOnly {
			return errOnlyReading
		}
		if err := a.mayRun(t); err != nil {
			return err
		}
		return a.markActed(b, t)
	}
}
