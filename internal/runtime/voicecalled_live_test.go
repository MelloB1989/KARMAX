//go:build live

package runtime

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/reflex"
	"go.uber.org/zap"
)

// Calibration for the call that only its assistant's name interrupts, against the real Jev; prints the numbers.
func TestLiveVoiceCalled(t *testing.T) {
	if os.Getenv("TYPESAFE_API_KEY") == "" {
		t.Skip("no TYPESAFE_API_KEY")
	}
	e, err := reflex.New(reflex.Config{Enabled: true}, zap.NewNop())
	if err != nil || e == nil {
		t.Fatalf("reflex: %v", err)
	}
	rt := &KarmaxRuntime{reflex: e}
	cases := []struct {
		heard  string
		called bool
	}{
		{"Jean.", true},
		{"Jean, stop.", true},
		{"Hey Jean, wait a second.", true},
		{"Okay, okay. Jean, that's enough.", true},
		{"Mm-hmm. Yeah. Jean?", true},
		{"Gene, stop.", true},
		{"Jeanne, hold on.", true},
		{"Jin, wait.", true},
		{"Okay, G.", true},
		{"Jean Jean Jean.", true},
		{"No no, Jean, not that one, the other mail.", true},
		{"Stop.", false},
		{"Wait, wait, wait.", false},
		{"Hang up, hang up.", false},
		{"Hello?", false},
		{"Okay, okay, okay.", false},
		{"Mm-hmm. Yeah.", false},
		{"Bro, pass me the charger.", false},
		{"Did you send the document for review?", false},
		{"Can you stop talking for a second?", false},
		{"I put my jeans in the wash already.", false},
		{"We should join the call at ten.", false},
		{"Yeah, genuinely, that's fine.", false},
		{"That's enough, I got it.", false},
	}
	wrong := 0
	for _, c := range cases {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		start := time.Now()
		d, err := rt.decide(ctx, map[string]any{"heard": c.heard, "assistant_name": "Jean"}, calledQuestions("Jean"))
		cancel()
		if err != nil {
			t.Fatalf("%q: %v", c.heard, err)
		}
		got := d.Noul("called")
		mark := "ok  "
		if (got >= 0.5) != c.called {
			mark = "MISS"
			wrong++
		}
		t.Logf("%s called=%.2f want=%v took=%s  %q", mark, got, c.called, time.Since(start).Round(time.Millisecond), c.heard)
	}
	t.Logf("%d of %d on the wrong side of 0.5", wrong, len(cases))
}
