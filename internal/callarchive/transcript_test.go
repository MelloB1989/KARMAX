package callarchive

import (
	"strings"
	"testing"
	"time"
)

// ev builds an event at offset seconds from start.
func ev(start time.Time, sec float64, kind string, kv ...any) event {
	f := map[string]any{"kind": kind}
	for i := 0; i+1 < len(kv); i += 2 {
		v := kv[i+1]
		if n, ok := v.(int); ok {
			v = float64(n)
		}
		f[kv[i].(string)] = v
	}
	return event{kind: kind, at: start.Add(time.Duration(sec * float64(time.Second))), f: f}
}

func TestTranscriptFollowsWhatWasActuallySaid(t *testing.T) {
	s := time.Date(2026, 11, 2, 9, 0, 0, 0, time.Local)
	evs := []event{
		ev(s, 0, "start", "peer", "15550100123@s.whatsapp.example.com", "peer_name", "Ada Example"),
		ev(s, 0.1, "accepted"),
		ev(s, 0.8, "screening"),
		// The greeting is cut off part-way by the caller.
		ev(s, 1, "saying", "for", 0, "more", false, "text", "Hello, this is the assistant."),
		ev(s, 1.1, "saying", "for", 0, "more", true, "text", "How can I help?"),
		ev(s, 2, "yield", "seq", 1),
		ev(s, 2, "interrupt", "frames_played", 11),
		ev(s, 2.4, "stale_dropped", "for", 0, "reason", "opening cut", "text", "I can also take notes."),
		ev(s, 4, "heard", "id", 1, "text", "Hi there.", "screened", true, "tail", false, "interrupted", true),
		ev(s, 4, "ack", "for", 1),
		ev(s, 5, "saying", "for", 1, "more", false, "text", "Hi!"),
		ev(s, 5.1, "saying", "for", 1, "more", true, "text", "What do you need?"),
		// Talk near the phone, not meant for the assistant.
		ev(s, 9, "heard", "id", 2, "text", "Put it on the table.", "screened", true),
		ev(s, 9.2, "ignored", "for", 2),
		// A turn taken early, then taken back when the caller carried on.
		ev(s, 12, "heard", "id", 3, "text", "Can you", "screened", true),
		ev(s, 12.1, "ack", "for", 3),
		ev(s, 12.5, "saying", "for", 3, "more", false, "text", "Sure, what?"),
		ev(s, 12.6, "retracted", "for", 3),
		ev(s, 13, "heard", "id", 4, "text", "Can you call the office?", "screened", true),
		ev(s, 13.1, "ack", "for", 4),
		ev(s, 13.4, "stale_dropped", "for", 3, "reason", "retracted", "text", "Of course."),
		ev(s, 14, "saying", "for", 4, "more", false, "text", "Calling them now."),
		ev(s, 14.1, "saying", "for", 4, "more", true, "text", "It will take a minute."),
		// The caller speaks over the reply: interrupt comes before the ack.
		ev(s, 16, "heard", "id", 5, "text", "Wait.", "screened", true),
		ev(s, 16, "interrupt", "frames_played", 200),
		ev(s, 16, "ack", "for", 5),
		ev(s, 16.5, "stale_dropped", "for", 4, "reason", "interrupted", "text", "I will text you."),
		ev(s, 16.6, "stale_dropped", "for", 4, "reason", "interrupted", "text", "Bye."),
		// An interrupt after a new ack stops the filler, not the old reply.
		ev(s, 18, "heard", "id", 6, "text", "Never mind.", "screened", true),
		ev(s, 18, "ack", "for", 6),
		ev(s, 18.2, "interrupt", "frames_played", 220),
		ev(s, 19, "heard", "id", 7, "text", "and goodbye", "screened", true, "tail", true),
		ev(s, 19.1, "ack", "for", 7),
		ev(s, 20, "saying", "for", 7, "more", false, "text", "Goodbye."),
		ev(s, 20.2, "hangup_requested", "by", "brain"),
		ev(s, 22, "hangup_sent"),
		ev(s, 22, "finished", "reason", "brain hung up"),
	}
	tools := []toolUse{{at: s.Add(21 * time.Second), tools: []string{"call.hangup"}}}
	body, n := renderLines(buildTranscript(evs, tools), s, "Assistant")
	want := strings.Join([]string{
		"- 00:00 — connected",
		"- 00:01 Assistant: Hello, this is the assistant. How can I help? [cut off at 00:02]",
		"- 00:02 Assistant (not said: the greeting had been cut off): I can also take notes.",
		"- 00:04 Caller: Hi there.",
		"- 00:05 Assistant: Hi! What do you need?",
		"- 00:09 Caller (ignored as side talk or noise): Put it on the table.",
		"- 00:12 Assistant (not said: taken back before it played): Sure, what?",
		"- 00:13 Caller: Can you call the office?",
		"- 00:13 Assistant (not said: its turn was taken back): Of course.",
		"- 00:14 Assistant: Calling them now. It will take a minute. [cut off at 00:16]",
		"- 00:16 Caller: Wait.",
		"- 00:16 Assistant (not said: the reply had been cut off): I will text you. Bye.",
		"- 00:18 Caller: Never mind.",
		"- 00:19 Caller (continuing): and goodbye",
		"- 00:20 Assistant: Goodbye.",
		"- 00:21 [tools: call.hangup]",
		"- 00:22 — call ended: brain hung up (the assistant hung up)",
	}, "\n") + "\n"
	if body != want {
		t.Fatalf("transcript:\n%s\nwant:\n%s", body, want)
	}
	if n != 14 {
		t.Fatalf("spoken lines = %d", n)
	}
}

