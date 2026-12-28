package fleetapi

import "testing"

func TestALeadsNameAlwaysFits(t *testing.T) {
	if n := len(LeadPrefix) + MaxProjectID; n > MaxSessionName {
		t.Fatalf("%s and a project id of %d letters are %d, over a session name's %d", LeadPrefix, MaxProjectID, n, MaxSessionName)
	}
}
