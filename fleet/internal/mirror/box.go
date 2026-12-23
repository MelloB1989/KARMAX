package mirror

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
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
	// Timeout ends a run that takes longer, 10 minutes when 0; a run also
	// ends before its context's deadline.
	Timeout time.Duration
}

// BoxError is a sandbox run that failed. Its message is fleetd's own: what
// the sandbox printed is in Detail, for fleetd's log alone, never a brief.
type BoxError struct {
	What, Detail string
	Err          error
}

func (e *BoxError) Error() string {
	return e.What + ": the git sandbox failed (fleetd's log has what it printed)"
}

func (e *BoxError) Unwrap() error { return e.Err }

// boxSpec is the sandbox as one sync runs it: its image by ID, and the hidden
// paths that are directories on the host.
type boxSpec struct {
	image string
	hide  []string
}

var (
	imageID  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	boxSeq   atomic.Uint64
	boxToken = func() string {
		b := make([]byte, 4)
		_, _ = rand.Read(b)
		return hex.EncodeToString(b)
	}()
	notName = regexp.MustCompile(`[^a-zA-Z0-9_.-]+`)
)

// boxArgs refuses a path docker's --mount cannot carry.
func (s *Syncer) boxArgs() error {
	if s.Box.Image == "" || strings.HasPrefix(s.Box.Image, "-") {
		return fmt.Errorf("sync %s: no image for the git sandbox", s.Host)
	}
	for _, p := range append([]string{s.RemoteCode, s.MirrorDir}, s.Box.Hide...) {
		if strings.ContainsAny(p, ",\n") {
			return fmt.Errorf("sync %s: %q: a comma or newline in a path the git sandbox mounts", s.Host, p)
		}
	}
	return nil
}

func (s *Syncer) docker() string { return cmp.Or(s.Box.Docker, "docker") }

// prepBox resolves the image to its ID and leaves out of the hidden paths any
// that is not a directory on the host (a warning each), once per sync.
func (s *Syncer) prepBox(ctx context.Context) (boxSpec, []string, error) {
	if err := s.boxArgs(); err != nil {
		return boxSpec{}, nil, err
	}
	script := s.docker() + ` image inspect --format '{{.Id}}' "$1" || exit 1; shift
for h; do if [ -L "$h" ] || { [ -e "$h" ] && [ ! -d "$h" ]; }; then echo "unhidden $h"; fi; done`
	args := append([]string{s.Box.Image}, s.Box.Hide...)
	out, err := s.Remote.Run(ctx, as("", script)+" "+hostlink.ShellJoin(args))
	if err != nil {
		return boxSpec{}, nil, fmt.Errorf("sync %s: image %s: %w", s.Host, s.Box.Image, err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if !imageID.MatchString(lines[0]) {
		return boxSpec{}, nil, fmt.Errorf("sync %s: image %s: docker gave no image ID", s.Host, s.Box.Image)
	}
	b := boxSpec{image: lines[0]}
	skip := map[string]bool{}
	for _, l := range lines[1:] {
		if h, ok := strings.CutPrefix(l, "unhidden "); ok {
			skip[h] = true
		}
	}
	var warn []string
	for _, h := range s.Box.Hide {
		if skip[h] {
			warn = append(warn, fmt.Sprintf("%s on %s is not a directory: the git sandbox does not hide it", h, s.Host))
			continue
		}
		b.hide = append(b.hide, h)
	}
	return b, warn, nil
}

// boxName is a sandbox container's own name, unique to fleetd's run.
func boxName(repo string) string {
	r := notName.ReplaceAllString(repo, "-")
	return "fleet-sync-" + r[:min(len(r), 40)] + "-" + boxToken + "-" + strconv.FormatUint(boxSeq.Add(1), 10)
}

// boxed is sh on the host that runs cmd (sh words) in the sandbox as the
// agents' user: the code dir read-write and mirror_dir read-only at their
// own paths, no network, no capabilities, nothing from fleetd's environment.
func (s *Syncer) boxed(ctx context.Context, name string, b boxSpec, cmd string) string {
	user := `"$(id -u):$(id -g)"`
	if s.AgentUser != "" {
		user = `"$(id -u -- ` + q(s.AgentUser) + `):$(id -g -- ` + q(s.AgentUser) + `)"`
	}
	run := []string{"run", "--rm", "-i", "--name", name, "--pull", "never", "--network", "none", "--read-only", "--tmpfs", "/tmp:rw,size=64m",
		"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--pids-limit", "256", "--memory", "1g", "--workdir", "/",
		"-e", "HOME=/tmp", "-e", "GIT_CONFIG_GLOBAL=/dev/null", "-e", "GIT_CONFIG_NOSYSTEM=1", "-e", "GIT_ALLOW_PROTOCOL=file",
		"--mount", "type=bind,src=" + s.RemoteCode + ",dst=" + s.RemoteCode,
		"--mount", "type=bind,src=" + s.MirrorDir + ",dst=" + s.MirrorDir + ",readonly"}
	for _, h := range b.hide {
		run = append(run, "--tmpfs", h+":ro,size=4k,mode=755")
	}
	secs := strconv.Itoa(s.boxSecs(ctx))
	return `cd / || exit 1
[ -d ` + q(s.RemoteCode) + ` ] || { echo fleet: ` + q(s.RemoteCode) + ` is not a directory >&2; exit 1; }
exec ` + s.docker() + " " + hostlink.ShellJoin(run) + " --user " + user + " --entrypoint timeout " + q(b.image) + " -s KILL " + secs + " " + cmd
}

// boxSecs is how long a sandbox in ctx may run.
func (s *Syncer) boxSecs(ctx context.Context) int {
	t := cmp.Or(s.Box.Timeout, 10*time.Minute)
	if dl, ok := ctx.Deadline(); ok {
		t = max(min(t, time.Until(dl)-10*time.Second), time.Second)
	}
	return int(t.Seconds())
}

// runBox runs a boxed script on the host. A failure is a BoxError; a run its
// context ends is stopped by name, docker's own kill of the container fleetd made.
func (s *Syncer) runBox(ctx context.Context, what, name, script string) ([]byte, error) {
	out, err := s.Remote.Run(ctx, script)
	if err != nil {
		s.boxDone(ctx, name)
		return nil, &BoxError{What: what, Detail: err.Error(), Err: err}
	}
	return out, nil
}

// boxDone kills the named sandbox when ctx has ended: the run may outlive it on the host.
func (s *Syncer) boxDone(ctx context.Context, name string) {
	if ctx.Err() == nil {
		return
	}
	kctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, _ = s.Remote.Run(kctx, "cd /; "+s.docker()+" kill "+q(name)+" >/dev/null 2>&1; true")
}
