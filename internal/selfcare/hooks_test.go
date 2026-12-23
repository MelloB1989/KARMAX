package selfcare

import (
	"os"
	"strings"
	"testing"
)

// The lines that switch all this on are in files KARMAX may change. This test
// is in one it may not, so a ship that drops a line fails its tests.
func TestTheHooksAreInPlace(t *testing.T) {
	for file, lines := range map[string][]string{
		"internal/runtime/runtime.go":       {"rt.startSelfcare(ctx)"},
		"internal/runtime/loophost.go":      {"rt.selfcare.recipesApplied(loaded)"},
		"internal/runtime/looprun.go":       {"if rt.bus.Held() {"},
		"internal/runtime/providedtools.go": {"lent = append(lent, rt.selfcareTools(evt)...)"},
		"internal/runtime/harnesshost.go":   {`return selfcare.AppendPrompt("")`, "return selfcare.AppendPrompt(agentPromptPreamble"},
		"internal/api/device.go":            {"full := s.auth(s.notASession(next))"},
		"cmd/karmax/runtime_cmd.go":         {"log = selfcare.Tap(logtally.Attach(log))"},
		"cmd/karmax/root.go":                {"probeCmd(),", "selfcareCmd(),"},
	} {
		b, err := os.ReadFile("../../" + file)
		if err != nil {
			t.Error(err)
			continue
		}
		code := map[string]bool{}
		for _, l := range strings.Split(string(b), "\n") {
			l, _, _ = strings.Cut(l, " //")
			code[strings.TrimSpace(l)] = true
		}
		for _, want := range lines {
			found := false
			for l := range code {
				found = found || strings.HasPrefix(l, want)
			}
			if !found {
				t.Errorf("%s no longer has %q", file, want)
			}
		}
	}
}
