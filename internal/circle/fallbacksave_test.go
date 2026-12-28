package circle

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
)

// A save goes to the raw server only when KARMAX surely has it not; a read that
// KARMAX refuses for what it asked stays refused.
func TestWhenTheRawServerSaves(t *testing.T) {
	const save = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"save_memory","arguments":{"fact":"x"}}}`
	const recall = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"recall_memory","arguments":{"query":"x"}}}`
	for _, c := range []struct {
		name, call, text string
		err              error
		raw              bool
		says             string
	}{
		{"not reached", save, "", NotTaken{errors.New("away")}, true, "raw"},
		{"no answer", save, "", errors.New("away"), false, "may or may not have been saved"},
		{"it failed", save, ServiceFailed + ": x", nil, false, ServiceFailed},
		{"a wrong question", recall, "since is no date", nil, false, "since is no date"},
		{"a read that failed", recall, ServiceFailed + ": x", nil, true, "raw"},
	} {
		raw, asked := raw06(t)
		var out bytes.Buffer
		err := ServeMemory(t.Context(), strings.NewReader(c.call+"\n"), &out, func(context.Context, string, map[string]any) (string, bool, error) {
			return c.text, true, c.err
		}, &raw)
		if err != nil || (asked() != "") != c.raw || !strings.Contains(out.String(), c.says) {
			t.Errorf("%s: raw asked %q, answers %s (%v)", c.name, asked(), out.String(), err)
		}
	}
	t.Setenv("MADE_UP_WORD", "set")
	if got := expand("${MADE_UP_WORD:-x} ${MADE_UP_NONE:-a b} ${MADE_UP_NONE}."); got != "set a b ." {
		t.Errorf("expanded to %q", got)
	}
}
