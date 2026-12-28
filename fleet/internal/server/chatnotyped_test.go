package server

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

// typedLine is a user's line as Claude Code writes it: unescaped, more is its flags.
func typedLine(id, content, more string) string {
	return fmt.Sprintf(`{"type":"user","uuid":%q,%s"message":{"role":"user","content":%s}}`+"\n", id, more, content)
}

const summaryLine = `{"type":"user","uuid":"cs","isCompactSummary":true,"isVisibleInTranscriptOnly":true,"message":{"role":"user","content":"This session is being continued from a previous conversation."}}` + "\n"

// What Claude Code writes in a person's place is no message of theirs; a command is what they typed.
func TestWhatNobodyTypedIsNoMessage(t *testing.T) {
	t.Parallel()
	const typed = `"origin":{"kind":"human"},"promptSource":"typed",`
	for name, tc := range map[string]struct{ line, want string }{
		"a summary":           {summaryLine, ""},
		"a command":           {typedLine("x", `"<command-name>/compact</command-name>\n            <command-message>compact</command-message>\n            <command-args></command-args>"`, ""), "/compact"},
		"with words":          {typedLine("x", `"<command-message>tidy</command-message>\n<command-name>/tidy</command-name>\n<command-args>the <b> list\nand more</command-args>"`, ""), "/tidy the <b> list\nand more"},
		"what it put out":     {typedLine("x", `"<local-command-stdout>Compacted</local-command-stdout>"`, ""), ""},
		"its caveat":          {typedLine("x", `"<local-command-caveat>Caveat</local-command-caveat>"`, `"isMeta":true,`), ""},
		"a shell's line":      {typedLine("x", `"<bash-input>ls</bash-input>"`, ""), "!ls"},
		"what that put out":   {typedLine("x", `"<bash-stdout>a b</bash-stdout><bash-stderr></bash-stderr>"`, ""), ""},
		"an interrupted turn": {typedLine("x", `[{"type":"text","text":"[Request interrupted by user]"}]`, ""), ""},
		"an interrupted tool": {typedLine("x", `[{"type":"text","text":"[Request interrupted by user for tool use]"}]`, ""), ""},
		"a task that ended":   {typedLine("x", `"<task-notification>done</task-notification>"`, `"origin":{"kind":"task-notification"},"promptSource":"system",`), ""},
		"a person's words":    {typedLine("x", `"This session is being continued from a previous conversation."`, typed), "This session is being continued from a previous conversation."},
		"that look like it":   {typedLine("x", `"<local-command-stdout>why do I see this?"`, typed), "<local-command-stdout>why do I see this?"},
		"words after output":  {typedLine("x", `"<local-command-stdout>Compacted</local-command-stdout>\nwhy is this here?"`, ""), "<local-command-stdout>Compacted</local-command-stdout>\nwhy is this here?"},
		"after a shell's":     {typedLine("x", `"<bash-stdout>a</bash-stdout><bash-stderr></bash-stderr> what is a?"`, ""), "<bash-stdout>a</bash-stdout><bash-stderr></bash-stderr> what is a?"},
		"after a command":     {typedLine("x", `"<command-name>/tidy</command-name>\n<command-args>all</command-args>\nwhat does this do?"`, ""), "<command-name>/tidy</command-name>\n<command-args>all</command-args>\nwhat does this do?"},
		"output of lines":     {typedLine("x", `"<local-command-stdout>a\nb</local-command-stdout>\n"`, ""), ""},
		"that speak of it":    {typedLine("x", `"it said [Request interrupted by user] again"`, ""), "it said [Request interrupted by user] again"},
	} {
		ms, _ := chatMessages([]byte(tc.line), 0, nil)
		got := ""
		for _, m := range ms {
			got += m.Text
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// A phone that kept the wrong message begins anew, once; one that has none does not.
func TestAKeptSummaryGoesOnce(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	c.f.write("claude-out", said(0)+said(1))
	clean := len(said(0) + said(1))
	c.f.write("claude-out", summaryLine+said(2))
	all := clean + len(summaryLine+said(2))
	read := func(cursor string) (bool, string, string) {
		m, _ := c.read("after=" + url.QueryEscape(cursor))
		return m.Anew, m.Cursor, strings.Join(textsOf(m.Messages), ",")
	}
	if anew, _, got := read("claude-out." + strconv.Itoa(clean)); anew || got != strings.Join(countTo(2, 3), ",") {
		t.Errorf("before the summary: anew %v, %s", anew, got)
	}
	anew, cursor, got := read("claude-out." + strconv.Itoa(all))
	if !anew || got != strings.Join(countTo(0, 3), ",") {
		t.Errorf("a place from before: anew %v, %s", anew, got)
	}
	if anew, _, got := read(cursor); anew || got != "" {
		t.Errorf("again: anew %v, %s", anew, got)
	}
	page, _ := c.read("last=5")
	for _, at := range []string{page.Cursor, page.Messages[2].Cursor} {
		if anew, _, _ := read(at); anew {
			t.Errorf("a page's cursor %s is anew", at)
		}
	}
	if q, _ := c.read("last=5&before=" + "claude-out." + strconv.Itoa(all)); q.Anew || len(q.Messages) != 3 {
		t.Errorf("what is older: %+v", q)
	}
}

func TestAKeptSummaryGoesFromAnOpenStreamToo(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	text := said(0) + summaryLine + said(1)
	c.f.write("claude-out", text)
	path := chats + "/chat-out/stream?after=claude-out."
	is := func(evs []sseEvent, name string) (n int) {
		for _, ev := range evs {
			if ev.name == name {
				n++
			}
		}
		return n
	}
	evs := streamOf(t, c.h, outIP, path+strconv.Itoa(len(text)), "").until("the last message", named("message", "m1"))
	if is(evs, "anew") != 1 || is(evs, "message") != 2 {
		t.Errorf("a place from before: %+v", evs)
	}
	s := streamOf(t, c.h, outIP, path+"0"+strconv.Itoa(len(text)), "")
	c.f.write("claude-out", said(2))
	if evs := s.until("what comes", named("message", "m2")); is(evs, "anew") != 0 || is(evs, "message") != 1 {
		t.Errorf("a place of now: %+v", evs)
	}
}
