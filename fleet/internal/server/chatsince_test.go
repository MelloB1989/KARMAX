package server

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// What a client that keeps a conversation goes through: the clock, a session
// that is resumed, compacted or cut, and lines that are too long to be read.

func saidAt(i int, at string) string {
	return strings.Replace(said(i), "2026-12-27T10:00:00Z", at, 1)
}

func countTo(from, to int) (out []string) {
	for i := from; i < to; i++ {
		out = append(out, fmt.Sprintf("m%d", i))
	}
	return out
}

// deskAndWatched runs f for a desk session and for a watched agent: write adds to its transcript, read asks for messages.
func deskAndWatched(t *testing.T, f func(t *testing.T, id string, write func(string), read func(q string) fleetapi.ChatMessages)) {
	t.Run("desk", func(t *testing.T) {
		t.Parallel()
		c := newChatRig(t)
		f(t, "claude-out", func(s string) { c.f.write("claude-out", s) }, func(q string) fleetapi.ChatMessages {
			p, _ := c.read(q)
			return p
		})
	})
	t.Run("watched", func(t *testing.T) {
		t.Parallel()
		m, w := newWatchRig(t)
		f(t, "s1", func(s string) {
			w.box.say("s1", strings.TrimSuffix(s, "\n"))
			time.Sleep(20 * time.Millisecond) // its reader has it
		}, func(q string) fleetapi.ChatMessages {
			p, _ := readOf(t, m, opIP, slot2+"/messages?"+q)
			return p
		})
	})
}

// The clock is set back and forth while they talk: the order is that of the transcript, and no cursor depends on it.
func TestAClockThatJumps(t *testing.T) {
	t.Parallel()
	deskAndWatched(t, func(t *testing.T, _ string, write func(string), read func(string) fleetapi.ChatMessages) {
		times := []string{"2026-12-27T10:00:00Z", "2026-12-27T08:00:00Z", "2031-01-01T00:00:00Z", "1970-01-01T00:00:00Z", "2026-12-27T10:00:00Z", "2026-12-27T09:59:59Z"}
		var b strings.Builder
		for i := range 12 {
			b.WriteString(saidAt(i, times[i%len(times)]))
		}
		write(b.String())
		all, first := backward(t, read, 5)
		sameTexts(t, "by pages", all, countTo(0, 12))
		for i, m := range first.Messages {
			n := 12 - len(first.Messages) + i
			if want, _ := time.Parse(time.RFC3339, times[n%len(times)]); !m.Time.Equal(want) {
				t.Errorf("m%d is of %s, want %s", n, m.Time, want)
			}
			sameTexts(t, "after "+m.Cursor, textsOf(read("after="+m.Cursor).Messages), countTo(n+1, 12))
		}
		write(saidAt(12, "2020-01-01T00:00:00Z"))
		p := read("after=" + first.Cursor)
		sameTexts(t, "new, and older by its clock", textsOf(p.Messages), []string{"m12"})
		if p.Anew {
			t.Error("a clock set back is anew")
		}
	})
}

// Compacted: the same transcript goes on, with a summary in it.
func TestACompactedTranscript(t *testing.T) {
	t.Parallel()
	deskAndWatched(t, func(t *testing.T, id string, write func(string), read func(string) fleetapi.ChatMessages) {
		var b strings.Builder
		for i := range 6 {
			b.WriteString(said(i))
		}
		write(b.String())
		before := read("last=3")
		write(`{"type":"system","subtype":"compact_boundary","uuid":"cb","content":"Conversation compacted"}` + "\n" +
			jl(map[string]any{"type": "user", "uuid": "cs", "isCompactSummary": true, "isVisibleInTranscriptOnly": true,
				"message": map[string]any{"role": "user", "content": "the-summary"}}) + "\n" + said(6) + said(7))
		on := read("after=" + before.Cursor)
		if on.Anew {
			t.Fatal("compacted is anew")
		}
		drop := func(in []string) []string { // a desk session shows its owner the summary
			return slices.DeleteFunc(in, func(s string) bool { return id == "claude-out" && s == "the-summary" })
		}
		sameTexts(t, "after it", drop(textsOf(on.Messages)), countTo(6, 8))
		sameTexts(t, "before it", textsOf(read("last=2&before="+*before.Older).Messages), countTo(1, 3))
		all, _ := backward(t, read, 2)
		sameTexts(t, "over it", drop(all), countTo(0, 8))
	})
}

