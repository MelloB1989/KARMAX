package config

import (
	"strings"
	"testing"
	"time"
)

func TestSecretsPolicyDefaults(t *testing.T) {
	var p SecretsPolicy
	p.Defaults()
	if !p.BuildKeyForAgents() || p.BurstReads != 20 || p.BurstWindow != 10*time.Minute || p.QuietHours != "" {
		t.Fatalf("defaults = %+v", p)
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	off := false
	p = SecretsPolicy{AgentBuildKey: &off}
	p.Defaults()
	if p.BuildKeyForAgents() {
		t.Fatal("agent_build_key: false still renders the key")
	}
}

func TestSecretsPolicyValidate(t *testing.T) {
	cases := []struct {
		p    SecretsPolicy
		want string
	}{
		{SecretsPolicy{QuietHours: "22:00-07:00", TZ: "UTC"}, ""},
		{SecretsPolicy{QuietHours: "01:00-05:30"}, ""},
		{SecretsPolicy{QuietHours: "22-07"}, "quiet_hours"},
		{SecretsPolicy{QuietHours: "22:00-22:00"}, "quiet_hours"},
		{SecretsPolicy{QuietHours: "25:00-07:00"}, "quiet_hours"},
		{SecretsPolicy{TZ: "Nowhere/Atlantis"}, "tz"},
		{SecretsPolicy{BurstWindow: time.Second}, "burst_window"},
	}
	for _, c := range cases {
		c.p.Defaults()
		err := c.p.Validate()
		if (c.want == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%+v: %v, want %q", c.p, err, c.want)
		}
	}
}

func TestQuietSpellIsTheNightARead(t *testing.T) {
	p := SecretsPolicy{QuietHours: "22:00-07:00", TZ: "UTC"}
	at := func(d, h, m int) time.Time { return time.Date(2026, 10, d, h, m, 0, 0, time.UTC) }
	cases := []struct {
		at    time.Time
		spell time.Time
		in    bool
	}{
		{at(8, 21, 59), time.Time{}, false},
		{at(8, 22, 0), at(8, 22, 0), true},
		{at(9, 3, 0), at(8, 22, 0), true},
		{at(9, 7, 0), time.Time{}, false},
	}
	for _, c := range cases {
		if s, in := p.QuietSpell(c.at); in != c.in || !s.Equal(c.spell) {
			t.Errorf("%s: %s %v", c.at, s, in)
		}
	}
	day := SecretsPolicy{QuietHours: "01:00-05:00", TZ: "UTC"}
	if s, in := day.QuietSpell(at(8, 4, 0)); !in || !s.Equal(at(8, 1, 0)) {
		t.Errorf("a spell within a day: %s %v", s, in)
	}
}

func TestFleetYAMLsSecretsTakeEffect(t *testing.T) {
	c, err := Parse([]byte(awsBase))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Secrets.BuildKeyForAgents() || c.Secrets.BurstReads != 20 || c.Secrets.BurstWindow != 10*time.Minute {
		t.Fatalf("no secrets block: %+v", c.Secrets)
	}
	c, err = Parse([]byte(awsBase + "secrets: {agent_build_key: false, burst_reads: 5, burst_window: 2m, quiet_hours: \"22:00-06:00\", tz: UTC}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if p := c.Secrets; p.BuildKeyForAgents() || p.BurstReads != 5 || p.BurstWindow != 2*time.Minute || p.QuietHours != "22:00-06:00" || p.TZ != "UTC" {
		t.Fatalf("secrets = %+v", p)
	}
	for _, bad := range []string{
		"secrets: {quiet_hours: soon}\n",
		"secrets: {burst_window: 10s}\n",
		"secrets: {tz: Nowhere/Atlantis}\n",
	} {
		if _, err := Parse([]byte(awsBase + bad)); err == nil || !strings.Contains(err.Error(), "secrets:") {
			t.Errorf("%q: %v", bad, err)
		}
	}
}
