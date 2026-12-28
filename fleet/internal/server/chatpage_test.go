package server

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// aTranscript has n messages in lines of one, two or three, and lines that show nothing between them.
func aTranscript(r *rand.Rand, n int) (string, []string) {
	var b strings.Builder
	var want []string
	for i := 0; len(want) < n; i++ {
		switch r.Intn(6) {
		case 0:
			fmt.Fprintf(&b, `{"type":"system","uuid":"s%d","x":"%s"}`+"\n", i, strings.Repeat("y", r.Intn(3000)))
		case 1:
			var blocks []string
			for range min(1+r.Intn(3), n-len(want)) {
				blocks = append(blocks, fmt.Sprintf(`{"type":"text","text":"m%d"}`, len(want)))
				want = append(want, fmt.Sprintf("m%d", len(want)))
			}
			fmt.Fprintf(&b, `{"type":"assistant","uuid":"a%d","message":{"content":[%s]}}`+"\n", i, strings.Join(blocks, ","))
		default:
			fmt.Fprintf(&b, `{"type":"user","uuid":"u%d","message":{"content":"m%d"}}`+"\n", i, len(want))
			want = append(want, fmt.Sprintf("m%d", len(want)))
		}
	}
	return b.String(), want
}

func textsOf(ms []fleetapi.ChatMessage) (out []string) {
	for _, m := range ms {
		out = append(out, m.Text)
	}
	return out
}

func sameTexts(t *testing.T, what string, got, want []string) {
	t.Helper()
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("%s: %d messages %.200v, want %d %.200v", what, len(got), got, len(want), want)
	}
}

// backward reads all by pages from the end, and says how many it took.
func backward(t *testing.T, read func(query string) fleetapi.ChatMessages, last int) (all []string, first fleetapi.ChatMessages) {
	t.Helper()
	page := read(fmt.Sprintf("last=%d", last))
	first, all = page, textsOf(page.Messages)
	for n := 0; page.Older != nil && *page.Older != ""; n++ {
		if n > 2000 {
			t.Fatal("no end to it")
		}
		page = read(fmt.Sprintf("last=%d&before=%s", last, url.QueryEscape(*page.Older)))
		all = append(textsOf(page.Messages), all...)
	}
	if page.Older == nil {
		t.Fatal("it does not say whether there is more before")
	}
	return all, first
}

func TestAPageFromTheEnd(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewSource(3))
	for _, n := range []int{1, 2, 7, 60, 400} {
		c := newChatRig(t) // each with its own 240 requests a minute
		read := func(q string) fleetapi.ChatMessages { m, _ := c.read(q); return m }
		text, want := aTranscript(r, n)
		c.f.mu.Lock()
		c.f.transcript["claude-out"] = text
		c.f.mu.Unlock()
		for _, last := range []int{1, 7, 100} {
			if n/last > 100 {
				continue
			}
			all, first := backward(t, read, last)
			sameTexts(t, fmt.Sprintf("%d by %d", n, last), all, want)
			// The cursor of a page goes on where it ends, with nothing new after it.
			if on := read("after=" + first.Cursor); len(on.Messages) != 0 || on.Anew {
				t.Errorf("after the end: %+v", on)
			}
		}
		// Every message's own cursor is good both ways.
		page := read("last=500")
		for i := 0; i < len(page.Messages); i += 1 + len(page.Messages)/20 {
			at := url.QueryEscape(page.Messages[i].Cursor)
			sameTexts(t, "after "+at, textsOf(read("after="+at).Messages), want[i+1:])
			back := read("last=500&before=" + at)
			sameTexts(t, "before "+at, textsOf(back.Messages), want[:i+1])
		}
	}
}

func TestAHalfLineAndOneTooLong(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	line := func(s string) string {
		return `{"type":"user","uuid":"` + s + `","message":{"content":"` + s + `"}}` + "\n"
	}
	// The end is a line that is being written: it is not shown, and comes after.
	c.f.write("claude-out", line("a")+line("b"))
	half := line("c")
	c.f.write("claude-out", half[:20])
	p, _ := c.read("last=5")
	sameTexts(t, "half", textsOf(p.Messages), []string{"a", "b"})
	c.f.write("claude-out", half[20:])
	next, _ := c.read("after=" + p.Cursor)
	sameTexts(t, "the rest of it", textsOf(next.Messages), []string{"c"})
	// An image is longer than a piece.
	c.f.write("claude-out", `{"type":"system","x":"`+strings.Repeat("i", chatPiece+chatPiece/2)+`"}`+"\n"+line("d"))
	p, _ = c.read("last=5")
	sameTexts(t, "over an image", textsOf(p.Messages), []string{"a", "b", "c", "d"})
	// A cursor that a reading from the front has in the middle of it still counts.
	n := int64(3 * len(line("a")))
	if q, _ := c.read("after=claude-out." + strconv.FormatInt(n+chatPiece, 10)); q.Anew {
		t.Error("in the middle of an image: anew")
	}
}