// Resumed: the same chat has another Claude Code session, whose transcript begins with a copy of the old one.
func TestAChatResumedUnderANewID(t *testing.T) {
	t.Parallel()
	old, now := said(0)+said(1)+said(2), said(0)+said(1)+said(2)+said(3)
	t.Run("desk", func(t *testing.T) {
		t.Parallel()
		c := newChatRig(t)
		c.f.write("claude-out", old)
		p, _ := c.read("last=2")
		s := streamOf(t, c.h, outIP, chats+"/chat-out/stream?last=50&after="+p.Cursor, "")
		s.until("status", named("status", ""))
		c.f.write("claude-new", now)
		c.f.mu.Lock()
		c.f.sessions = slices.Clone(c.f.sessions)
		for i := range c.f.sessions {
			if c.f.sessions[i].Name == "chat-out" {
				c.f.sessions[i].Claude = "claude-new"
			}
		}
		c.f.mu.Unlock()
		on, _ := c.read("after=" + p.Cursor)
		if !on.Anew {
			t.Error("after: not anew")
		}
		sameTexts(t, "after", textsOf(on.Messages), countTo(0, 4))
		if back, _ := c.read("last=2&before=" + *p.Older); !back.Anew || len(back.Messages) != 0 {
			t.Errorf("before: %+v", back)
		}
		var got []string
		anew := false
		for _, e := range s.until("m3", named("message", `"m3"`)) {
			switch {
			case e.name == "anew":
				anew, got = true, nil
			case e.name == "message":
				got = append(got, e.name)
			}
		}
		if !anew || len(got) != 4 {
			t.Errorf("stream: anew %v, then %d messages, want 4", anew, len(got))
		}
	})
	t.Run("watched", func(t *testing.T) {
		t.Parallel()
		m, f := newWatchRig(t)
		f.box.say("s1", strings.TrimSpace(old))
		p, _ := readOf(t, m, opIP, slot2+"/messages?last=2")
		s := streamOf(t, m.h, opIP, slot2+"/stream?last=50&after="+p.Cursor, "")
		s.until("status", named("status", ""))
		f.box.say("s9", strings.TrimSpace(now))
		f.at("agent-01:2", "20261227-one", "s9", "working")
		on, _ := readOf(t, m, opIP, slot2+"/messages?after="+p.Cursor)
		if !on.Anew {
			t.Error("after: not anew")
		}
		sameTexts(t, "after", textsOf(on.Messages), countTo(0, 4))
		if back, _ := readOf(t, m, opIP, slot2+"/messages?last=2&before="+*p.Older); !back.Anew || len(back.Messages) != 0 {
			t.Errorf("before: %+v", back)
		}
		got := s.until("m3", named("message", `"m3"`))
		if !slices.ContainsFunc(got, named("session", "")) {
			t.Errorf("stream: no session event: %+v", got)
		}
	})
}

// A secret in a line longer than a piece, also across where the pieces meet: nothing of the line is shown, whichever way it is read.
func TestASecretInALineLongerThanAPiece(t *testing.T) {
	t.Parallel()
	for _, across := range []bool{false, true} {
		t.Run(fmt.Sprint("across ", across), func(t *testing.T) {
			t.Parallel()
			m, f := newWatchRig(t)
			lead := len(`{"message":{"content":"`) + 200
			at := lead
			if across {
				at = chatPiece - len(heldSecret)/2
			}
			long := saysLine("long", "assistant", "PAD")
			head := strings.Index(long, "PAD")
			long = strings.Replace(long, "PAD", strings.Repeat("p", at-head)+heldSecret+" container-key-77 "+strings.Repeat("q", chatPiece+chatPiece/4-at), 1)
			f.box.say("s1", strings.TrimSpace(said(0)), long, strings.TrimSpace(said(1)))
			read := func(q string) fleetapi.ChatMessages {
				p, body := readOf(t, m, opIP, slot2+"/messages?"+q)
				for _, part := range []string{heldSecret, heldSecret[:len(heldSecret)/2], heldSecret[len(heldSecret)/2:], "container-key", "pppp", "qqqq"} {
					if strings.Contains(body, part) {
						t.Errorf("%s: %q is shown", q, part)
					}
				}
				return p
			}
			all, first := backward(t, read, 1)
			sameTexts(t, "backward", all, countTo(0, 2))
			from := "after=" + url.QueryEscape("s1."+strconv.Itoa(len(said(0))))
			var on []string
			for p := read(from); ; p = read("after=" + p.Cursor) {
				if on = append(on, textsOf(p.Messages)...); !p.More {
					break
				}
			}
			sameTexts(t, "forward", on, []string{"m1"})
			sameTexts(t, "after the end", textsOf(read("after="+first.Cursor).Messages), nil)
			s := streamOf(t, m.h, opIP, slot2+"/stream?after=s1."+strconv.Itoa(len(said(0))), "")
			for _, e := range s.until("m1", named("message", `"m1"`)) {
				if strings.Contains(e.data, "pppp") || strings.Contains(e.data, "qqqq") || strings.Contains(e.data, heldSecret[:9]) {
					t.Errorf("stream: %.100s", e.data)
				}
			}
		})
	}
}

