package mirror

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/hostlink"
)

// Sandbox is where git runs against a checkout the agents write: a throwaway
// container of the agents' image on its host, with no network, never the host itself.
type Sandbox struct {
	// Docker is the host's docker as sh words, "docker" when "".
	Docker string
	Image  string
	// Hide are paths under the code dir the agents' containers never see.
	Hide []string
	// Timeout ends a run that takes longer, 10 minutes when 0.
	Timeout time.Duration
}

// boxArgs refuses a path docker's --mount cannot carry.
func (s *Syncer) boxArgs() error {
	if s.Box.Image == "" {
		return fmt.Errorf("sync %s: no image for the git sandbox", s.Host)
	}
	for _, p := range append([]string{s.RemoteCode, s.MirrorDir}, s.Box.Hide...) {
		if strings.ContainsAny(p, ",\n") {
			return fmt.Errorf("sync %s: %q: a comma or newline in a path the git sandbox mounts", s.Host, p)
		}
	}
	return nil
}

// boxed is sh on the host that runs cmd (sh words) in the sandbox as the
// agents' user: the code dir read-write and mirror_dir read-only at their
// own paths, no network, no capabilities, nothing from fleetd's environment.
func (s *Syncer) boxed(cmd string) string {
	b := s.Box
	user := `"$(id -u):$(id -g)"`
	if s.AgentUser != "" {
		user = `"$(id -u -- ` + q(s.AgentUser) + `):$(id -g -- ` + q(s.AgentUser) + `)"`
	}
	run := []string{"run", "--rm", "-i", "--pull", "never", "--network", "none", "--read-only", "--tmpfs", "/tmp:rw,size=64m",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "256", "--memory", "1g", "--workdir", "/",
		"-e", "HOME=/tmp", "-e", "GIT_CONFIG_GLOBAL=/dev/null", "-e", "GIT_CONFIG_NOSYSTEM=1", "-e", "GIT_ALLOW_PROTOCOL=file",
		"--mount", "type=bind,src=" + s.RemoteCode + ",dst=" + s.RemoteCode,
		"--mount", "type=bind,src=" + s.MirrorDir + ",dst=" + s.MirrorDir + ",readonly"}
	for _, h := range b.Hide {
		run = append(run, "--tmpfs", h+":ro,size=4k,mode=755")
	}
	secs := strconv.Itoa(int(cmp.Or(b.Timeout, 10*time.Minute).Seconds()))
	return `[ -d ` + q(s.RemoteCode) + ` ] || { echo fleet: ` + q(s.RemoteCode) + ` is not a directory >&2; exit 1; }
exec ` + cmp.Or(b.Docker, "docker") + " " + hostlink.ShellJoin(run) + " --user " + user + " --entrypoint timeout " + q(b.Image) + " -s KILL " + secs + " " + cmd
}
