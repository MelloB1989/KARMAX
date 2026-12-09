package callarchive

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
	"unicode"
)

// event is one line of the recorder's events.jsonl.
type event struct {
	kind string
	at   time.Time
	f    map[string]any
}

func (e event) str(k string) string {
	s, _ := e.f[k].(string)
	return strings.TrimSpace(s)
}

func (e event) num(k string) int64 {
	switch v := e.f[k].(type) {
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

func (e event) flag(k string) bool {
	b, _ := e.f[k].(bool)
	return b
}

func (e event) has(k string) bool {
	_, ok := e.f[k]
	return ok
}

func readEvents(path string) ([]event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []event
	br := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := br.ReadString('\n')
		if s := strings.TrimSpace(line); s != "" {
			var m map[string]any
			if json.Unmarshal([]byte(s), &m) == nil {
				e := event{f: m}
				e.kind = e.str("kind")
				if ts := e.str("ts"); ts != "" {
					e.at, _ = parseTime(ts)
				}
				if e.kind != "" {
					out = append(out, e)
				}
			}
		}
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

// answered is whether the call was ever picked up.
func answered(evs []event) bool {
	for _, e := range evs {
		if e.kind == "accepted" || e.kind == "answered" {
			return true
		}
	}
	return false
}

func peerName(evs []event) string {
	for _, e := range evs {
		if e.kind == "start" {
			return e.str("peer_name")
		}
	}
	return ""
}

type lineKind int

const (
	callerLine lineKind = iota
	assistantLine
	toolsLine
	noteLine
)

// tline is one transcript line before rendering.
type tline struct {
	at   time.Time
	kind lineKind
	text string
	// caller lines
	tail, ignored, retracted, superseded bool
	// assistant lines: grouped says of one reply
	forID   int64
	unsaid  string
	cut     bool
	cutAt   time.Time
	closed  bool
	stale   string
	staleID int64
}

// buildTranscript turns the recorder's events and the brain's tool lines into transcript lines.
//
// "saying" is text handed to the synthesiser, not audio heard: a reply's sentences arrive
// within a fraction of a second and are joined into one line. An "interrupt" stops whatever
// is playing; it cut the reply only if no new turn (ack, or an unscreened "heard", each of
// which starts a filler) came since the reply began. A "retracted" turn's words are sent
// again in the next "heard", and its reply was flushed before any of it played.
func buildTranscript(evs []event, tools []toolUse) []*tline {
	var lines []*tline
	heard := map[int64]*tline{}
	var heardOrder []*tline
	byFor := map[int64][]*tline{}
	var cur, last *tline
	var lastTurn time.Time
	connected := false
	peerHungUp, brainHungUp := false, false
	add := func(l *tline) *tline {
		lines = append(lines, l)
		last = l
		return l
	}
	for _, e := range evs {
		switch e.kind {
		case "heard":
			text := oneLine(e.str("text"))
			if text == "" {
				continue
			}
			l := add(&tline{at: e.at, kind: callerLine, text: text, tail: e.flag("tail")})
			heard[e.num("id")] = l
			heardOrder = append(heardOrder, l)
			if !e.flag("screened") {
				lastTurn = e.at
			}
		case "ack":
			lastTurn = e.at
		case "ignored":
			if l := heard[e.num("for")]; l != nil {
				l.ignored = true
			}
		case "retracted":
			if e.has("dispatched") && !e.has("for") {
				continue
			}
			id := e.num("for")
			if l := heard[id]; l != nil {
				l.retracted = true
			}
			if id == 0 {
				continue
			}
			for _, g := range byFor[id] {
				if !g.cut && g.unsaid == "" {
					g.unsaid = "taken back before it played"
				}
				g.closed = true
			}
		case "saying":
			text := oneLine(e.str("text"))
			if text == "" {
				continue
			}
			id := e.num("for")
			if e.flag("more") && cur != nil && cur == last && cur.forID == id && !cur.closed {
				cur.text += " " + text
				continue
			}
			cur = add(&tline{at: e.at, kind: assistantLine, text: text, forID: id})
			byFor[id] = append(byFor[id], cur)
		case "interrupt":
			if cur != nil && !cur.closed && cur.unsaid == "" && !lastTurn.After(cur.at) {
				cur.cut, cur.cutAt = true, e.at
			}
			if cur != nil {
				cur.closed = true
			}
		case "stale_dropped":
			text := oneLine(e.str("text"))
			if text == "" {
				continue
			}
			reason := staleReason(e)
			id := e.num("for")
			if last != nil && last.stale == reason && last.staleID == id {
				last.text += " " + text
				continue
			}
			add(&tline{at: e.at, kind: assistantLine, text: text, stale: reason, staleID: id, unsaid: reason, closed: true})
		case "accepted", "answered":
			if !connected {
				connected = true
				add(&tline{at: e.at, kind: noteLine, text: "connected"})
			}
		case "terminated":
			if e.str("by") == "peer" {
				peerHungUp = true
			}
		case "hangup_requested":
			brainHungUp = true
		case "finished":
			text := "call ended"
			if r := e.str("reason"); r != "" {
				text += ": " + r
			}
			switch {
			case brainHungUp:
				text += " (the assistant hung up)"
			case peerHungUp:
				text += " (the other side hung up)"
			}
			add(&tline{at: e.at, kind: noteLine, text: text})
		}
	}
	// A taken-back turn whose words the next one repeats is that next turn.
	for i, l := range heardOrder {
		if !l.retracted || i+1 >= len(heardOrder) {
			continue
		}
		if strings.Contains(normWords(heardOrder[i+1].text), normWords(l.text)) {
			l.superseded = true
		}
	}
	for _, u := range tools {
		lines = append(lines, &tline{at: u.at, kind: toolsLine, text: strings.Join(u.tools, ", ")})
	}
	sort.SliceStable(lines, func(i, j int) bool { return lines[i].at.Before(lines[j].at) })
	return lines
}

func staleReason(e event) string {
	switch r := e.str("reason"); r {
	case "":
		return "the caller had moved on"
	case "retracted":
		return "its turn was taken back"
	case "interrupted":
		return "the reply had been cut off"
	case "opening cut", "opening cut while held":
		return "the greeting had been cut off"
	case "superseded while held":
		return "the caller moved on while it waited"
	default:
		return r
	}
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func normWords(s string) string {
	f := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\''
	})
	return " " + strings.Join(f, " ") + " "
}

// clock is mm:ss from the call's start.
func clock(t, start time.Time) string {
	d := t.Sub(start)
	if t.IsZero() || d < 0 {
		d = 0
	}
	s := int(d / time.Second)
	return fmt.Sprintf("%02d:%02d", s/60, s%60)
}

// renderLines writes the transcript body and counts the spoken lines in it.
func renderLines(lines []*tline, start time.Time, label string) (string, int) {
	var b strings.Builder
	n := 0
	for _, l := range lines {
		var who, text string
		switch l.kind {
		case callerLine:
			if l.retracted && l.superseded {
				continue
			}
			who = "Caller"
			switch {
			case l.ignored:
				who += " (ignored as side talk or noise)"
			case l.retracted:
				who += " (taken back)"
			case l.tail:
				who += " (continuing)"
			}
			text = l.text
			n++
		case assistantLine:
			who, text = label, l.text
			if l.unsaid != "" {
				who += " (not said: " + l.unsaid + ")"
			} else if l.cut {
				text += " [cut off at " + clock(l.cutAt, start) + "]"
			}
			n++
		case toolsLine:
			fmt.Fprintf(&b, "- %s [tools: %s]\n", clock(l.at, start), l.text)
			continue
		case noteLine:
			fmt.Fprintf(&b, "- %s — %s\n", clock(l.at, start), l.text)
			continue
		}
		fmt.Fprintf(&b, "- %s %s: %s\n", clock(l.at, start), who, text)
	}
	return b.String(), n
}

// header is what the transcript and the listing say about a call.
type header struct {
	date, hms, route, direction, peer, peerName, outcome, callID string
	duration                                                     float64
}

func (h header) peerLabel() string {
	switch {
	case h.peer != "" && h.peerName != "":
		return h.peer + " (" + h.peerName + ")"
	case h.peer != "":
		return h.peer
	case h.peerName != "":
		return h.peerName
	}
	return "unknown"
}

func formatDuration(s float64) string {
	d := time.Duration(s * float64(time.Second)).Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm %02ds", int(d/time.Minute), int(d%time.Minute/time.Second))
	}
	return fmt.Sprintf("%dh %02dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
}

func renderTranscript(h header, body, label string, hasAudio bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Call on %s at %s\n\n", h.date, h.hms)
	fmt.Fprintf(&b, "- Date: %s, %s local time\n", h.date, h.hms)
	fmt.Fprintf(&b, "- Route: %s\n", h.route)
	fmt.Fprintf(&b, "- Direction: %s\n", h.direction)
	fmt.Fprintf(&b, "- Peer: %s\n", h.peerLabel())
	fmt.Fprintf(&b, "- Duration: %s\n", formatDuration(h.duration))
	fmt.Fprintf(&b, "- Outcome: %s\n", h.outcome)
	fmt.Fprintf(&b, "- Call ID: %s\n\n", h.callID)
	b.WriteString("## Transcript\n\n")
	if body == "" {
		b.WriteString("Nothing was said.\n")
	} else {
		b.WriteString(body)
	}
	b.WriteString("\nTimes are from the start of the recording")
	if hasAudio {
		b.WriteString(", as in audio.ogg (left: caller, right: " + label + ")")
	}
	b.WriteString(". Short acknowledgements such as \"Mm-hm.\" are in the audio only.\n")
	return b.String()
}
