package config

import (
	"fmt"
	"slices"
)

// Devpods are temporary containers for people's chats (docs/DEVPODS.md): off while Host is not set.
type Devpods struct {
	// Host is the machine they run on: an entry of build_hosts with disabled: true, so that no job
	// of an agent ever runs beside them. Its wake starts it for a chat.
	Host string `yaml:"host"`
	// Image is packaging/fleet/Dockerfile.devpod's, as that machine has it; default fleet-devpod:latest.
	Image string `yaml:"image"`
	// Max is how many there are at once; default 12. Another chat waits.
	Max int `yaml:"max"`
	// PerAccount is how many run on one Claude account at once; default 2.
	PerAccount int `yaml:"per_account"`
	// Accounts are the only accounts to use, by the agents' account names; default every agent's.
	Accounts []string `yaml:"accounts"`
	// CPU, MemGB, DiskGB and Processes are the most one devpod has; default 2, 3, 5 and 512 (threads count).
	// CPUShare is what it has at least while the others are busy; default 0.5.
	CPU       float64 `yaml:"cpu"`
	CPUShare  float64 `yaml:"cpu_share"`
	MemGB     float64 `yaml:"mem_gb"`
	DiskGB    int     `yaml:"disk_gb"`
	Processes int     `yaml:"processes"`
	// DNS are the resolvers, which must be public addresses; default 1.1.1.1 and 8.8.8.8.
	DNS []string `yaml:"dns"`
}

// On says the fleet has devpods.
func (d Devpods) On() bool { return d.Host != "" }

func (d *Devpods) defaults() {
	or := func(n *int, v int) {
		if *n == 0 {
			*n = v
		}
	}
	or(&d.Max, 12)
	or(&d.PerAccount, 2)
	or(&d.DiskGB, 5)
	or(&d.Processes, 512)
	if d.CPU == 0 {
		d.CPU = 2
	}
	if d.CPUShare == 0 {
		d.CPUShare = 0.5
	}
	if d.MemGB == 0 {
		d.MemGB = 3
	}
	if d.Image == "" {
		d.Image = "fleet-devpod:latest"
	}
	if len(d.DNS) == 0 {
		d.DNS = []string{"1.1.1.1", "8.8.8.8"}
	}
}

func (c *Config) devpodsValidate() error {
	d := &c.Devpods
	if !d.On() {
		return nil
	}
	d.defaults()
	h, ok := c.BuildHosts[d.Host]
	switch {
	case !ok:
		return fmt.Errorf("devpods: host %q is not in build_hosts", d.Host)
	case !h.Disabled:
		return fmt.Errorf("devpods: build_hosts.%s needs disabled: true: agents' jobs do not run beside people's devpods", d.Host)
	case d.Max < 1 || d.PerAccount < 1 || d.CPU < 0.1 || d.CPUShare < 0.1 || d.MemGB < 0.5 || d.DiskGB < 1 || d.Processes < 64:
		return fmt.Errorf("devpods: want max, per_account and disk_gb of 1 or more, cpu and cpu_share of 0.1, mem_gb of 0.5 and processes of 64 or more")
	}
	for _, a := range d.Accounts {
		if !slices.ContainsFunc(c.AgentNames(), func(n string) bool { return n == a || c.Agents[n].Account == a }) {
			return fmt.Errorf("devpods: accounts: no agent has the account %q", a)
		}
	}
	return nil
}
