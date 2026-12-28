package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func TestOnlyAPersonAtATerminalSaysTheyHaveRead(t *testing.T) {
	for name, x := range map[string]struct {
		terminal bool
		said     string
		ok       bool
	}{
		"a script":       {false, "acme\n", false},
		"another answer": {true, "yes\n", false},
		"nothing":        {true, "", false},
		"the boundary":   {true, "acme\n", true},
	} {
		c, out := &cobra.Command{}, &bytes.Buffer{}
		c.SetIn(strings.NewReader(x.said))
		c.SetOut(out)
		if err := readByPerson(c, x.terminal, 3, "acme"); (err == nil) != x.ok {
			t.Errorf("%s: %v", name, err)
		}
		if x.terminal && (!strings.Contains(out.String(), "may come from a direct chat") || !strings.Contains(out.String(), "judge each line by what it says")) {
			t.Errorf("%s: it warns of nothing: %s", name, out)
		}
	}
}
