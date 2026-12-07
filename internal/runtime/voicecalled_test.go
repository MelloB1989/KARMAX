package runtime

import (
	"context"
	"errors"
	"testing"

	"github.com/MelloB1989/karmax/internal/voice"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

func calledBrain(score float64, err error) (*voiceBrain, *loopkit.Questions) {
	b := newTestBrain(&fakeSession{}, nil)
	b.voiceName, b.stopOnName, b.calledAbove = "Juno", true, 0.5
	b.respondAbove, b.doneAbove, b.stopAbove = 0.5, 0.25, 0.6
	asked := &loopkit.Questions{}
	b.screen = func(_ context.Context, _ any, qs loopkit.Questions) (*loopkit.Decision, error) {
		*asked = qs
		if err != nil {
			return nil, err
		}
		return &loopkit.Decision{Answers: map[string]loopkit.Answer{
			"called": {Noul: score}, "stop": {Noul: 0.99}, "respond": {Noul: 0.99}, "done": {Noul: 0.99}}}, nil
	}
	return b, asked
}

func TestOnlyTheNameStopsASteadyReply(t *testing.T) {
	b, asked := calledBrain(0.1, nil)
	if !b.Steady() {
		t.Fatal("a call set to stop on the name must say it is steady")
	}
	v := b.Screen(context.Background(), voice.Heard{Text: "stop, hang up", Speaking: true})
	if v.Stop || v.Respond {
		t.Errorf("words without the name stopped the reply or became a turn: %+v", v)
	}
	if _, ok := (*asked)["called"]; !ok || len(*asked) != 1 {
		t.Errorf("only whether the name was called is asked over a reply, got %d questions", len(*asked))
	}
	b, _ = calledBrain(0.9, nil)
	if v := b.Screen(context.Background(), voice.Heard{Text: "Juno, stop", Speaking: true}); !v.Stop || !v.Respond {
		t.Errorf("the name did not stop the reply: %+v", v)
	}
	// With the assistant quiet, a turn is judged as on any call.
	b, asked = calledBrain(0.0, nil)
	if v := b.Screen(context.Background(), voice.Heard{Text: "what's on today"}); !v.Respond {
		t.Errorf("a turn said to a quiet assistant was not taken: %+v", v)
	}
	if _, ok := (*asked)["called"]; ok {
		t.Error("the name question was asked of a quiet assistant")
	}
}

func TestTheNameIsMatchedByItsWordsWhenTheJudgeIsDown(t *testing.T) {
	b, _ := calledBrain(0, errors.New("judge down"))
	if v := b.Screen(context.Background(), voice.Heard{Text: "okay okay. JUNO, wait", Speaking: true}); !v.Stop {
		t.Errorf("the name plainly said did not stop the reply: %+v", v)
	}
	if v := b.Screen(context.Background(), voice.Heard{Text: "stop, hello, junot is here", Speaking: true}); v.Stop {
		t.Errorf("words without the name stopped the reply with the judge down: %+v", v)
	}
}

func TestACallIsSteadyOnlyWithANameToCall(t *testing.T) {
	b, _ := calledBrain(0.9, nil)
	b.voiceName = ""
	if b.Steady() {
		t.Error("steady with no name: nothing could ever stop the reply")
	}
	b, _ = calledBrain(0.9, nil)
	b.stopOnName = false
	if v := b.Screen(context.Background(), voice.Heard{Text: "wait", Speaking: true}); !v.Stop || b.Steady() {
		t.Errorf("a call not set to stop on the name must judge an interruption as before: %+v", v)
	}
}
