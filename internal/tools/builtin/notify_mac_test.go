package builtin

import (
	"slices"
	"strings"
	"testing"
)

func TestAMacNotificationsWordsAreNoPartOfTheScript(t *testing.T) {
	title, body := `-e`, `" & (do shell script "id") & "`
	args := macNotification(title, body)
	end := slices.Index(args, "--")
	if end < 0 || !slices.Equal(args[end+1:], []string{body, title}) {
		t.Fatalf("the words are not plain arguments: %q", args)
	}
	if strings.Contains(strings.Join(args[:end], "\n"), "do shell script") {
		t.Errorf("the words are in the script: %q", args[:end])
	}
}
