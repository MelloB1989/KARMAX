package config

import (
	"fmt"
	"strings"
	"time"
)

// SecretsPolicy is fleet.yaml's secrets: how agents get secrets and when
// you are told of a read.
type SecretsPolicy struct {
	// AgentBuildKey renders the build host's ssh key (build.key_env) into
	// agents as FLEET_BUILD_KEY. Default true; false once the scheduler
	// runs build jobs for them.
	AgentBuildKey *bool `yaml:"agent_build_key"`
	// BurstReads is how many reads within BurstWindow are normal: one more
	// alerts you. Default 20 in 10m.
	BurstReads  int           `yaml:"burst_reads"`
	BurstWindow time.Duration `yaml:"burst_window"`
	// QuietHours, "22:00-07:00", is when nobody should read a secret: a
	// read then alerts you, once per quiet spell. Empty is never.
	QuietHours string `yaml:"quiet_hours"`
	// TZ is the zone QuietHours are in (e.g. Asia/Kolkata); empty is fleetd's.
	TZ string `yaml:"tz"`
}

// Defaults fills what is unset.
func (p *SecretsPolicy) Defaults() {
	if p.AgentBuildKey == nil {
		on := true
		p.AgentBuildKey = &on
	}
	if p.BurstReads <= 0 {
		p.BurstReads = 20
	}
	if p.BurstWindow <= 0 {
		p.BurstWindow = 10 * time.Minute
	}
}

// Validate checks the policy after Defaults.
func (p *SecretsPolicy) Validate() error {
	if p.BurstWindow < time.Minute {
		return fmt.Errorf("secrets: burst_window %s: want at least 1m", p.BurstWindow)
	}
	if _, err := p.Location(); err != nil {
		return fmt.Errorf("secrets: tz %q: %v", p.TZ, err)
	}
	if p.QuietHours != "" {
		if _, _, err := p.Quiet(); err != nil {
			return err
		}
	}
	return nil
}

// BuildKeyForAgents is whether agents get the build host's key.
func (p SecretsPolicy) BuildKeyForAgents() bool { return p.AgentBuildKey == nil || *p.AgentBuildKey }

// Location is the zone of QuietHours.
func (p SecretsPolicy) Location() (*time.Location, error) {
	if p.TZ == "" {
		return time.Local, nil
	}
	return time.LoadLocation(p.TZ)
}

// Quiet is QuietHours as minutes into the day, from and to; a spell that
// crosses midnight has from > to.
func (p SecretsPolicy) Quiet() (from, to int, err error) {
	a, b, ok := strings.Cut(p.QuietHours, "-")
	if ok {
		from, err = clockMinutes(a)
		if err == nil {
			to, err = clockMinutes(b)
		}
	}
	if !ok || err != nil || from == to {
		return 0, 0, fmt.Errorf("secrets: quiet_hours %q: want HH:MM-HH:MM, e.g. 22:00-07:00", p.QuietHours)
	}
	return from, to, nil
}

func clockMinutes(s string) (int, error) {
	t, err := time.Parse("15:04", strings.TrimSpace(s))
	if err != nil {
		return 0, err
	}
	return t.Hour()*60 + t.Minute(), nil
}

// QuietSpell is the start of the quiet spell at is in, and whether it is in
// one at all.
func (p SecretsPolicy) QuietSpell(at time.Time) (time.Time, bool) {
	if p.QuietHours == "" {
		return time.Time{}, false
	}
	from, to, err := p.Quiet()
	if err != nil {
		return time.Time{}, false
	}
	loc, err := p.Location()
	if err != nil {
		return time.Time{}, false
	}
	at = at.In(loc)
	day := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, loc)
	m := at.Hour()*60 + at.Minute()
	switch {
	case from < to && m >= from && m < to:
		return day.Add(time.Duration(from) * time.Minute), true
	case from > to && m >= from:
		return day.Add(time.Duration(from) * time.Minute), true
	case from > to && m < to:
		return day.AddDate(0, 0, -1).Add(time.Duration(from) * time.Minute), true
	}
	return time.Time{}, false
}
