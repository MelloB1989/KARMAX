package fleetctl

import (
	"strings"
	"testing"
)

// An agent whose login is dead shows that and since when, not its old quota.
func TestLsAndQuotaShowASignedOutAgent(t *testing.T) {
	row := `{"agent":"agent-01","slot_of":"agent-01","account":"acct-1","state":"standby","five_hour_pct":37,"seven_day_pct":41,"signed_out":"2026-12-28T10:00:00Z"}`
	f := &fakeFleetd{reply: map[string]string{
		"/v1/status": `{"agents":[` + row + `]}`,
		"/v1/quota":  `{"acct-1":{"Account":"acct-1","FiveHour":37,"SevenDay":41,"signed_out":"2026-12-28T10:00:00Z"}}`,
	}}
	for _, cmd := range []string{"ls", "quota"} {
		out, err := fleetctl(t, f, cmd)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "signed out, needs a login (since ") || strings.Contains(out, "37") || strings.Contains(out, "41") {
			t.Errorf("%s:\n%s", cmd, out)
		}
		if cmd == "quota" && !strings.Contains(out, "when its login works again") {
			t.Errorf("quota does not say when the hold lifts:\n%s", out)
		}
	}
}

// One set aside after a start its login refused says so.
func TestLsAndQuotaShowAnAgentSetAside(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{
		"/v1/status": `{"agents":[{"agent":"agent-01","slot_of":"agent-01","account":"acct-1","state":"standby","set_aside":"2026-12-28T10:00:00Z"}]}`,
		"/v1/quota":  `{"acct-1":{"Account":"acct-1","FiveHour":37,"SevenDay":41}}`,
	}}
	for _, cmd := range []string{"ls", "quota"} {
		if out, err := fleetctl(t, f, cmd); err != nil || !strings.Contains(out, "set aside: a task could not start for its login (since ") {
			t.Errorf("%s: %v\n%s", cmd, err, out)
		}
	}
}

// A run with files says when its brief waits for a login, or went on to another agent.
func TestRunAttachSaysWhereTheBriefIs(t *testing.T) {
	for reply, want := range map[string]string{
		`{"ok":true,"agent":"agent-03","why":"queued: agent-03 is signed out"}`:            "T-att → agent-03 (queued: agent-03 is signed out)",
		`{"ok":true,"agent":"agent-02","why":"next in line; agent-03 was passed over: x"}`: "T-att → agent-02 (next in line; agent-03 was passed over: x)",
		`{"ok":true}`: "T-att → agent-03 (free)",
	} {
		s := &serve{out: map[string]string{
			"/v1/run":                   `{"task":"T-att","agent":"agent-03","why":"free"}`,
			"/v1/agents/agent-03/files": `{"ok":true,"bytes":10}`,
			"/v1/tasks/T-att/brief":     reply,
		}}
		out, err := ctl(t, s, "", "run", "--attach", localProj(t), "--task", "T-att", "read it")
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("%s: %q, %v", reply, out, err)
		}
	}
}
