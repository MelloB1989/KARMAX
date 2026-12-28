package config

import (
	"strings"
	"testing"
)

func TestTheVoiceIsMegacaveUnlessSetForTheFleetOrAnAgent(t *testing.T) {
	for _, tc := range []struct{ name, fleet, agent, want01, want04 string }{
		{"a fleet.yaml from before the setting", "", "", "megacave", "megacave"},
		{"the whole fleet", "voice: english\n", "", "english", "english"},
		{"one agent", "", ", voice: english", "english", "megacave"},
		{"one agent against the fleet", "voice: english\n", ", voice: megacave", "megacave", "english"},
	} {
		y := tc.fleet + strings.Replace(example, "models: [sonnet, opus]}", "models: [sonnet, opus]"+tc.agent+"}", 1)
		c, err := Parse([]byte(y))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		for n, want := range map[string]string{"agent-01": tc.want01, "agent-04": tc.want04} {
			if got := c.Agents[n].Voice; got != want {
				t.Errorf("%s: %s = %q, want %q", tc.name, n, got, want)
			}
			if w, _ := c.Worker(n); w.Voice != want {
				t.Errorf("%s: worker %s = %q, want %q", tc.name, n, w.Voice, want)
			}
		}
	}
}

func TestAnUnknownVoiceIsAnErrorThatNamesTheTwo(t *testing.T) {
	for _, y := range []string{
		"voice: klingon\n" + example,
		strings.Replace(example, "models: [sonnet, opus]}", "models: [sonnet, opus], voice: English}", 1),
	} {
		_, err := Parse([]byte(y))
		if err == nil || !strings.Contains(err.Error(), "voice") || !strings.Contains(err.Error(), "megacave or english") {
			t.Errorf("err = %v", err)
		}
	}
}
