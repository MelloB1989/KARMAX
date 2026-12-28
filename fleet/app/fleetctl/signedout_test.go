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
