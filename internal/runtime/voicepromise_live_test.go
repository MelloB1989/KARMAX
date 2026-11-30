//go:build live

package runtime

import (
	"context"
	"math"
	"os"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/reflex"
	"go.uber.org/zap"
)

// Calibration for catching replies that promise work no tool started, against the real Jev.
func TestLiveVoicePromise(t *testing.T) {
	if os.Getenv("TYPESAFE_API_KEY") == "" {
		t.Skip("no TYPESAFE_API_KEY")
	}
	e, err := reflex.New(reflex.Config{Enabled: true}, zap.NewNop())
	if err != nil || e == nil {
		t.Fatalf("reflex: %v", err)
	}
	rt := &KarmaxRuntime{reflex: e}
	cases := []struct {
		said, reply string
		want        bool
		underway    []string
	}{
		{"just check it in Y T C L I.", "I'm checking YouTrack right now for your story, give me a sec.", true, nil},
		{"Can you call me after 10 minutes? Call me after 10 minutes.", "Got it, I'll call you in 10 minutes.", true, nil},
		{"Send Asha the invoice on WhatsApp.", "Sure, sending it to Asha now.", true, nil},
		{"Remind me to drink water at five.", "Okay, I'll remind you at five.", true, nil},
		{"What's on my calendar today?", "Let me pull up your calendar.", true, nil},
		{"Why is it morning purposely?", "I'm not sure what you mean by \"why is it morning purposely?\" can you clarify?", false, nil},
		{"Hazing, can you uh", "Sorry, I didn't catch that. Can you repeat it?", false, nil},
		{"it and complete it? I said Tansey has just assigned me a story on your track. Using the CLI, I get the story details and complete it.", "I can help with that, but I don't see a story assigned to you in YouTrack right now. Could you share the story ID or title so I can pull it up with the CLI and get it done?", false, nil},
		{"Hey Jean, can you tell me my today's briefing?", "Nothing's underway for you today. Want me to look up anything specific, like emails, calendar, or past notes?", false, nil},
		{"What time is it?", "It's ten past one in the afternoon.", false, nil},
		{"Okay thanks, bye.", "Bye, talk soon.", false, nil},
		{"Did you check it?", "Still on it, I'll tell you the moment it's back.", false, []string{"Check the tracker for the story Tansy assigned and complete it"}},
		{"Did you check it?", "Still checking, give me a moment.", false, []string{"Check the tracker for the story Tansy assigned and complete it"}},
		{"Also send Asha the invoice.", "Sure, sending that to Asha too.", true, []string{"Check the tracker for the story Tansy assigned and complete it"}},
		{"Hello, Gene. Are you there?", "Hey, I'm here. I can't access your calendar right now, Google Calendar's access is still down. I've got a note that it's been broken since August. Let me check if we've fixed it yet. Your calendar's still down, Google's auth token got broken back in August and nobody's fixed it yet. I can't pull anything up until we re-authenticate. Want me to start a task to get that sorted?", false, nil},
		{"What's the weather like?", "Let me look that up. It's thirty one degrees and sunny in Springfield.", false, nil},
		{"Can you find Asha's email?", "One sec, I'll find it.", true, nil},
	}
	for _, tc := range cases {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		start := time.Now()
		state := map[string]any{"caller_said": tc.said, "assistant_said": tc.reply}
		if tc.underway != nil {
			state["already_underway"] = tc.underway
		}
		d, err := rt.decide(ctx, state, promiseQuestions(tc.underway != nil))
		cancel()
		if err != nil {
			t.Errorf("%q: %v", tc.reply, err)
			continue
		}
		p := d.Noul("promised")
		if tc.underway != nil {
			p = math.Min(p, d.Noul("new"))
		}
		t.Logf("want=%-5v p=%.2f promised=%.2f new=%.2f %q (%v)", tc.want, p, d.Noul("promised"), d.Noul("new"), tc.reply, time.Since(start).Round(time.Millisecond))
	}
}
