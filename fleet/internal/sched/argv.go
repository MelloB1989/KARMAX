package sched

import (
	"errors"
	"fmt"
	"maps"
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
	JobExit      = "/job/exit"     // the wrapper writes the command's exit code here
	JobCacheOK   = "/job/cache-ok" // a job may touch this once its install step succeeded
	EnvMount     = "/run/fleet/env"
)

// jobWrapper starts every job command: it sources the env file, if mounted,
// runs the command and records its exit code beside docker's own.
const jobWrapper = `[ ! -e ` + EnvMount + ` ] || { set -a; . ` + EnvMount + `; set +a; }
"$@"
rc=$?
echo "$rc" > ` + JobExit + `.tmp && mv -f ` + JobExit + `.tmp ` + JobExit + `
exit "$rc"`

// depDirs come from the dependency cache, never from the worktree.
var depDirs = []string{"node_modules/", ".venv/"}

// InDepDir reports whether a file of a worktree is in a dependency directory, which is never shipped.
func InDepDir(name string) bool {
	return slices.ContainsFunc(depDirs, func(d string) bool { return strings.Contains("/"+name, "/"+d) })
}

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
	Owner string // Config.OwnerOn of the fleetd that started it; empty from one that did not say
}

var envNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ContainerName is the docker name of a job's container.
func ContainerName(jobID string) string { return "fleet-job-" + jobID }

// JobDir is the job's directory on its build host.
func (c Config) JobDir(jobID string) string { return path.Join(c.jobRoot(), jobID) }

// EnvFile is where the caller writes the job's secrets on the host.
func (c Config) EnvFile(jobID string) string { return path.Join(c.secretDir(), jobID+".env") }

// RunArgs is the argv that starts a job's container on its host. The
// container stays after it exits, so docker wait always finds it; CleanupArgs
// removes it. With Secrets, the env file EnvFileArgs wrote must exist: it is
// bind-mounted read-only and sourced inside, so no value reaches docker's
// config. Env names come from fleetd's environment and must be in EnvAllow;
// their values are visible to docker inspect.
func (c Config) RunArgs(h Host, j Job, image, jobDir string, mounts []Mount) ([]string, error) {
	if err := check(h, j.ID); err != nil {
		return nil, err
	}
	if image == "" || jobDir == "" || len(j.Cmd) == 0 {
		return nil, errors.New("sched: run needs an image, a job dir and a command")
	}
	if !labelSafe(j.Task) || !labelSafe(j.Agent) {
		return nil, errors.New("sched: task and agent names may not hold control characters")
	}
	a := append(slices.Clone(h.Exec), "run", "-d", "--init", "--name", ContainerName(j.ID),
		"--label", LabelJob+"="+j.ID, "--label", LabelTask+"="+j.Task, "--label", LabelAgent+"="+j.Agent)
	if c.Owner != "" {
		a = append(a, "--label", LabelOwner+"="+c.OwnerOn(h.Name))
	}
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
	for i, e := range j.Env {
		if !envNameRe.MatchString(e) {
			return nil, fmt.Errorf("sched: job env entry %d is not a variable name", i+1)
		}
		if !slices.Contains(c.EnvAllow, e) {
			return nil, fmt.Errorf("sched: env %s is not on the allowlist", e)
		}
		a = append(a, "-e", e)
	}
	if len(j.Secrets) > 0 {
		a = append(a, "--mount", bind(c.EnvFile(j.ID), EnvMount, true))
	}
	a = append(a, "-e", "TINI_KILL_PROCESS_GROUP=1", "-e", "FLEET_JOB="+j.ID,
		"-e", "FLEET_ARTIFACTS="+JobArtifacts, "-e", "FLEET_CACHE_OK="+JobCacheOK,
		image, "sh", "-c", jobWrapper, "fleet-job")
	return append(a, j.Cmd...), nil
}

// EnvFileBody is the env file for EnvFileArgs' stdin: one shell assignment
// per variable, sorted, each value single-quoted.
func EnvFileBody(vars map[string]string) ([]byte, error) {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		if !envNameRe.MatchString(k) {
			return nil, errors.New("sched: an env file variable has a bad name")
		}
		if strings.ContainsRune(vars[k], 0) {
			return nil, fmt.Errorf("sched: env %s holds a NUL byte", k)
		}
		b.WriteString(k + "='" + strings.ReplaceAll(vars[k], "'", `'\''`) + "'\n")
	}
	return []byte(b.String()), nil
}

