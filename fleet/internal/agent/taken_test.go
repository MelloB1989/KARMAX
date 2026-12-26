package agent

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestTakenSeesAClientAndADraft(t *testing.T) {
	t.Parallel()
	box := func(s string) string {
		return "● ok\n\x1b[2m──────────\x1b[0m\n" + s + "\n\x1b[2m──────────\x1b[0m\n  agent-03 · Opus 5.6\n"
	}
	const empty = "\x1b[38;5;248m❯\u00a0\x1b[7m\x1b[39m \x1b[0m"
	for _, c := range []struct{ name, clients, screen, want string }{
		{"empty", "", box(empty), ""},
		{"a view that only reads", "1 99990\n", box(empty), ""},
		{"a person", "1 99990\n0 99990\n", box(empty), "attached"},
		{"a person who last typed 29 minutes ago", "0 98260\n", box(empty), "attached"},
		{"a terminal left open", "0 98200\n", box(empty), ""},
		{"a terminal left open over a draft", "0 98200\n", box("❯\u00a0hold on"), "draft"},
		{"a draft", "", box("❯\u00a0hold on, first\x1b[7m \x1b[0m"), "draft"},
		{"a draft on its second line", "", box("❯\u00a0\n  and this\x1b[7m \x1b[0m"), "draft"},
		{"a coloured draft", "", box("❯\u00a0\x1b[38;5;2mfix\x1b[39m it"), "draft"},
		{"a suggestion", "", box("❯\u00a0\x1b[7mT\x1b[0;2mry \"fix the tests\"\x1b[0m"), ""},
		{"our own command, its Enter not taken", "", box("❯\u00a0/model opus\x1b[7m \x1b[0m"), ""},
		{"no input box", "", "starting", ""},
	} {
		r := &fakeRunner{answer: func(argv []string) (string, error) {
			return "==clients==\n100000\n" + c.clients + "==draft==\n" + c.screen, nil
		}}
		got, err := newAgent(r).Taken(context.Background())
		if err != nil || (got == "") != (c.want == "") || !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func TestTheSnapshotSaysWhetherAPersonIsAttached(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]bool{"": false, "1 99990\n": false, "1 99990\n0 99990\n": true, "0 90000\n": false} {
		o, err := parseSnapshot("agent-03", []byte("==clients==\n100000\n"+in+"==draft==\n──────\n❯\u00a0wait\n──────\n==screen==\nx\n"), time.Unix(0, 0))
		if err != nil || o.Attached != want || !o.Draft || strings.Contains(o.Taken, "attached") != want || o.Taken == "" {
			t.Errorf("clients %q: attached %v, draft %v, taken %q, %v", in, o.Attached, o.Draft, o.Taken, err)
		}
	}
	if !strings.Contains(snapshotScript, "echo ==clients==\ndate +%s\ntmux list-clients") {
		t.Error("the snapshot does not ask tmux for clients")
	}
}
