package runtime

import (
	"testing"

	"github.com/MelloB1989/karmax/internal/config"
)

// A loop learns the assistant's and the operator's names from KARMAX, unless its own setting says otherwise.
func TestLoopConfigFallsBackToWhatKarmaxKnows(t *testing.T) {
	t.Setenv("KARMAX_OPERATOR_NAME", "Sam")
	t.Setenv("KARMAX_LOOP_WA_MONITOR_ASSISTANT_NAME", "")
	t.Setenv("KARMAX_LOOP_WA_MONITOR_OPERATOR_NAME", "")
	k := &loopKit{loopName: "wa-monitor", rt: &KarmaxRuntime{cfg: &config.KarmaxConfig{Voice: config.VoiceConfig{Name: "Ava"}}}}

	if got := k.Config("assistant_name"); got != "Ava" {
		t.Errorf("assistant_name = %q, want the voice name", got)
	}
	if got := k.Config("operator_name"); got != "Sam" {
		t.Errorf("operator_name = %q, want the operator's configured name", got)
	}
	t.Setenv("KARMAX_LOOP_WA_MONITOR_ASSISTANT_NAME", "Bea")
	if got := k.Config("assistant_name"); got != "Bea" {
		t.Errorf("assistant_name = %q, want the loop's own setting", got)
	}
	if got := (&loopKit{loopName: "wa-monitor"}).Config("assistant_role"); got != "" {
		t.Errorf("an unknown key outside a runtime = %q, want empty", got)
	}
}