// EnvFileArgs is the argv that writes its stdin, an EnvFileBody, to the job's
// env file on the host's tmpfs, readable only by the job's user.
func (c Config) EnvFileArgs(h Host, jobID string) ([]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	a := c.helper(h, true, bind(c.secretDir(), c.secretDir(), false))
	return append(a, "sh", "-c", `umask 077 && cat > "$1"`, "sh", c.EnvFile(jobID)), nil
}

// ExitArgs is the argv that prints the exit code the job's wrapper recorded,
// for when docker wait could not tell.
func (c Config) ExitArgs(h Host, jobID string) ([]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	dir := c.JobDir(jobID)
	return append(c.helper(h, false, bind(dir, dir, true)), "cat", path.Join(dir, "exit")), nil
}

// RecordArgs is the argv that prints that same exit code when nothing but the record may be left of the job, and an
// empty line when there is none: an error is then never an answer.
func (c Config) RecordArgs(h Host, jobID string) ([]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	return append(c.helper(h, false, bind(c.jobRoot(), c.jobRoot(), true)), "sh", "-c",
		`if [ -f "$1" ]; then cat "$1"; else echo; fi`, "sh", path.Join(c.JobDir(jobID), "exit")), nil
}

// RsyncTo is the argv that ships a worktree, uncommitted files included, to
// the job's src dir on the host: all of it and nothing else, for what may
// ship was decided when the caller filled it. rsync gets no rule of any kind.
func (c Config) RsyncTo(h Host, jobID, worktree string) ([]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	if worktree == "" {
		return nil, errors.New("sched: rsync needs a worktree")
	}
	// No --mkpath: macOS's rsync lacks it, so the remote shell makes the dir.
	src := path.Join(c.JobDir(jobID), "src")
	return []string{"rsync", "-rlpt", "--compress", "--delete",
		"--rsh=" + c.rsh(h, []string{"sh", "-c", `mkdir -p "$0" && exec "$@"`, src}, bind(c.jobRoot(), c.jobRoot(), false)),
		strings.TrimSuffix(worktree, "/") + "/", "env:" + src + "/"}, nil
}

// CountArgs is the argv that prints how many files and links, dirs aside, the job's src dir on the host holds.
func (c Config) CountArgs(h Host, jobID string) ([]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	dir := c.JobDir(jobID)
	return append(c.helper(h, false, bind(dir, dir, true)), "sh", "-c", `find "$0" ! -type d -print0 | tr -dc '\000' | wc -c`, path.Join(dir, "src")), nil
}

// RsyncFrom is the argv that pulls the job's artifacts/ back into dest; a
// job that made none is not an error.
func (c Config) RsyncFrom(h Host, jobID, dest string) ([]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	if dest == "" {
		return nil, errors.New("sched: rsync needs a destination")
	}
	dir := c.JobDir(jobID)
	art := path.Join(dir, "artifacts")
	return []string{"rsync", "-rlpt", "--compress", "--safe-links",
		"--rsh=" + c.rsh(h, []string{"sh", "-c", `mkdir -p "$0" && exec "$@"`, art}, bind(dir, dir, false)),
		"env:" + art + "/", strings.TrimSuffix(dest, "/") + "/"}, nil
}

// clearScript removes the job dir $1 and the env file $2. A dir its owner may not write, as in Go's module cache, is
// made writable first. Only dirs are: a file needs no more to be removed, and may be a hard link into the shared
// cache. find and rm follow no link.
const clearScript = `[ -L "$1" ] || [ ! -d "$1" ] || find "$1" -type d \( ! -perm -u=rx -exec chmod u+rwx {} \; -o ! -perm -u=w -exec chmod u+w {} + \) 2>/dev/null
rm -rf -- "$1" "$2"`

// CleanupArgs are the argvs, run in order, that stop and remove the job's
// container and remove its job dir and env file.
func (c Config) CleanupArgs(h Host, jobID string) ([][]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	rm := append(slices.Clone(h.Exec), "rm", "-f", ContainerName(jobID))
	// The secret dir's parent is mounted, so a host whose tmpfs dir is gone (a reboot) still cleans up.
	sp := path.Dir(c.secretDir())
	del := c.helper(h, false, bind(c.jobRoot(), c.jobRoot(), false), bind(sp, sp, false))
	del = append(del, "sh", "-c", clearScript, "sh", c.JobDir(jobID), c.EnvFile(jobID))
	return [][]string{rm, del}, nil
}

