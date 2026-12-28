package render

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/config"
)

func voiceCfg(t *testing.T, head string) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte(head + fleetYAML))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestTheBriefSpeaksTheAgentsVoice(t *testing.T) {
	old, err := Brief(voiceCfg(t, ""), "agent-01")
	if err != nil {
		t.Fatal(err)
	}
	same, _ := Brief(voiceCfg(t, "voice: megacave\n"), "agent-01")
	if old != same || !strings.Contains(old, "write all of it in megacave") {
		t.Fatal("megacave is not the default brief")
	}
	b, err := Brief(voiceCfg(t, "voice: english\n"), "agent-01")
	if err != nil {
		t.Fatal(err)
	}
	for _, no := range []string{"megacave", "文言", "事畢"} {
		if strings.Contains(b, no) {
			t.Errorf("the english brief says %q", no)
		}
	}
	flat := strings.Join(strings.Fields(b), " ")
	for _, want := range []string{"English in the voice of the caveman skill", "at most two lines", "no recap",
		"This limit wins over the skill's", "never in Chinese", "a second person at the screen",
		"What leaves the session is in full English, not in that voice: `fleetctl tell`, `ask`, `block`, reports and findings",
		"A harness reminder to keep the user updated is answered with `fleetctl tell`, or not at all",
		"No text between routine tool calls", "Never drop not, never or only",
		"report, question and review-findings formats win over caveman's or cavecrew's own"} {
		if !strings.Contains(flat, want) {
			t.Errorf("the english brief lacks %q", want)
		}
	}
	// Nothing but the Voice paragraph differs.
	cut := func(s string) string {
		a, rest, _ := strings.Cut(s, "- **Voice.**")
		_, z, ok := strings.Cut(rest, "- **Reports.**")
		if !ok {
			t.Fatal("no Voice paragraph before Reports")
		}
		return a + z
	}
	if cut(old) != cut(b) {
		t.Error("more than the Voice paragraph changed")
	}
}

func TestComposeTellsTheContainerOnlyAVoiceThatIsNotTheDefault(t *testing.T) {
	for head, want := range map[string]string{"": "", "voice: megacave\n": "", "voice: english\n": "english"} {
		raw, err := Compose(voiceCfg(t, head), "kali", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(t.TempDir(), "compose.yaml")
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		got, set := loadCompose(t, p).Services["agent-01"].Environment["FLEET_VOICE"]
		if got != want || set != (want != "") {
			t.Errorf("%q: FLEET_VOICE = %q, %v", head, got, set)
		}
	}
}

func TestASandboxsBriefHasAVoiceOnlyInEnglish(t *testing.T) {
	c := voiceCfg(t, "")
	a := c.Agents["agent-01"]
	a.Sandbox = true
	c.Agents["agent-01"] = a
	if b, err := Brief(c, "agent-01"); err != nil || strings.Contains(b, "**Voice.**") {
		t.Fatalf("a megacave sandbox's brief changed: %v", err)
	}
	a.Voice = config.VoiceEnglish
	c.Agents["agent-01"] = a
	if b, err := Brief(c, "agent-01"); err != nil || !strings.Contains(strings.Join(strings.Fields(b), " "), "English in the voice of the caveman skill") {
		t.Fatalf("an english sandbox is not told so: %v", err)
	}
}
