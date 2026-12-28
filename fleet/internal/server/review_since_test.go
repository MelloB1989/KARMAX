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

// The review of last, before and anew: what fails here is a finding, what passes is a try that did not break it.

func setText(c *chatRig, text string) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	c.f.transcript["claude-out"] = text
}

func said(i int) string {
	return saysLine(fmt.Sprintf("u%d", i), "assistant", fmt.Sprintf("m%d", i)) + "\n"
}

// A line of exactly one piece is read by after, and passed over by last.
func TestReviewALineOfExactlyOnePiece(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	line := said(1)
	line = strings.Replace(line, `"m1"`, `"m1`+strings.Repeat("x", chatPiece-len(line))+`"`, 1)
	if len(line) != chatPiece {
		t.Fatal(len(line))
	}
	setText(c, said(0)+line+said(2))
	var full []string
	for after, more := "", true; more; {
		p, _ := c.read("after=" + after)
		for _, m := range p.Messages {
			full = append(full, m.ID)
		}
		after, more = p.Cursor, p.More
	}
	p, _ := c.read("last=10")
	var got []string
	for _, m := range p.Messages {
		got = append(got, m.ID)
	}
	sameTexts(t, "from the end", got, full)
}

// Each cursor of the stream and of the pages splits a transcript with no hole and no double.
func TestReviewEveryCursorSplitsIt(t *testing.T) {
	t.Parallel()
	mixed := func(i int, of string) string {
		return jl(map[string]any{"type": "user", "uuid": fmt.Sprintf("x%d", i), "message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "tu-" + of, "content": "out"},
			map[string]any{"type": "text", "text": fmt.Sprintf("x%d-a", i)}, map[string]any{"type": "text", "text": fmt.Sprintf("x%d-b", i)}}}}) + "\n"
	}
	two := func(i int) string {
		return jl(map[string]any{"type": "assistant", "uuid": fmt.Sprintf("y%d", i), "message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "text", "text": fmt.Sprintf("y%d", i)},
			map[string]any{"type": "tool_use", "id": fmt.Sprintf("tu-y%d", i), "name": "Read", "input": map[string]string{"file_path": fmt.Sprintf("/y%d", i)}},
			map[string]any{"type": "tool_use", "id": fmt.Sprintf("tu-z%d", i), "name": "Read", "input": map[string]string{"file_path": fmt.Sprintf("/z%d", i)}}}}}) + "\n"
	}
	var b strings.Builder
	for i := range 6 {
		b.WriteString(said(i) + two(i) + mixed(i, fmt.Sprintf("y%d", i)) + `{"type":"system"}` + "\n" + resultLine(fmt.Sprintf("r%d", i), fmt.Sprintf("z%d", i), "ok") + "\n")
	}
	b.WriteString(saysLine("end", "assistant", "the end") + "\n")
	c := newChatRig(t)
	setText(c, b.String())
	whole, _ := c.read("last=500")
	want := textsOf(whole.Messages)
	var cursors []string
	for _, m := range whole.Messages {
		cursors = append(cursors, m.Cursor)
	}
	s := streamOf(t, c.h, outIP, chats+"/chat-out/stream", "")
	for _, e := range s.until("the end", named("message", "the end")) {
		if e.id != "" {
			cursors = append(cursors, e.id)
		}
	}
	slices.Sort(cursors)
	for i, at := range slices.Compact(cursors) {
		if i%55 == 54 { // 240 requests a minute
			c = newChatRig(t)
			setText(c, b.String())
		}
		q := url.QueryEscape(at)
		back, _ := c.read("last=500&before=" + q)
		on, _ := c.read("after=" + q)
		if back.Anew || on.Anew {
			t.Fatalf("%s: anew", at)
		}
		sameTexts(t, at, append(textsOf(back.Messages), textsOf(on.Messages)...), want)
	}
}

// The transcript is cut and goes on while a stream is open: what is new must come, or anew.
func TestReviewCutUnderAnOpenStream(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	var old, now strings.Builder
	for i := range 20 {
		old.WriteString(said(i))
	}
	setText(c, old.String())
	p, _ := c.read("last=5")
	s := streamOf(t, c.h, outIP, chats+"/chat-out/stream?last=100&after="+p.Cursor, "")
	s.until("status", named("status", ""))
	time.Sleep(300 * time.Millisecond)
	for i := 100; i < 130; i++ {
		now.WriteString(said(i))
	}
	setText(c, now.String())
	got := s.until("the last new one, or anew", func(e sseEvent) bool {
		return e.name == "anew" || e.name == "message" && strings.Contains(e.data, `"m129"`)
	})
	if got[len(got)-1].name == "anew" {
		return
	}
	n := 0
	for _, e := range got {
		if e.name == "message" {
			n++
		}
	}
	again, _ := c.read("last=100&after=" + url.QueryEscape(got[len(got)-1].id))
	if n != 30 {
		t.Errorf("%d of the 30 new messages came, no anew; its cursor is good afterwards (anew=%v), so the hole stays", n, again.Anew)
	}
}

// A watched agent's transcript is written anew under its id: as for a desk session, its old cursors are over.
func TestReviewAWatchedTranscriptWrittenAnew(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	for i := range 20 {
		f.box.say("s1", strings.TrimSpace(said(i)))
	}
	p, _ := readOf(t, m, opIP, slot2+"/messages?last=5")
	time.Sleep(300 * time.Millisecond) // its reader has left
	f.box.mu.Lock()
	f.box.files["s1"] = strings.Repeat(`{"type":"system","x":"another transcript"}`+"\n", 100) + said(100)
	f.box.mu.Unlock()
	if on, _ := readOf(t, m, opIP, slot2+"/messages?after="+p.Cursor); !on.Anew {
		t.Errorf("after %s in another text: not anew, %d messages", p.Cursor, len(on.Messages))
	}
}

