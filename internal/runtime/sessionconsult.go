package runtime

import (
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/sessionconsult"
)

// sessionsConsultTool is sessions.consult over this host's Claude Code sessions.
func sessionsConsultTool(cfg *config.KarmaxConfig, ref *harnessRef) *sessionconsult.Tool {
	exclude := []string{filepath.Join(hostDataDir(), "sessions")}
	if cfg != nil && strings.TrimSpace(cfg.Harness.WorkdirRoot) != "" {
		exclude = append(exclude, config.ExpandHome(cfg.Harness.WorkdirRoot))
	}
	bin := "claude"
	if cfg != nil && strings.TrimSpace(cfg.Harness.Binary) != "" {
		bin = cfg.Harness.Binary
	}
	if p, err := exec.LookPath(bin); err == nil {
		bin = p
	}
	return &sessionconsult.Tool{
		Consultant: sessionconsult.Consultant{
			Config: sessionconsult.Config{DeskState: filepath.Join(hostDataDir(), "fleet", "desk.json"), Exclude: exclude},
			Asker:  sessionconsult.Asker{Binary: bin},
		},
		DecideFn: func() sessionconsult.Decider {
			rt := ref.get()
			if rt == nil {
				return nil
			}
			return rt.decide
		},
	}
}