// The longest line that is read and the first that is not are the same from both ends.
func TestTheLongestLineFromBothEnds(t *testing.T) {
	t.Parallel()
	for _, more := range []int{-1, 0, 1, 2} {
		t.Run(fmt.Sprint(more), func(t *testing.T) {
			t.Parallel()
			for _, front := range []string{"", said(0)} {
				c := newChatRig(t)
				line := strings.Replace(said(1), `"m1"`, `"m1`+strings.Repeat("x", chatPiece+more-len(said(1)))+`"`, 1)
				setText(c, front+line+said(2))
				ids := func(ms []fleetapi.ChatMessage) (out []string) {
					for _, m := range ms {
						out = append(out, m.ID)
					}
					return out
				}
				var on []string
				p, _ := c.read("")
				for on = ids(p.Messages); p.More; on = append(on, ids(p.Messages)...) {
					p, _ = c.read("after=" + p.Cursor)
				}
				back, _ := c.read("last=10")
				sameTexts(t, "from the end", ids(back.Messages), on)
				if has := slices.Contains(on, "u1-0"); has != (more <= 0) {
					t.Errorf("a piece and %d bytes: read %v", more, has)
				}
			}
		})
	}
}

// A transcript that is cut under an open stream, to less than the stream has read.
func TestCutToLessUnderAnOpenStream(t *testing.T) {
	t.Parallel()
	old := said(0) + said(1) + said(2) + said(3)
	t.Run("desk", func(t *testing.T) {
		t.Parallel()
		c := newChatRig(t)
		setText(c, old)
		s := streamOf(t, c.h, outIP, chats+"/chat-out/stream", "")
		s.until("m3", named("message", `"m3"`))
		setText(c, said(7))
		s.until("anew", named("anew", ""))
		s.until("m7", named("message", `"m7"`))
		c.f.write("claude-out", said(8))
		for _, e := range s.until("m8", named("message", `"m8"`)) {
			if e.name == "anew" || e.name == "message" && !strings.Contains(e.data, `"m8"`) {
				t.Errorf("again: %+v", e)
			}
		}
	})
	t.Run("watched", func(t *testing.T) {
		t.Parallel()
		m, f := newWatchRig(t)
		f.box.say("s1", strings.TrimSpace(old))
		s := streamOf(t, m.h, opIP, slot2+"/stream", "")
		s.until("m3", named("message", `"m3"`))
		f.box.set(true) // its reading breaks off, and begins again in what is there then
		for f.box.reading() > 0 {
			time.Sleep(5 * time.Millisecond)
		}
		f.box.mu.Lock()
		f.box.files["s1"] = said(7)
		f.box.mu.Unlock()
		f.box.set(false)
		s.until("session", named("session", ""))
		s.until("m7", named("message", `"m7"`))
	})
}

// A watched agent whose session has no transcript yet has an empty page, and what it says then comes.
func TestAWatchedAgentWithoutATranscript(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	for _, q := range []string{"", "?last=5", "?last=5&before=s1.0", "?after=s1.0"} {
		p, _ := readOf(t, m, opIP, slot2+"/messages"+q)
		if len(p.Messages) != 0 || p.Anew || p.Why != "" {
			t.Errorf("%s: %+v", q, p)
		}
		if strings.Contains(q, "last") && (p.Older == nil || *p.Older != "") {
			t.Errorf("%s: older %v", q, p.Older)
		}
	}
	if p, _ := readOf(t, m, opIP, slot2+"/messages?last=5"); p.Cursor != "s1.0" {
		t.Errorf("its cursor: %q", p.Cursor)
	}
	if p, _ := readOf(t, m, opIP, slot2+"/messages?after=s0.100"); !p.Anew || p.Cursor != "s1.0" {
		t.Errorf("after another session's: %+v", p)
	}
	if p, _ := readOf(t, m, opIP, slot2+"/messages?last=5&before=s0.100"); !p.Anew {
		t.Errorf("before another session's: %+v", p)
	}
	if rec := m.do(opIP, "GET", slot2+"/messages?last=5&before=x", ""); rec.Code != 400 {
		t.Errorf("no cursor: %d", rec.Code)
	}
	s := streamOf(t, m.h, opIP, slot2+"/stream", "")
	s.until("status", named("status", ""))
	time.AfterFunc(300*time.Millisecond, func() { f.box.say("s1", strings.TrimSpace(said(0))) })
	p, _ := readOf(t, m, opIP, slot2+"/messages?wait=20&after=s1.0")
	sameTexts(t, "waited for", textsOf(p.Messages), []string{"m0"})
	s.until("m0", named("message", `"m0"`))
}

// A first page of a watched agent may begin in a line that is still written: its cursor is not anew by that.
func TestAFirstPageInALineThatIsWritten(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.mu.Lock()
	f.box.files["s1"] = said(0) + `{"type":"system","x":"` + strings.Repeat("i", 3<<20)
	f.box.mu.Unlock()
	p, _ := readOf(t, m, opIP, slot2+"/messages")
	if p.Cursor == "" {
		t.Fatalf("%+v", p)
	}
	if on, _ := readOf(t, m, opIP, slot2+"/messages?after="+p.Cursor); on.Anew || on.Cursor != p.Cursor {
		t.Errorf("after %s: %+v", p.Cursor, on)
	}
}

// reading is how many follow a transcript now.
func (b *boxFake) reading() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.now
}
