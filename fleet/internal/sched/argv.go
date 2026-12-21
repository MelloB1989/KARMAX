package sched

import (
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Paths inside a job container.
const (
	JobMount     = "/job"
	JobWorkdir   = "/job/src"
	JobArtifacts = "/job/artifacts"
)

// depDirs come from the dependency cache, never from the worktree; being
// excluded also keeps rsync --delete off them.
var depDirs = []string{"node_modules/", ".venv/"}

// Mount binds a host path into a job container.
type Mount struct {
	Source   string
	Target   string
	ReadOnly bool
	Env      []string // NAME=value the mount needs, e.g. GOMODCACHE
}

// Container is one job container seen on a host.
type Container struct {
	ID    string
	Name  string
	Job   string
	Task  string
	Agent string
	State string
}

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ContainerName is the docker name of a job's container.
func ContainerName(jobID string) string { return "fleet-job-" + jobID }

// JobDir is the job's directory on its build host.
func (c Config) JobDir(jobID string) string { return path.Join(c.jobRoot(), jobID) }

// EnvFile is where the caller writes the job's secrets on the host.
func (c Config) EnvFile(jobID string) string { return path.Join(c.secretDir(), jobID+".env") }

// RunArgs is the argv that starts a job's container on its host.
func (c Config) RunArgs(h Host, j Job, image, jobDir string, mounts []Mount) ([]string, error) {
	if err := check(h, j.ID); err != nil {
		return nil, err
	}
	if image == "" || jobDir == "" || len(j.Cmd) == 0 {
		return nil, errors.New("sched: run needs an image, a job dir and a command")
	}
	a := append(slices.Clone(h.Exec), "run", "-d", "--rm", "--name", ContainerName(j.ID),
		"--label", LabelJob+"="+j.ID, "--label", LabelTask+"="+j.Task, "--label", LabelAgent+"="+j.Agent)
	if j.Ask.CPU > 0 {
		a = append(a, "--cpus", strconv.FormatFloat(j.Ask.CPU, 'f', -1, 64))
	}
	if j.Ask.MemMB > 0 {
		m := strconv.FormatInt(j.Ask.MemMB, 10) + "m"
		a = append(a, "--memory", m, "--memory-swap", m)
	}
	if c.Network != "" {
		a = append(a, "--network", c.Network)
	}
	if c.User != "" {
		a = append(a, "--user", c.User)
	}
	a = append(a, "--mount", bind(jobDir, JobMount, false), "--workdir", JobWorkdir)
	for _, m := range mounts {
		if m.Source == "" || m.Target == "" || strings.Contains(m.Source+m.Target, ",") {
			return nil, fmt.Errorf("sched: bad mount %q -> %q", m.Source, m.Target)
		}
		a = append(a, "--mount", bind(m.Source, m.Target, m.ReadOnly))
		for _, e := range m.Env {
			a = append(a, "-e", e)
		}
	}
	for _, e := range j.Env {
		if !envNameRe.MatchString(e) {
			return nil, fmt.Errorf("sched: bad env name %q", e)
		}
		a = append(a, "-e", e)
	}
	if len(j.Secrets) > 0 {
		a = append(a, "--env-file", c.EnvFile(j.ID))
	}
	a = append(a, "-e", "FLEET_JOB="+j.ID, "-e", "FLEET_ARTIFACTS="+JobArtifacts, image)
	return append(a, j.Cmd...), nil
}

// EnvFileArgs is the argv that writes its stdin to the job's env file on the
// host, readable only by the job's user.
func (c Config) EnvFileArgs(h Host, jobID string) ([]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	a := c.helper(h, true, bind(c.secretDir(), c.secretDir(), false))
	return append(a, "sh", "-c", `umask 077 && cat > "$1"`, "sh", c.EnvFile(jobID)), nil
}

// RsyncTo is the argv that ships a worktree, uncommitted files included, to
// the job's src dir on the host.
func (c Config) RsyncTo(h Host, jobID, worktree string) ([]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	if worktree == "" {
		return nil, errors.New("sched: rsync needs a worktree")
	}
	a := []string{"rsync", "-rlpt", "--compress", "--delete", "--mkpath", "--exclude=/.git"}
	for _, d := range depDirs {
		a = append(a, "--exclude="+d)
	}
	a = append(a, "--filter=:- .gitignore",
		"--rsh="+c.rsh(h, bind(c.jobRoot(), c.jobRoot(), false)),
		strings.TrimSuffix(worktree, "/")+"/", "env:"+path.Join(c.JobDir(jobID), "src")+"/")
	return a, nil
}

// RsyncFrom is the argv that pulls the job's artifacts/ back into dest.
func (c Config) RsyncFrom(h Host, jobID, dest string) ([]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	if dest == "" {
		return nil, errors.New("sched: rsync needs a destination")
	}
	dir := c.JobDir(jobID)
	return []string{"rsync", "-rlpt", "--compress", "--mkpath",
		"--rsh=" + c.rsh(h, bind(dir, dir, true)),
		"env:" + path.Join(dir, "artifacts") + "/", strings.TrimSuffix(dest, "/") + "/"}, nil
}

// CleanupArgs are the argvs, run in order, that stop and remove the job's
// container and remove its job dir and env file.
func (c Config) CleanupArgs(h Host, jobID string) ([][]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	rm := append(slices.Clone(h.Exec), "rm", "-f", ContainerName(jobID))
	del := c.helper(h, false, bind(c.jobRoot(), c.jobRoot(), false), bind(c.secretDir(), c.secretDir(), false))
	del = append(del, "rm", "-rf", "--", c.JobDir(jobID), c.EnvFile(jobID))
	return [][]string{rm, del}, nil
}

// WaitArgs is the argv that blocks until the job's container exits and
// prints its exit code.
func WaitArgs(h Host, jobID string) []string {
	return append(slices.Clone(h.Exec), "wait", ContainerName(jobID))
}

const scanFormat = `{{.ID}}\t{{.Names}}\t{{.Label "fleet.job"}}\t{{.Label "fleet.task"}}\t{{.Label "fleet.agent"}}\t{{.State}}`

// OrphanScanArgs is the argv that lists every job container on a host, in
// the format ParseContainers reads.
func OrphanScanArgs(h Host) []string {
	return append(slices.Clone(h.Exec), "ps", "-a", "--no-trunc", "--filter", "label="+LabelJob, "--format", scanFormat)
}

// ParseContainers reads OrphanScanArgs' output.
func ParseContainers(out string) ([]Container, error) {
	var cs []Container
	for n, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 6 || f[0] == "" {
			return nil, fmt.Errorf("sched: container list line %d: want 6 fields, got %d", n+1, len(f))
		}
		cs = append(cs, Container{ID: f[0], Name: f[1], Job: f[2], Task: f[3], Agent: f[4], State: f[5]})
	}
	return cs, nil
}

