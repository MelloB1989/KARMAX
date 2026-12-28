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

func TestTheUsualListIsOpenedByWhoSaysHowManyTheyRead(t *testing.T) {
	n := func(i int) *int { return &i }
	for name, x := range map[string]struct {
		terminal bool
		given    *int
		said     string
		ok       bool
	}{
		"a script that says nothing":       {false, nil, "3\n", false},
		"a script with the number":         {false, n(3), "", true},
		"a script with another":            {false, n(2), "", false},
		"a script with none":               {false, n(0), "", false},
		"the number typed":                 {true, nil, "3\n", true},
		"another typed":                    {true, nil, "4\n", false},
		"a yes":                            {true, nil, "yes\n", false},
		"nothing typed":                    {true, nil, "", false},
		"another by the flag, typed right": {true, n(4), "3\n", false},
	} {
		c, out := &cobra.Command{}, &bytes.Buffer{}
		c.SetIn(strings.NewReader(x.said))
		c.SetOut(out)
		err := countedByPerson(c, x.terminal, x.given, 3, "acme")
		if (err == nil) != x.ok {
			t.Errorf("%s: %v", name, err)
		}
		if told := out.String(); strings.Contains(told, "3") || err != nil && strings.Contains(err.Error(), "3") {
			t.Errorf("%s: it gives the number away: %s %v", name, told, err)
		}
		if x.terminal && x.given == nil && !strings.Contains(out.String(), "judge each line by what it says") {
			t.Errorf("%s: it warns of nothing: %s", name, out)
		}
	}
}