func TestACursorThatIsNoLongerGood(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	text, want := aTranscript(rand.New(rand.NewSource(5)), 30)
	c.f.write("claude-out", text)
	end, _ := c.read("last=30")
	bad := []string{"claude-old.77", "claude-out." + strconv.Itoa(len(text)+9), "claude-out." + strconv.Itoa(len(text)-3)}
	for _, at := range bad {
		if p, _ := c.read("after=" + at); !p.Anew {
			t.Errorf("after %s: not anew", at)
		} else {
			sameTexts(t, "an old app begins at the start", textsOf(p.Messages), want)
		}
		if p, _ := c.read("last=5&before=" + at); !p.Anew || len(p.Messages) != 0 {
			t.Errorf("before %s: %+v", at, p)
		}
		s := streamOf(t, c.h, outIP, chats+"/chat-out/stream?after="+at, "")
		if first := s.until("anew", func(sseEvent) bool { return true }); first[0].name != "anew" {
			t.Errorf("stream after %s: %+v", at, first)
		}
	}
	// Cut, and grown beyond the cursor again.
	c.f.mu.Lock()
	c.f.transcript["claude-out"] = strings.Repeat(`{"type":"system","x":"another"}`+"\n", 400)
	c.f.mu.Unlock()
	if p, _ := c.read("after=" + end.Cursor); !p.Anew {
		t.Error("another text under the same name: not anew")
	}
	for _, q := range []string{"last=x", "last=-1", "before=x", "before=claude-out.1&after=claude-out.1"} {
		if rec := c.do(outIP, "GET", chats+"/chat-out/messages?"+q, ""); rec.Code != 400 {
			t.Errorf("%s: %d", q, rec.Code)
		}
	}
	// Without the new words nothing is another than it was.
	if rec := c.do(outIP, "GET", chats+"/chat-out/messages", ""); strings.Contains(rec.Body.String(), "older") || strings.Contains(rec.Body.String(), `"cursor":"","`) || strings.Contains(rec.Body.String(), "anew") {
		t.Errorf("an old app's answer: %.300s", rec.Body)
	}
}

func TestAStreamAfterLong(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	text, _ := aTranscript(rand.New(rand.NewSource(6)), 5)
	c.f.write("claude-out", text)
	p, _ := c.read("last=5")
	path := chats + "/chat-out/stream?last=10&after=" + p.Cursor
	c.f.write("claude-out", `{"type":"user","uuid":"n","message":{"content":"new"}}`+"\n")
	for _, e := range streamOf(t, c.h, outIP, path, "").until("the new one", named("message", "new")) {
		if e.name == "anew" {
			t.Error("one new message: anew")
		}
	}
	more, _ := aTranscript(rand.New(rand.NewSource(7)), 11)
	c.f.write("claude-out", more)
	for _, e := range streamOf(t, c.h, outIP, path, "").until("anew", named("anew", "")) {
		if e.name == "message" {
			t.Errorf("sent before it: %+v", e)
		}
	}
	// Without last all of it comes, as ever.
	streamOf(t, c.h, outIP, chats+"/chat-out/stream?after="+p.Cursor, "").until("the last one", named("message", `"m10"`))
}

func TestPagesOfAnAgentsChat(t *testing.T) {
	t.Parallel()
	m, man := newAgentChatRig(t)
	other, s := m.chat(adaIP, `{"profile":"helpdesk"}`), m.chat(adaIP, `{"profile":"helpdesk"}`)
	says := func(chat, text string) error {
		return man.DB.SaveChat(chat, func(int64) any { return struct{}{} }, &ledger.ChatMessage{Role: "user", Text: text, At: m.now}, nil)
	}
	var want []string
	for i := range 23 {
		if err := says(s.ID, fmt.Sprintf("m%d", i)); err != nil {
			t.Fatal(err)
		}
		if err := says(other.ID, "not this"); err != nil {
			t.Fatal(err)
		}
		want = append(want, fmt.Sprintf("m%d", i))
	}
	path := chats + "/" + s.ID + "/messages?"
	read := func(q string) (p fleetapi.ChatMessages) {
		t.Helper()
		rec := m.do(adaIP, "GET", path+q, "")
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &p) != nil {
			t.Fatalf("%s: %d %s", q, rec.Code, rec.Body)
		}
		return p
	}
	for _, last := range []int{1, 5, 23, 100} {
		all, first := backward(t, read, last)
		sameTexts(t, fmt.Sprintf("by %d", last), all, want)
		if on := read("after=" + first.Cursor); len(on.Messages) != 0 || on.Anew {
			t.Errorf("after the end: %+v", on)
		}
	}
	foreign := m.do(adaIP, "GET", chats+"/"+other.ID+"/messages?last=1", "").Body.Bytes()
	var o fleetapi.ChatMessages
	_ = json.Unmarshal(foreign, &o)
	if p := read("after=" + o.Cursor); !p.Anew || len(p.Messages) != 23 {
		t.Errorf("another chat's cursor: %v, %d", p.Anew, len(p.Messages))
	}
	if p := read("last=3&before=" + o.Cursor); !p.Anew || len(p.Messages) != 0 {
		t.Errorf("before another chat's: %+v", p)
	}
	first := read("").Messages[0].ID
	streamOf(t, m.h, adaIP, chats+"/"+s.ID+"/stream?last=5&after="+first, "").until("anew", named("anew", ""))
	streamOf(t, m.h, adaIP, chats+"/"+s.ID+"/stream?last=50&after="+first, "").until("the last", named("message", "m22"))
}

