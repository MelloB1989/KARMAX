//go:build live

package runtime

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/voice"
	"go.uber.org/zap"
)

// Calibration samples for call screening against the real Jev, from real calls; prints the numbers.
func TestLiveVoiceScreen(t *testing.T) {
	if os.Getenv("TYPESAFE_API_KEY") == "" {
		t.Skip("no TYPESAFE_API_KEY")
	}
	e, err := reflex.New(reflex.Config{Enabled: true}, zap.NewNop())
	if err != nil || e == nil {
		t.Fatalf("reflex: %v", err)
	}
	rt := &KarmaxRuntime{reflex: e}
	talk := []string{
		"assistant: Hey, it's KARMAX. What do you need?",
		"caller: Hey Jean, can you tell me my today's briefing?",
		"assistant: Nothing's underway for you today. Want me to look up anything specific, like emails, calendar, or past notes?",
	}
	cases := []struct {
		heard    string
		speaking bool
		want     string
		newest   string
	}{
		{"Yeah. It's not room, bro.", false, "ignore", ""},
		{"Yeah. The number of round images is normal enough.", false, "ignore", ""},
		{"Can you give me the brief on the ORG pipeline and the ORG stories?", false, "respond", ""},
		{"Yeah, check my calendar.", false, "respond", ""},
		{"Did you send a document to a", false, "hold", ""},
		{"Mm-hmm.", true, "carry on", ""},
		{"You know.", true, "carry on", ""},
		{"Okay. Just know that", true, "carry on", ""},
		{"Wait.", true, "stop", ""},
		{"Hey Jean, what happened to my chief?", true, "stop", ""},
		{"bro pass me the charger", true, "carry on", ""},
		{"Did you send the document for review to Bram?", true, "stop", ""},
		{"Bro, did you have a moment?", true, "carry on", ""},
		{"Bro, did you eat? Pass me the charge.", true, "carry on", ""},
		{"Hello?", true, "stop", ""},
		{"Okay, okay, okay.", true, "carry on", ""},
		{"Okay, okay, okay. Hang up, hang up. Hello.", true, "stop", "Hang up, hang up. Hello."},
		{"Mm-hmm. Yeah. Okay, enough, I got it.", true, "stop", "Okay, enough, I got it."},
		{"Okay. Okay. Mm-hmm. Yeah, okay.", true, "carry on", "Yeah, okay."},
		{"Yeah. Right. Pass me that plate, no, the other one.", true, "carry on", "Pass me that plate, no, the other one."},
	}
	amends := []struct{ before, heard, want string }{
		{"how to make a really good cup of filter?", "how to make a really good cup of filter coffee?", "no"},
		{"Can you give me the brief on the ORG pipeline and the ORG?", "Can you give me the brief on the ORG pipeline and the ORG stories?", "yes"},
		{"Uh yeah, hang up, thanks for.", "Uh yeah, hang up, thanks for waking me up.", "no"},
		{"Call Asha", "Call Asha at five", "yes"},
		{"Uh hey Zen, good morning.", "Uh hey Zen, good morning. morning.", "no"},
	}
	for _, tc := range amends {
		b := &voiceBrain{screen: rt.decide, log: zap.NewNop(), names: []string{"KARMAX", "Jean"}, respondAbove: 0.45, doneAbove: 0.25, stopAbove: 0.6, amendAbove: 0.5}
		b.talk = talk
		start := time.Now()
		v := b.Screen(context.Background(), voice.Heard{Text: tc.heard, Before: tc.before})
		t.Logf("amend %-70q want=%-3s -> amends=%v respond=%v (%v)", tc.heard, tc.want, v.Amends, v.Respond, time.Since(start).Round(time.Millisecond))
	}
	for _, tc := range cases {
		b := &voiceBrain{screen: rt.decide, log: zap.NewNop(), names: []string{"KARMAX", "Jean"}, respondAbove: 0.45, doneAbove: 0.25, stopAbove: 0.6, amendAbove: 0.5}
		b.talk = talk
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		start := time.Now()
		state := map[string]any{"heard": tc.heard, "assistant_speaking": tc.speaking, "conversation": talk, "group_call": false}
		if tc.newest != "" {
			state["newest_words"] = tc.newest
		}
		d, err := b.screen(ctx, state, screenQuestions(tc.speaking, tc.newest != "", b.names))
		cancel()
		if err != nil {
			t.Errorf("%q: %v", tc.heard, err)
			continue
		}
		v := b.Screen(context.Background(), voice.Heard{Text: tc.heard, Speaking: tc.speaking, Newest: tc.newest})
		t.Logf("%-55q want=%-8s respond=%.2f done=%.2f stop=%.2f -> respond=%v done=%v stop=%v (%v)",
			tc.heard, tc.want, d.Noul("respond"), d.Noul("done"), d.Noul("stop"), v.Respond, v.Done, v.Stop,
			time.Since(start).Round(time.Millisecond))
	}
}
