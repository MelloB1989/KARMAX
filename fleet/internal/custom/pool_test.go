package custom

import (
	"slices"
	"strings"
	"testing"
	"time"
)

type namedFleet struct{ fleetOf }

func (f namedFleet) AgentNames() []string { return []string{"agent-01", "agent-07", "agent-08"} }

const pooled = `profiles:
  helpdesk:
    agents: ["*"]
    idle: 2h
    keep: 30d
    lend: [gh-read]
    commands:
      github: {about: Reads, run: [gh, api, --method, GET], secret: {GH_TOKEN: gh-read}, args: "repos/acme/[a-z/]+"}
`

func TestAPoolsSettings(t *testing.T) {
	c, err := Parse("customize.yaml", []byte(pooled))
	if err != nil {
		t.Fatal(err)
	}
	p := c.Profiles["helpdesk"]
	if !p.Keeps() || p.KeepOf() != 30*24*time.Hour || len(c.Warnings()) != 0 {
		t.Errorf("keeps %v for %v, warned %q", p.Keeps(), p.KeepOf(), c.Warnings())
	}
	f := namedFleet{fleetOf{"agent-01": false, "agent-07": true, "agent-08": true}}
	if got := p.AgentsIn(f, f.AgentNames()); !slices.Equal(got, []string{"agent-07", "agent-08"}) {
		t.Errorf("runs on %q", got)
	}
	p.Trusted, p.Agents = true, []string{"agent-0[17]", "agent-07"}
	if got := p.AgentsIn(f, f.AgentNames()); !slices.Equal(got, []string{"agent-01", "agent-07"}) {
		t.Errorf("trusted, it runs on %q", got)
	}
	if err := c.Fits(f); err != nil {
		t.Error(err)
	}
	if err := c.Fits(namedFleet{fleetOf{"agent-01": false}}); err == nil || !strings.Contains(err.Error(), "line 3") {
		t.Errorf("a pattern of no sandbox: %v", err)
	}
	if s := c.Profiles["helpdesk"].Explained(); !strings.Contains(s, "asleep after 2h; ended after 30d") || !strings.Contains(s, "lent gh-read") {
		t.Errorf("explained as %q", s)
	}
	if old := (Profile{Agents: []string{"agent-07"}, Idle: "2h"}); old.Keeps() || old.Explained() != "" {
		t.Error("a profile without the new keys is not as it was")
	}
	for d, want := range map[time.Duration]string{12 * time.Hour: "12h", 90 * time.Minute: "1h30m", 10 * time.Minute: "10m", 90 * 24 * time.Hour: "90d"} {
		if short(d) != want {
			t.Errorf("%v is %q", d, short(d))
		}
	}
}

func TestWhatAPoolRefuses(t *testing.T) {
	for _, x := range [][3]string{
		{"keep: 30d", "keep: 1h", "no shorter than idle"},
		{"keep: 30d", "keep: soon", "keep"},
		{`["*"]`, `["agent-["]`, "no pattern"},
		{"lend: [gh-read]", "lend: [gh-read, other]", "no command uses"},
		{"lend: [gh-read]", "lend: []", "empty"},
		{"    lend: [gh-read]\n", "", "not in lend"},
		{"GH_TOKEN:", "LD_PRELOAD:", "variable"},
		{"[gh, api", "[/work/gh, api", "by its name"},
		{"run: [gh, api, --method, GET]", "run: []", "run"},
		{"[a-z/]+", "[a-z", "args"},
		{"github:", "Git Hub:", "lowercase"},
		{"about: Reads", "shell: true", "shell"},
	} {
		text := strings.Replace(pooled, x[0], x[1], 1)
		if text == pooled {
			t.Fatalf("%q is not there", x[0])
		}
		if _, err := Parse("customize.yaml", []byte(text)); err == nil || !strings.Contains(err.Error(), x[2]) {
			t.Errorf("%s: %v", x[1], err)
		}
	}
	c, err := Parse("customize.yaml", []byte(strings.Replace(pooled, "repos/acme/[a-z/]+", ".*", 1)))
	if err != nil || len(c.Warnings()) != 1 {
		t.Errorf("a wide pattern: %v %q", err, c.Warnings())
	}
}

func TestWhatACommandTakes(t *testing.T) {
	c := Command{Args: "repos/acme/.*"}
	for _, ok := range [][]string{{"repos/acme/web/issues?q=a%20b"}, {"repos/acme/web/compare/v1...v2"}} {
		if err := c.Takes(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range [][]string{nil, {""}, {"x"}, {"xrepos/acme/web"}, {"repos/acme/web", "-X"}, {"repos/acme/a b"}, {"repos/acme/a\nb"}, {"repos/acme/\u00a0x"},
		{"repos/acme/../../user"}, {"repos/acme/%2e%2E/user"}, {"repos/acme/.%2e%2fuser"}, {"repos/acme/web%2f..%2f..%2fuser"}, {"repos/acme/web%5C%2e%2e%5cx"}, {"repos/acme/%252e%252e/x"}, {"repos/acme/..;/x"}, {"repos/acme/" + strings.Repeat("x", maxArg)}} {
		if c.Takes(bad) == nil {
			t.Errorf("%q is taken", bad)
		}
	}
	if (Command{}).Takes([]string{"x"}) == nil || (Command{}).Takes(nil) != nil {
		t.Error("without args it takes none")
	}
	if (Command{Args: "a|b"}).Takes([]string{"axx"}) == nil {
		t.Error("an alternative is not the whole")
	}
}

func TestAWidePatternIsFound(t *testing.T) {
	for p, want := range map[string]bool{".*": true, "[a-z/.:]+": true, "https?://[a-z.]+/.*": true, ".+[a-z]": true, "(https://.+|repos/.+)": true, "[^?]+": true, "[^ ]*[a-z]": true,
		"repos/acme/[^ ]+": false, "repos/acme/web/(issues|pulls)(/[0-9]+)?": false, "https://api.example.com/.*": false} {
		c, err := Parse("customize.yaml", []byte(strings.Replace(pooled, "repos/acme/[a-z/]+", p, 1)))
		if err != nil || (len(c.Warnings()) == 1) != want {
			t.Errorf("%s: %v %q", p, err, c.Warnings())
		}
	}
}