func TestPagesOfAWatchedAgent(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	var ls, want []string
	for i := range 9000 { // more than is in memory
		ls = append(ls, saysLine(fmt.Sprintf("n%05d", i), "assistant", fmt.Sprintf("word%05d %s", i, strings.Repeat("w", 900))))
		want = append(want, fmt.Sprintf("word%05d", i))
	}
	f.box.say("s1", ls...)
	read := func(q string) fleetapi.ChatMessages {
		l, _ := readOf(t, m, adaIP, slot2+"/messages?"+q)
		for i := range l.Messages {
			l.Messages[i].Text, _, _ = strings.Cut(l.Messages[i].Text, " ")
		}
		return l
	}
	all, first := backward(t, read, 500)
	sameTexts(t, "all of it", all, want)
	if len(first.Messages) != 500 {
		t.Errorf("a page of %d", len(first.Messages))
	}
	if l := read("last=5&before=s0.100"); !l.Anew || len(l.Messages) != 0 {
		t.Errorf("another session's: %+v", l)
	}
	if l := read("after=s0.100"); !l.Anew {
		t.Error("after another session's: not anew")
	}
	if rec := m.do(bobIP, "GET", "/v1/agents/agent-07/chat/messages?last=5", ""); strings.Contains(rec.Body.String(), "word") {
		t.Errorf("not theirs to see: %.200s", rec.Body)
	}
}

// A chat that waits for who says what may be read is paged and gone on with like any other, each message with its writer.
func TestAHeldChatIsStillPaged(t *testing.T) {
	t.Parallel()
	m, man := newAgentChatRig(t)
	man.Hold = func() string { return "nobody can be asked" }
	s := m.chat(adaIP, `{"profile":"helpdesk","text":"m0"}`)
	path := chats + "/" + s.ID + "/messages"
	read := func(q string) (p fleetapi.ChatMessages) {
		t.Helper()
		rec := m.do(adaIP, "GET", path+"?"+q, "")
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &p) != nil {
			t.Fatalf("%s: %d %s", q, rec.Code, rec.Body)
		}
		for _, x := range p.Messages {
			if x.By == nil || x.By.Name == "" {
				t.Errorf("%s: %+v has no writer", q, x)
			}
		}
		return p
	}
	first := read("last=1")
	for _, text := range []string{"m1", "m2"} {
		if rec := m.do(adaIP, "POST", path, `{"text":"`+text+`"}`); rec.Code != 200 {
			t.Fatal(rec.Code, rec.Body)
		}
	}
	man.Step(t.Context(), time.Now())
	if status, _, why := man.Status(s.ID); status != "paused" || why != "nobody can be asked" {
		t.Fatalf("not held: %s %q", status, why)
	}
	sameTexts(t, "after", textsOf(read("after="+first.Cursor).Messages), []string{"m1", "m2"})
	end := read("last=1")
	sameTexts(t, "the end", textsOf(end.Messages), []string{"m2"})
	sameTexts(t, "before", textsOf(read("last=5&before="+*end.Older).Messages), []string{"m0", "m1"})
}

// A desk session's pages name the writer of each message, as its messages after a cursor do.
func TestPagesOfADeskSessionNameTheWriters(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	c.f.wrote = func(_, text string) *who.Person { by, _ := who.Read(text); return by }
	var b strings.Builder
	for i := range 3 {
		b.WriteString(saysLine(fmt.Sprintf("w%d", i), "user", friendLine+fmt.Sprintf("m%d", i)) + "\n")
	}
	c.f.write("claude-out", b.String())
	named := func(what string, ms []fleetapi.ChatMessage, want ...string) {
		t.Helper()
		sameTexts(t, what, textsOf(ms), want)
		for _, m := range ms {
			if m.By == nil || m.By.Email != "friend@example.com" {
				t.Errorf("%s: %q by %+v", what, m.Text, m.By)
			}
		}
	}
	end, _ := c.read("last=1")
	named("the end", end.Messages, "m2")
	if end.Older == nil {
		t.Fatal("nothing older")
	}
	back, _ := c.read("last=5&before=" + url.QueryEscape(*end.Older))
	named("before", back.Messages, "m0", "m1")
	all, _ := c.read("")
	named("all", all.Messages, "m0", "m1", "m2")
}
