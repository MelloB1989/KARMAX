package fleetctl

import (
	"bytes"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/config"
)

func TestRenderAndUpWarnOfTooLittleMemoryForTheSlots(t *testing.T) {
	c, err := config.Parse([]byte("home: /h\nhosts: {runner-1: {exec: [docker]}}\norchestrator: {host: runner-1, native: true}\n" +
		"slots: 4\nagents:\n  agent-01: {host: runner-1, token_env: T1, memory: 4g}\n  agent-02: {host: runner-1, token_env: T2, memory: 6g}\n"))
	if err != nil {
		t.Fatal(err) // a warning, never a refusal
	}
	var b bytes.Buffer
	warnConfig(&b, c)
	if got := b.String(); !strings.Contains(got, `warning: agent "agent-01": memory 4g is under 4 slots × 1.25 GiB`) || strings.Contains(got, "agent-02") {
		t.Errorf("warnings:\n%s", got)
	}
}