func TestTakenBackWordsStayWhenNothingRepeatsThem(t *testing.T) {
	s := time.Date(2026, 11, 2, 9, 0, 0, 0, time.Local)
	evs := []event{
		ev(s, 1, "heard", "id", 1, "text", "So the thing is", "screened", true),
		ev(s, 1.2, "retracted", "for", 1, "acknowledged", false),
		ev(s, 3, "finished", "reason", "call ended"),
		ev(s, 2, "terminated", "by", "peer", "reason", ""),
	}
	body, _ := renderLines(buildTranscript(evs, nil), s, "Jo")
	if !strings.Contains(body, "- 00:01 Caller (taken back): So the thing is") {
		t.Fatalf("transcript:\n%s", body)
	}
}

func TestUnscreenedTurnStartsAFiller(t *testing.T) {
	s := time.Date(2026, 11, 2, 9, 0, 0, 0, time.Local)
	evs := []event{
		ev(s, 1, "saying", "for", 0, "text", "Hello."),
		ev(s, 3, "interrupt", "frames_played", 30),
		ev(s, 3.1, "heard", "id", 1, "text", "Hi.", "interrupted", true),
		ev(s, 3.5, "interrupt", "frames_played", 34),
		ev(s, 4, "saying", "for", 1, "text", "Yes?"),
		// The reply was over; this interrupt stops the filler the new turn started.
		ev(s, 6, "heard", "id", 2, "text", "Okay.", "interrupted", false),
		ev(s, 6.2, "interrupt", "frames_played", 60),
	}
	body, _ := renderLines(buildTranscript(evs, nil), s, "Assistant")
	want := "- 00:01 Assistant: Hello. [cut off at 00:03]\n- 00:03 Caller: Hi.\n- 00:04 Assistant: Yes?\n- 00:06 Caller: Okay.\n"
	if body != want {
		t.Fatalf("transcript:\n%s\nwant:\n%s", body, want)
	}
}

func TestRenderTranscriptHeader(t *testing.T) {
	h := header{date: "2026-11-02", hms: "09:00:00", route: "landline", direction: "outgoing",
		peer: "+15550100123", outcome: "call ended", callID: "abc", duration: 134}
	out := renderTranscript(h, "", "Assistant", true)
	for _, want := range []string{"# Call on 2026-11-02 at 09:00:00", "- Route: landline", "- Direction: outgoing",
		"- Peer: +15550100123", "- Duration: 2m 14s", "- Outcome: call ended", "Nothing was said.", "right: Assistant"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
}
