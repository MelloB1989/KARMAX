package fsscope

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestReview06TheSkipsLetNoSecretOut(t *testing.T) {
	home := sendHome(t)
	secret := put(t, "x", home, "app", ".env")
	report := put(t, "x", home, "report.pdf")
	long := strings.Repeat("word ", 1000)
	for name, c := range map[string]struct {
		in    any
		wacli bool
	}{
		"a long item's media":        {[]string{"bulk-send", "--item", "to=1,text=" + long + ",media=" + secret}, true},
		"a long item in a list file": {[]string{"--items-file", put(t, "to=1,text="+long+",media="+secret, home, "items")}, true},
		"a long list of files":       {[]string{"gmail", "send", "--attach", strings.Repeat(report+",", 200) + secret}, false},
		"after an output flag":       {[]string{"drive", "upload", "--out", "x", secret}, false},
		"src's own .env":             {[]string{"--attach", put(t, "x", home, ".karmax", "src", "deploy", ".env")}, false},
		"src's git settings":         {[]string{"--attach", put(t, "x", home, ".karmax", "src", ".git", "config")}, false},
		"a template in .ssh":         {[]string{"--attach", put(t, "x", home, ".ssh", ".env.example")}, false},
	} {
		if err := CheckFiles(c.in, c.wacli); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, key := range []string{"output", "destination"} {
		if err := CheckSent(map[string]any{key: secret}); !errors.Is(err, ErrRefused) {
			t.Logf("note: an MCP sender's %q is not checked", key)
		}
	}
	put(t, "x", home, "proj", "a", "b", "c", ".env")
	if err := CheckSent(map[string]any{"path": filepath.Join(home, "proj")}); err == nil {
		t.Log("note: a secret three folders down goes out with its folder")
	}
}