// An app that waits at an agent which began a session that says nothing yet has to wait, as before.
func TestReviewALongPollThatDoesNotWait(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.mu.Lock()
	f.box.files["s1"] = "" // it has begun, and no line of it is whole yet
	f.box.mu.Unlock()
	cursor, began, n := "s0.100", time.Now(), 0
	for time.Since(began) < 900*time.Millisecond && n < 50 {
		p, _ := readOf(t, m, opIP, slot2+"/messages?wait=1&after="+cursor)
		cursor = p.Cursor
		n++
	}
	if n > 3 {
		t.Errorf("%d answers in %s, each with the cursor %q again", n, time.Since(began).Round(time.Millisecond), cursor)
	}
}

// The docs say that last on a stream is the same for an agent that is watched.
func TestReviewLastOnAWatchedStream(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	for i := range 300 {
		f.box.say("s1", strings.TrimSpace(said(i)))
	}
	p, _ := readOf(t, m, opIP, slot2+"/messages?last=250")
	s := streamOf(t, m.h, opIP, slot2+"/stream?last=10&after="+p.Messages[0].Cursor, "")
	n := 0
	for _, e := range s.until("anew, or the end", func(e sseEvent) bool {
		return e.name == "anew" || e.name == "message" && strings.Contains(e.data, `"m299"`)
	}) {
		if e.name == "message" {
			n++
		}
	}
	if n > 10 {
		t.Errorf("last=10: %d messages and no anew", n)
	}
}

// Whoever may not read a session, or only words of it, gets no more by the new words.
func TestReviewRightsOfPages(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	for _, s := range []string{"claude-out", "claude-friend", "claude-mate", "claude-op", "claude-desk"} {
		c.f.write(s, said(1)+said(2))
	}
	for _, ip := range []string{outIP, friendIP, palIP, opIP} {
		for _, s := range []string{"chat-out", "chat-friend", "chat-mate", "chat-op", "desk-1"} {
			plain := c.do(ip, "GET", chats+"/"+s+"/messages", "").Code
			at := "claude-" + strings.TrimPrefix(strings.TrimPrefix(s, "chat-"), "desk-1") + "." + strconv.Itoa(len(said(1)))
			for _, q := range []string{"last=5", "last=5&before=" + at} {
				if got := c.do(ip, "GET", chats+"/"+s+"/messages?"+q, "").Code; got != plain {
					t.Errorf("%s %s %s: %d, without it %d", ip, s, q, got, plain)
				}
			}
		}
	}
}

func TestReviewWatchedPagesAreMaskedTheSame(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	for _, ip := range []string{opIP, bobIP} {
		full, body := readOf(t, m, ip, slot2+"/messages")
		want := textsOf(full.Messages)
		read := func(q string) fleetapi.ChatMessages {
			p, b := readOf(t, m, ip, slot2+"/messages?"+q)
			for _, secret := range []string{heldSecret, madeKey, "container-key-77"} {
				if strings.Contains(b, secret) {
					t.Errorf("%s %s: %s", ip, q, secret)
				}
			}
			return p
		}
		if strings.Contains(body, heldSecret) {
			t.Error("the full reading has it")
		}
		for _, last := range []int{1, 2, 100} {
			all, _ := backward(t, read, last)
			sameTexts(t, ip, all, want)
		}
	}
}

// last of 100 MB: what is usual, and what the worst costs.
func TestReviewCostOfLast(t *testing.T) {
	c := newChatRig(t)
	usual := saysLine("u", "assistant", strings.Repeat("w", 2000)) + "\n"
	nothing := `{"type":"system","x":"` + strings.Repeat("s", 4000) + `"}` + "\n"
	for name, text := range map[string]string{
		"messages of 2 KB": strings.Repeat(usual, 100<<20/len(usual)),
		"no message in it": strings.Repeat(nothing, 100<<20/len(nothing)),
	} {
		setText(c, text)
		began := time.Now()
		p, _ := c.read("last=100")
		t.Logf("%s: last=100 took %s, %d messages, older %q", name, time.Since(began).Round(time.Millisecond), len(p.Messages), *p.Older)
	}
}

// Messages arrive while the end is read, and half lines with them: the page and what follows its cursor have no hole and no double.
func TestReviewOneArrivesWhileTheEndIsRead(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	c.f.write("claude-out", said(0))
	const all = 3000
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 1; i < all; i++ {
			l := said(i)
			c.f.write("claude-out", l[:len(l)/2])
			c.f.write("claude-out", l[len(l)/2:])
			if i%20 == 0 {
				time.Sleep(time.Millisecond)
			}
		}
	}()
	for range 60 {
		p, _ := c.read("last=7")
		on, _ := c.read("after=" + p.Cursor)
		got := append(textsOf(p.Messages), textsOf(on.Messages)...)
		if *p.Older != "" {
			back, _ := c.read("last=3&before=" + *p.Older)
			got = append(textsOf(back.Messages), got...)
		}
		for i := 1; i < len(got); i++ {
			a, _ := strconv.Atoi(got[i-1][1:])
			b, _ := strconv.Atoi(got[i][1:])
			if b != a+1 {
				t.Fatalf("%s after %s", got[i], got[i-1])
			}
		}
	}
	<-done
}
