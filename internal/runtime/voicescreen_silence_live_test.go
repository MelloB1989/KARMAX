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

// Calibration against the real Jev for a call the assistant placed into a
// room with other people talking: what is said to it after it has gone quiet
// is answered, and the room's talk still is not. Prints the numbers with and
// without the silence, so the effect of telling the judge is visible.
func TestLiveVoiceScreenAfterSilence(t *testing.T) {
	if os.Getenv("TYPESAFE_API_KEY") == "" {
		t.Skip("no TYPESAFE_API_KEY")
	}
	e, err := reflex.New(reflex.Config{Enabled: true}, zap.NewNop())
	if err != nil || e == nil {
		t.Fatalf("reflex: %v", err)
	}
	rt := &KarmaxRuntime{reflex: e}
	talk := []string{
		"assistant: Hi Asha, it's the assistant. The work is in, everything is committed and pushed.",
		"assistant: How does this call sound to you, and am I hearing you clearly?",
		"caller: what No.",
		"assistant: Was that an answer to whether I'm hearing you clearly? If you can, tell me yes or no.",
	}
	cases := []struct {
		heard string
		quiet int // seconds since the assistant last spoke
		want  string
	}{
		{"Hello.", 22, "respond"},
		{"Hello?", 15, "respond"},
		{"Hello.", 9, "respond"},
		{"It's not speaking.", 26, "respond"},
		{"Are you there?", 12, "respond"},
		{"Oh yeah.", 6, "ignore"},
		{"Got it.", 3, "ignore"},
		{"Mm-hmm.", 2, "ignore"},
		{"Thank you, Tansy.", 18, "ignore"},
		{"I think they crossed one.", 25, "ignore"},
		{"Maybe we may, uh, next time.", 30, "ignore"},
		{"Bro, pass me the charger.", 20, "ignore"},
	}
	// The same moment as it stood on the call this comes from: the line had
	// been garbled for half a minute, the assistant had twice said it could
	// not hear, and three things had just been heard and passed over.
	rough := []string{
		"assistant: It's three fifty nine in the afternoon, Asha. How does this call sound to you, and am I hearing you clearly?",
		"caller: Yeah, She's What time I got? Car Mexican Mexican.",
		"assistant: Sorry Asha, I didn't catch that last part clearly. Could you say the rest again for me?",
		"caller: Yeah, She's What time I got? Car Mexican Mexican. Yeah,",
		"assistant: Sorry, Asha, the line is breaking up and I still only caught the time. Can you tell me once more, is the sound clear on your end?",
	}
	side := []string{"okay self.", "Because What's up calling is Based", "Got it."}
	for _, quiet := range []int{12, 35} {
		b := &voiceBrain{screen: rt.decide, log: zap.NewNop(), names: []string{"KARMAX", "Jean"}, direction: "outgoing",
			respondAbove: 0.45, doneAbove: 0.25, stopAbove: 0.65, amendAbove: 0.5}
		b.talk = rough
		now := time.Now()
		b.lastSpoke = now.Add(-time.Duration(quiet) * time.Second)
		h := voice.Heard{Text: "Hello.", Overheard: side}
		with := b.screenState(h, now)
		b.lastSpoke, b.direction = time.Time{}, ""
		without := b.screenState(h, now)
		for name, st := range map[string]map[string]any{"told": with, "not told": without} {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			d, err := b.screen(ctx, st, screenQuestions(false, false, b.names))
			cancel()
			if err != nil {
				t.Errorf("rough line: %v", err)
				continue
			}
			t.Logf("rough line, \"Hello.\" after %2ds quiet, %-8s: respond %.2f (bar %.2f)", quiet, name, d.Noul("respond"), b.respondAbove)
		}
	}

	// And as the brain now sees that moment: the two apologies were cut off
	// before they played, so they are marked unheard and the assistant has
	// been quiet since the opening.
	truthful := &voiceBrain{screen: rt.decide, log: zap.NewNop(), names: []string{"KARMAX", "Jean"}, direction: "outgoing",
		respondAbove: 0.45, doneAbove: 0.25, stopAbove: 0.65, amendAbove: 0.5}
	truthful.talk = append([]string(nil), rough...)
	truthful.talk[2] = unheardTalk + "Sorry Asha, I didn't catch that last part clearly. Could you say the rest again for me?"
	truthful.talk[4] = unheardTalk + "Sorry, Asha, the line is breaking up and I still only caught the time. Can you tell me once more, is the sound clear on your end?"
	for _, heard := range []string{"Hello.", "Got it.", "okay self."} {
		now := time.Now()
		truthful.lastSpoke = now.Add(-40 * time.Second)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		d, err := truthful.screen(ctx, truthful.screenState(voice.Heard{Text: heard, Overheard: side[:2]}, now), screenQuestions(false, false, truthful.names))
		cancel()
		if err != nil {
			t.Errorf("truthful: %v", err)
			continue
		}
		t.Logf("rough line, unheard replies marked, %-12q after 40s quiet: respond %.2f (bar %.2f)", heard, d.Noul("respond"), truthful.respondAbove)
	}

	right, rightWithout := 0, 0
	for _, tc := range cases {
		b := &voiceBrain{screen: rt.decide, log: zap.NewNop(), names: []string{"KARMAX", "Jean"}, direction: "outgoing",
			respondAbove: 0.45, doneAbove: 0.25, stopAbove: 0.65, amendAbove: 0.5}
		b.talk = talk
		now := time.Now()
		b.lastSpoke = now.Add(-time.Duration(tc.quiet) * time.Second)
		with := b.screenState(voice.Heard{Text: tc.heard}, now)
		b.lastSpoke, b.direction = time.Time{}, ""
		without := b.screenState(voice.Heard{Text: tc.heard}, now)
		score := func(state map[string]any) float64 {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			d, err := b.screen(ctx, state, screenQuestions(false, false, b.names))
			if err != nil {
				t.Errorf("%q: %v", tc.heard, err)
				return -1
			}
			return d.Noul("respond")
		}
		w, wo := score(with), score(without)
		ok := (w >= b.respondAbove) == (tc.want == "respond")
		okWithout := (wo >= b.respondAbove) == (tc.want == "respond")
		if ok {
			right++
		}
		if okWithout {
			rightWithout++
		}
		t.Logf("%-32q quiet %2ds want=%-7s respond: told %.2f (%v), not told %.2f (%v)", tc.heard, tc.quiet, tc.want, w, ok, wo, okWithout)
	}
	t.Logf("right: %d of %d told the silence, %d of %d not told", right, len(cases), rightWithout, len(cases))
}