// ParseOrphans returns the containers in OrphanScanArgs' output whose job is
// not in knownJobs.
func ParseOrphans(out string, knownJobs map[string]bool) ([]Container, error) {
	cs, err := ParseContainers(out)
	if err != nil {
		return nil, err
	}
	var orphans []Container
	for _, c := range cs {
		if !knownJobs[c.Job] {
			orphans = append(orphans, c)
		}
	}
	return orphans, nil
}

func check(h Host, jobID string) error {
	if len(h.Exec) == 0 {
		return fmt.Errorf("sched: host %s has no docker exec prefix", h.Name)
	}
	if !ValidID(jobID) {
		return fmt.Errorf("sched: bad job id %q", jobID)
	}
	return nil
}

func (c Config) checkHelper(h Host, jobID string) error {
	if err := check(h, jobID); err != nil {
		return err
	}
	if c.Image == "" {
		return errors.New("sched: no helper image configured")
	}
	return nil
}

// helper is a throwaway container on the host for file work; with stdin it
// can carry a pipe, as rsync's remote shell does.
func (c Config) helper(h Host, stdin bool, mounts ...string) []string {
	a := append(slices.Clone(h.Exec), "run", "--rm")
	if stdin {
		a = append(a, "-i")
	}
	a = append(a, "--network", "none")
	if c.User != "" {
		a = append(a, "--user", c.User)
	}
	for _, m := range mounts {
		a = append(a, "--mount", m)
	}
	return append(a, "--entrypoint=", c.Image)
}

// rsh is rsync's remote shell: a helper container whose command rsync
// supplies after the host name "env", which env then runs.
func (c Config) rsh(h Host, mounts ...string) string {
	a := c.helper(h, true, mounts...)
	q := make([]string, len(a))
	for i, s := range a {
		q[i] = rshQuote(s)
	}
	return strings.Join(q, " ")
}

// rshQuote quotes for rsync's own -e splitting: single quotes, doubled inside.
func rshQuote(s string) string {
	if s != "" && !strings.ContainsAny(s, " \t'\"\\") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func bind(src, dst string, ro bool) string {
	m := "type=bind,src=" + src + ",dst=" + dst
	if ro {
		m += ",readonly"
	}
	return m
}
