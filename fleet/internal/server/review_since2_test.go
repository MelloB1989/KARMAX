package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The second look at what a client that keeps a conversation goes through, after its repair.

// settles is a client with a cursor: the stream, and what came since by requests whenever that says anew.
// It answers with what it got, and how many streams it took.
func settles(t *testing.T, h http.Handler, ip, path, cursor, end, query string) (got []string, streams int) {
	t.Helper()
	for streams = 1; streams < 6; streams++ {
		s := streamOf(t, h, ip, path+"/stream?"+query+"after="+url.QueryEscape(cursor), "")
		evs := s.until("its end, or anew", func(e sseEvent) bool {
			return e.name == "anew" || e.name == "message" && strings.Contains(e.data, `"`+end+`"`)
		})
		s.cut()
		for _, e := range evs {
			if e.name == "message" {
				var m fleetapi.ChatMessage
				if err := json.Unmarshal([]byte(e.data), &m); err != nil {
					t.Fatal(err)
				}
				got, cursor = append(got, m.Text), e.id
			}
		}
		if evs[len(evs)-1].name != "anew" {
			return got, streams
		}
		for more := true; more; {
			rec := tdo(t, h, "GET", path+"/messages?after="+url.QueryEscape(cursor), ip, "", "")
			var p fleetapi.ChatMessages
			if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil || rec.Code != 200 {
				t.Fatalf("%d %.200s", rec.Code, rec.Body)
			}
			if p.Anew {
				t.Fatalf("after %s: anew", cursor)
			}
			got = append(got, textsOf(p.Messages)...)
			cursor, more = p.Cursor, p.More
		}
		if len(got) > 0 && got[len(got)-1] == end {
			return got, streams
		}
	}
	return got, streams
}

// A transcript of many MB with lines longer than a piece in it: from any cursor a client is there after one anew, with all of it.
func TestReview2AClientSettles(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	var starts []int
	const all = 900
	for i := range all {
		if i == 300 || i == 850 {
			b.WriteString(`{"type":"system","x":"` + strings.Repeat("i", chatPiece+chatPiece/8) + `"}` + "\n")
		}
		starts = append(starts, b.Len())
		b.WriteString(said(i))
		b.WriteString(`{"type":"system","x":"` + strings.Repeat("s", 2000) + `"}` + "\n")
	}
	text := b.String()
	run := func(t *testing.T, h http.Handler, ip, path, claude string) {
		for _, from := range []int{0, 299, 300, 500, 780, 849, 850, 899} {
			for _, query := range []string{"last=100&", ""} {
				got, streams := settles(t, h, ip, path, fmt.Sprintf("%s.%d", claude, starts[from]), "m899", query)
				if want := countTo(from, all); !slices.Equal(got, want) {
					t.Errorf("from %d (%s): %d messages, want %d", from, query, len(got), len(want))
				}
				if streams > 2 || query == "" && streams > 1 {
					t.Errorf("from %d (%s): %d streams", from, query, streams)
				}
			}
		}
	}
	t.Run("desk", func(t *testing.T) {
		c := newChatRig(t)
		setText(c, text)
		run(t, c.h, outIP, chats+"/chat-out", "claude-out")
	})
	t.Run("watched", func(t *testing.T) {
		m, f := newWatchRig(t)
		f.box.mu.Lock()
		f.box.files["s1"] = text
		f.box.mu.Unlock()
		// No further back than a reader goes: from 300 on.
		for _, from := range []int{500, 780, 849, 850, 899} {
			for _, query := range []string{"last=100&", ""} {
				got, streams := settles(t, m.h, opIP, slot2, fmt.Sprintf("s1.%d", starts[from]), "m899", query)
				if want := countTo(from, all); !slices.Equal(got, want) {
					t.Errorf("from %d (%s): %d messages, want %d", from, query, len(got), len(want))
				}
				if streams > 2 || query == "" && streams > 1 {
					t.Errorf("from %d (%s): %d streams", from, query, streams)
				}
			}
		}
	})
}

