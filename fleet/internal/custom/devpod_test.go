package custom

import (
	"strings"
	"testing"
	"time"
)

func TestADevpodProfile(t *testing.T) {
	c, err := load(t, "profiles:\n  dev: {devpod: true}\n")
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Profiles["dev"]; !p.Devpod || !p.Keeps() || p.IdleOf() != 30*time.Minute || p.ToolsOf() != nil {
		t.Errorf("%+v", p)
	}
	c, err = load(t, "profiles:\n  dev: {devpod: true, people: [ada@example.com]}\n")
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Profiles["dev"]; !p.For("Ada@example.com") || p.For("bob@example.org") || p.For("") || !(Profile{}).For("bob@example.org") {
		t.Errorf("people: %+v", p)
	}
	for _, k := range []string{"[]", "[null]", "\n      - # ada@example.com\n     ", `[""]`, `["*"]`, `["ada@example.com, bob@example.org"]`} { // never everybody by mistake
		if _, err := load(t, "profiles:\n  dev:\n    devpod: true\n    people: "+k+"\n"); err == nil || !strings.Contains(err.Error(), "people") {
			t.Errorf("people: %s: %v", k, err)
		}
	}
	for _, k := range []string{"agents: [agent-01]", "repos: [web]", "tools: [Read]"} {
		if _, err := load(t, "profiles:\n  dev: {devpod: true, "+k+"}\n"); err == nil || !strings.Contains(err.Error(), "devpod: true has none") {
			t.Errorf("%s: %v", k, err)
		}
	}
}
