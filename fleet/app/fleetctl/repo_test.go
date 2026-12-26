package fleetctl

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestOnlyTheOperatorAtATerminalTrustsARepo(t *testing.T) {
	for _, c := range []struct {
		session string
		tty     bool
		typed   string
		ok      bool
	}{
		{"operator", true, "app\n", true},
		{"operator", true, "ap\n", false},
		{"operator", true, "", false},
		{"operator", false, "app\n", false},
		{"lead-p1", true, "app\n", false},
		{"cc-1a2b3c4d", true, "app\n", false},
		{"agent-03", true, "app\n", false},
	} {
		err := mayTrust(c.session, c.tty)
		if err == nil {
			err = confirmTrust("app", fleetapi.RepoConfig{}, strings.NewReader(c.typed), io.Discard)
		}
		if (err == nil) != c.ok {
			t.Errorf("%+v: %v", c, err)
		}
	}
}

func TestTheTrustPromptShowsEveryKey(t *testing.T) {
	keys := []string{"config: user.name=a\x1b[2Kb\rc", "config: url.<sha256:ab12>.insteadof=sha256:cd34", "config: remote.origin.url=sha256:ef56"}
	var out bytes.Buffer
	if err := confirmTrust("app", fleetapi.RepoConfig{Keys: keys}, strings.NewReader("app\n"), &out); err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(out.String(), "\x1b\r") || !strings.Contains(out.String(), `a\x{1b}[2Kb\x{d}c`) {
		t.Errorf("a control character reached the terminal:\n%q", out.String())
	}
	for _, k := range keys[1:] {
		if !strings.Contains(out.String(), "  "+k+"\n") {
			t.Errorf("prompt lacks %q:\n%s", k, out.String())
		}
	}
}