// SecretDirArgs is the argv that makes the env files' tmpfs dir, mode 0700,
// owned by the owner of the job root (the user fleetd reaches the host as).
func (c Config) SecretDirArgs(h Host) ([]string, error) {
	if err := c.checkHelper(h, "setup"); err != nil {
		return nil, err
	}
	sp := path.Dir(c.secretDir())
	a := c.helper(h, false, bind(sp, sp, false), bind(c.jobRoot(), c.jobRoot(), true))
	return append(a, "sh", "-c", `mkdir -p "$1" && chown "$(stat -c %u:%g "$2")" "$1" && chmod 0700 "$1"`,
		"sh", c.secretDir(), c.jobRoot()), nil
}

// FetchArgs is the argv that writes a tar of the job's artifacts/ on stdout;
// a job that made none gives an empty tar.
func (c Config) FetchArgs(h Host, jobID string) ([]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	dir := c.JobDir(jobID)
	art := path.Join(dir, "artifacts")
	return append(c.helper(h, false, bind(dir, dir, true)), "sh", "-c",
		`if [ -d "$1" ]; then cd "$1" && exec tar -cf - .; else exec tar -cf - -T /dev/null; fi`, "sh", art), nil
}

// InspectArgs is the argv that prints a job container's state and exit code,
// as ParseInspect reads them; it fails with "No such" when the container is gone.
func InspectArgs(h Host, jobID string) []string {
	return append(slices.Clone(h.Exec), "inspect", "--type", "container", "-f", "{{.State.Status}} {{.State.ExitCode}}", ContainerName(jobID))
}

// ParseInspect reads InspectArgs' output.
func ParseInspect(out string) (state string, exit int, err error) {
	f := strings.Fields(out)
	if len(f) != 2 {
		return "", 0, fmt.Errorf("sched: inspect said %q", out)
	}
	exit, err = strconv.Atoi(f[1])
	return f[0], exit, err
}

// JobFilesArgs is the argv that lists the job dirs and env files on a host,
// one "dir <id>" or "env <id>" line each, as ParseJobFiles reads them.
func (c Config) JobFilesArgs(h Host) ([]string, error) {
	if err := c.checkHelper(h, "sweep"); err != nil {
		return nil, err
	}
	sp := path.Dir(c.secretDir())
	a := c.helper(h, false, bind(c.jobRoot(), c.jobRoot(), true), bind(sp, sp, true))
	return append(a, "sh", "-c", `for d in "$1"/*/; do [ -d "$d" ] && echo "dir $(basename "$d")"; done
for e in "$2"/*.env; do [ -f "$e" ] && echo "env $(basename "$e" .env)"; done; exit 0`,
		"sh", c.jobRoot(), c.secretDir()), nil
}

// ParseJobFiles reads JobFilesArgs' output: the job IDs that have a dir or an env file.
func ParseJobFiles(out string) []string {
	var ids []string
	for _, line := range strings.Split(out, "\n") {
		kind, id, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok && (kind == "dir" || kind == "env") && ValidID(id) && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	return ids
}

// WaitArgs is the argv that blocks until the job's container exits and
// prints its exit code.
func WaitArgs(h Host, jobID string) []string {
	return append(slices.Clone(h.Exec), "wait", ContainerName(jobID))
}

const scanFormat = `{{.ID}}\t{{.Names}}\t{{.Label "fleet.job"}}\t{{.Label "fleet.task"}}\t{{.Label "fleet.agent"}}\t{{.State}}\t{{.Label "fleet.owner"}}`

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
		if len(f) != 7 || f[0] == "" {
			return nil, fmt.Errorf("sched: container list line %d: want 7 fields, got %d", n+1, len(f))
		}
		cs = append(cs, Container{ID: f[0], Name: f[1], Job: f[2], Task: f[3], Agent: f[4], State: f[5], Owner: f[6]})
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

// labelSafe keeps a label value from breaking OrphanScanArgs' line format.
func labelSafe(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
}

// Alive reports whether docker still counts the container as live; an exited
// or dead one is not.
func (c Container) Alive() bool {
	switch c.State {
	case "exited", "dead", "removing":
		return false
	}
	return true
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
// supplies after the host name "env", which env then runs, after pre if set.
func (c Config) rsh(h Host, pre []string, mounts ...string) string {
	a := append(c.helper(h, true, mounts...), pre...)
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
