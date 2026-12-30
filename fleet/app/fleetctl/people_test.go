package fleetctl

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPeopleCommand(t *testing.T) {
	const reply = `{"people":[{"login":"bela@example.com","groups":["staff"],"token":"needed","chats_open":0,"missing":["visit","client","token"],
		"card":{"login":"bela@example.com","card":"github","reason":"wrong_account","at":"2026-12-30T08:00:00Z"}},
		{"login":"asha@example.com","groups":["developers","staff"],"client":"tool/1.4.0","last_file":"tool/install.sh","last_fetch":"2026-12-30T09:12:00Z","token":"ok","last_seen":"2026-12-30T11:40:00Z","chats_open":2,"missing":[]}],
		"totals":{"people":2,"set_up":1,"no_visit":1,"no_client":1,"no_token":1}}`
	f := &fakeFleetd{reply: map[string]string{"/v1/people/setup": reply}}
	out, err := fleetctl(t, f, "people")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if err != nil || len(lines) != 4 || !strings.HasPrefix(lines[1], "bela@example.com  visit, client, token  -") || !strings.Contains(lines[1], "never") ||
		!strings.Contains(lines[1], "  github: wrong_account 2026-12-30 ") || strings.Fields(lines[2])[4] != "-" ||
		!strings.Contains(lines[2], "tool/1.4.0") || !strings.Contains(lines[2], "tool/install.sh") || !strings.HasSuffix(lines[2], "developers, staff") ||
		lines[3] != "2 people: 1 set up, 1 with something missing (1 never came, 1 without a client version, 1 without a good token)" {
		t.Errorf("%s %v", out, err)
	}
	out, err = fleetctl(t, f, "people", "--json")
	if err != nil || !json.Valid([]byte(out)) || !strings.Contains(out, `"no_token":1`) {
		t.Errorf("%s %v", out, err)
	}
	f.reply["/v1/people/setup"] = `{"people":[],"totals":{}}`
	if out, err = fleetctl(t, f, "people"); err != nil || !strings.Contains(out, "Nobody is in a group") {
		t.Errorf("%s %v", out, err)
	}
}
