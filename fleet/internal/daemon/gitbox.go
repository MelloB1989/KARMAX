package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// gitSandbox is how fleetd runs git in the shared code: the dirs agents on
// fleetd's own host mount read-write (git there runs in the box), the box,
// and the containers that write them.
func gitSandbox(cfg *config.Config) (untrusted []string, box safegit.Box, writers []string) {
	local := func(host string) bool {
		h, ok := cfg.Hosts[host]
		return ok && h.FleetdURL == ""
	}
	for _, n := range cfg.AgentNames() {
		if a := cfg.Agents[n]; !a.Sandbox && local(a.Host) {
			writers = append(writers, n)
		}
	}
	if o := cfg.Orchestrator; o.Container != "" && !o.Native && local(o.Host) {
		writers = append(writers, o.Container)
	}
	box = safegit.Box{Image: cfg.Image, User: fmt.Sprintf("%d:%d", cfg.UID, cfg.GID)}
	for host, h := range cfg.Hosts {
		if local(host) && len(h.Exec) > 0 {
			box.Docker = slices.Clone(h.Exec)
			break
		}
	}
	for _, p := range cfg.HideFromAgents {
		box.Hide = append(box.Hide, filepath.Join(cfg.Code, p))
	}
	if len(writers) > 0 && cfg.Code != "" {
		untrusted = []string{cfg.Code}
	}
	return untrusted, box, writers
}

// LogGitModes says, for each repo under the code root, where fleetd runs
// its git: in the box, or on this host.
func (f *Fleet) LogGitModes() {
	untrusted, box, writers := gitSandbox(f.cfg)
	ents, err := os.ReadDir(f.cfg.Code)
	if err != nil {
		f.Log("git: %s: %v", f.cfg.Code, err)
		return
	}
	mode := "on this host (no agent on this host writes it)"
	if len(untrusted) > 0 {
		name := box.Name
		if name == "" {
			name = safegit.DefaultBox
		}
		mode = "in the git sandbox " + name + " (written by " + strings.Join(writers, ", ") + ")"
	}
	for _, e := range ents {
		if _, err := os.Stat(filepath.Join(f.cfg.Code, e.Name(), ".git")); err == nil {
			f.Log("git: %s runs %s", e.Name(), mode)
		}
	}
}