// A line longer than a piece is written bit by bit under an open stream: nothing is anew by that, here or at the next stream.
func TestReview2ALongLineIsWritten(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, h http.Handler, ip, path string, write func(string)) {
		write(said(0))
		s := streamOf(t, h, ip, path+"/stream?last=100", "")
		at := s.until("m0", named("message", `"m0"`))
		cursor := at[len(at)-1].id
		write(`{"type":"system","x":"`)
		var evs []sseEvent
		for range 4 {
			write(strings.Repeat("i", 3<<20))
			time.Sleep(250 * time.Millisecond)
			rec := tdo(t, h, "GET", path+"/messages?after="+url.QueryEscape(cursor), ip, "", "")
			var p fleetapi.ChatMessages
			_ = json.Unmarshal(rec.Body.Bytes(), &p)
			if rec.Code != 200 || p.Anew {
				t.Errorf("after %s: %d, anew %v", cursor, rec.Code, p.Anew)
			}
			cursor = p.Cursor
		}
		write("\"}\n" + said(1))
		evs = s.until("m1", named("message", `"m1"`))
		for _, e := range evs {
			if e.name == "anew" || e.name == "session" || e.name == "message" && !strings.Contains(e.data, `"m1"`) {
				t.Errorf("%s %s", e.name, e.data)
			}
		}
		if got, n := settles(t, h, ip, path, cursor, "m1", "last=100&"); len(got) != 1 || n > 2 {
			t.Errorf("from %s: %v, %d streams", cursor, got, n)
		}
	}
	t.Run("desk", func(t *testing.T) {
		t.Parallel()
		c := newChatRig(t)
		run(t, c.h, outIP, chats+"/chat-out", func(s string) { c.f.write("claude-out", s) })
	})
	t.Run("watched", func(t *testing.T) {
		t.Parallel()
		m, f := newWatchRig(t)
		run(t, m.h, opIP, slot2, func(s string) {
			f.box.mu.Lock()
			defer f.box.mu.Unlock()
			f.box.files["s1"] += s
			close(f.box.grew)
			f.box.grew = make(chan struct{})
		})
	})
}

// The reading of a watched agent breaks off and goes on, again and again: the open stream has each message once, and nothing is anew.
func TestReview2AHostThatComesAndGoes(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.say("s1", strings.TrimSpace(said(0)))
	s := streamOf(t, m.h, opIP, slot2+"/stream?last=100", "")
	s.until("m0", named("message", `"m0"`))
	for i := 1; i < 5; i++ {
		f.box.set(true)
		for f.box.reading() > 0 {
			time.Sleep(5 * time.Millisecond)
		}
		f.box.say("s1", strings.TrimSpace(said(i)))
		f.box.set(false)
		n := 0
		for _, e := range s.until("the next", named("message", fmt.Sprintf(`"m%d"`, i))) {
			if e.name == "anew" || e.name == "session" {
				t.Errorf("%d: %s", i, e.name)
			}
			if e.name == "message" {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d: %d messages", i, n)
		}
	}
}

// A client from before: it says no last, and is told no anew by a watched agent, whatever becomes of the transcript.
func TestReview2AnOldClientOfAWatchedAgent(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	for i := range 300 {
		f.box.say("s1", strings.TrimSpace(said(i)))
	}
	known := []string{"session", "status", "settings", "message", "tool", "delta", "question"}
	for _, after := range []string{"", "s1.0", "s0.55", "s1.7", "s1.99999999"} {
		s := streamOf(t, m.h, opIP, slot2+"/stream?after="+after, "")
		n := 0
		for _, e := range s.until("the end", named("message", `"m299"`)) {
			if e.name != "" && !slices.Contains(known, e.name) {
				t.Errorf("after %q: %s", after, e.name)
			}
			if e.name == "message" {
				n++
			}
		}
		if want := map[bool]int{true: 300, false: 200}[after == "s1.0"]; n != want {
			t.Errorf("after %q: %d messages, want %d", after, n, want)
		}
		s.cut()
	}
}

// Its session has no transcript, and then a long one at once (resumed: all that was is copied): a client that waited has its end, not all of it.
func TestReview2ALongTranscriptAllAtOnce(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	s := streamOf(t, m.h, opIP, slot2+"/stream?last=100", "")
	s.until("status", named("status", ""))
	time.Sleep(100 * time.Millisecond)
	var all strings.Builder
	for i := range 3000 {
		all.WriteString(said(i) + `{"type":"system","x":"` + strings.Repeat("s", 2000) + `"}` + "\n")
	}
	f.box.say("s1", strings.TrimSpace(all.String()))
	n := 0
	for _, e := range s.until("the end, or anew", func(e sseEvent) bool {
		return e.name == "anew" || e.name == "message" && strings.Contains(e.data, `"m2999"`)
	}) {
		if e.name == "message" {
			n++
		}
	}
	if n > watchFirst+50 {
		t.Errorf("%d messages, where a first page has about %d", n, watchFirst)
	}
}
