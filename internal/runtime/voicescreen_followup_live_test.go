//go:build live

package runtime

import (
	"context"
	"os"
	"testing"

	"github.com/MelloB1989/karmax/internal/reflex"
	"go.uber.org/zap"
)

// Follow-ups, name checks and side talk from real calls, through the production screen.
func TestLiveVoiceScreenFollowUps(t *testing.T) {
	if os.Getenv("TYPESAFE_API_KEY") == "" {
		t.Skip("no TYPESAFE_API_KEY")
	}
	e, err := reflex.New(reflex.Config{Enabled: true}, zap.NewNop())
	if err != nil || e == nil {
		t.Fatalf("reflex: %v", err)
	}
	rt := &KarmaxRuntime{reflex: e}
	brief := []string{
		"assistant: Hey, it's KARMAX. What do you need?",
		"caller: Hey Jean, can you tell me my today's briefing?",
		"assistant: Nothing's underway for you today. Want me to look up anything specific, like emails, calendar, or past notes?",
	}
	yt := []string{
		"assistant: I'm sorry, I didn't catch that. Could you repeat who you mean?",
		"caller: Tansy has assigned me a story. Can you just go through it and complete it?",
		"assistant: I don't have access to the story Tansi assigned you, I'll need you to share the details like the title, what it's supposed to do, and where it's tracked, so I can help you get it done.",
		"caller: it and complete it? I said Tansey has just assigned me a story on your track. Using the CLI, I get the story details and complete it, and then send a WhatsApp message to me regarding.",
		"assistant: I can help with that, but I don't see a story assigned to you in YouTrack right now. Could you share the story ID or title so I can pull it up with the CLI and get it done?",
	}
	ytAfter := append(append([]string(nil), yt...), "caller: just check it in Y T C L I.", "assistant: I'm checking YouTrack right now for your story, give me a sec.")
	cb := []string{
		"assistant: Hey, it's KARMAX. What do you need?",
		"caller: Why is it morning purposely?",
		"assistant: I'm not sure what you mean by \"why is it morning purposely?\" can you clarify?",
		"caller: Can you call me after 10 minutes? Call me after 10 minutes.",
		"assistant: Got it, I'll call you in 10 minutes.",
	}
	side := []string{"You held up, man. say testing.", "I'm grabbing it.", "had to say recording. Some one character. what work attribute.", "Oh no. Ah yeah yeah yeah yeah."}
	cases := []struct {
		talk  []string
		heard string
		side  []string
		want  bool
	}{
		{ytAfter, "Egypt, did you check it?", nil, true},
		{ytAfter, "Hey Jean, did you check it?", nil, true},
		{yt, "Yeah. No, no, I don't know like you", nil, true},
		{yt, "just check it in Y T C L I.", nil, true},
		{cb, "Hello, Jean. Are you there?", side, true},
		{brief, "Can you give me the brief on the ORG pipeline and the ORG stories?", nil, true},
		{brief, "Yeah, check my calendar.", nil, true},
		{brief, "Did you send a document to a", nil, true},
		{cb[:1], "Hazing, can you uh", nil, true},
		{cb[:1], "Hey Jean, can you look up the weather in Springfield right now?", nil, true},
		{cb[:1], "Hey Jane, can you tell me that you can't be aware of the money?", nil, true},
		{brief, "Yeah. It's not room, bro.", nil, false},
		{brief, "Yeah. The number of round images is normal enough.", nil, false},
		{cb, "I'm grabbing it.", side[:1], false},
		{cb, "Door. you have this?", nil, false},
		{cb, "You had to make him say that.", nil, false},
		{cb, "You held up, man.", nil, false},
		{cb, "Oh no. Ah yeah yeah yeah yeah.", side[:3], false},
		{cb, "went off. I something I had to say recording.", side[:2], false},
		{cb, "Yeah.", nil, false},
		{cb[:1], "Uh", nil, false},
	}
	for _, tc := range cases {
		b := &voiceBrain{screen: rt.decide, log: zap.NewNop(), names: []string{"KARMAX", "Jean"}, respondAbove: 0.45, doneAbove: 0.25, stopAbove: 0.65}
		b.talk = tc.talk
		state := map[string]any{"heard": tc.heard, "assistant_speaking": false, "conversation": tc.talk, "group_call": false}
		if tc.side != nil {
			state["recent_side_talk"] = tc.side
		}
		d, err := rt.decide(context.Background(), state, screenQuestions(false, false, b.names))
		if err != nil {
			t.Fatal(err)
		}
		mark := "ok"
		if (d.Noul("respond") >= b.respondAbove) != tc.want {
			mark = "MISS"
		}
		t.Logf("%-4s want=%-5v respond=%.2f %q", mark, tc.want, d.Noul("respond"), tc.heard)
	}
}
