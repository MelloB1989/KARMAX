package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"mime"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

// jobLogPath is where a job's log is kept on fleetd's machine.
func (f *Fleet) jobLogPath(id string) string {
	return filepath.Join(f.cfg.Compute.ArtifactsDir, "logs", id+".log")
}

// artifactDir is a task's artifacts dir: artifacts_dir/<project>/<task>.
func (f *Fleet) artifactDir(project, task string) string {
	or := func(s string) string {
		if s == "" || s == "." || s == ".." || strings.ContainsAny(s, `/\`) {
			return "_"
		}
		return s
	}
	return filepath.Join(f.cfg.Compute.ArtifactsDir, or(project), or(task))
}

// jobLog is a job's stored log. Past max bytes it keeps its newest half,
// and <log>.base holds how many bytes went before it, so offsets keep growing.
type jobLog struct {
	mu              sync.Mutex
	path            string
	f               *os.File
	size, base, max int64
}

// openJobLog starts a job's log afresh; max 0 is no cap.
func openJobLog(path string, max int64) (*jobLog, error) {
	l := &jobLog{path: path, max: max}
	l.mu.Lock()
	defer l.mu.Unlock()
	liveLogs.Store(path, l)
	if err := os.Remove(path + ".base"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		liveLogs.CompareAndDelete(path, l)
		return nil, err
	}
	lf, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		liveLogs.CompareAndDelete(path, l)
		return nil, err
	}
	l.f = lf
	return l, nil
}

// liveLogs are the job logs being written, by path: a reader holds one's
// lock while it opens the file and reads its .base, so a trim between the
// two never pairs a base with the other file.
var liveLogs sync.Map

// openLog opens a job's log and reads its base, the pair consistent.
func openLog(path string) (*os.File, int64, error) {
	if l, ok := liveLogs.Load(path); ok {
		l.(*jobLog).mu.Lock()
		defer l.(*jobLog).mu.Unlock()
	}
	lf, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	return lf, logBase(path), nil // read after the open: the file is never older than its base
}

func (l *jobLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, err := l.f.Write(p)
	l.size += int64(n)
	if err == nil && l.max > 0 && l.size > l.max {
		err = l.trim()
	}
	return n, err
}

// trim keeps the newest half of the cap.
func (l *jobLog) trim() error {
	keep := l.max / 2
	tail := make([]byte, keep)
	src, err := os.Open(l.path)
	if err != nil {
		return err
	}
	_, err = src.ReadAt(tail, l.size-keep)
	src.Close()
	if err != nil {
		return err
	}
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, tail, 0o644); err != nil {
		return err
	}
	base := l.base + l.size - keep
	if err := writeFileAtomic(l.path+".base", []byte(strconv.FormatInt(base, 10)), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, l.path); err != nil {
		return err
	}
	l.f.Close()
	if l.f, err = os.OpenFile(l.path, os.O_WRONLY|os.O_APPEND, 0o644); err != nil {
		return err
	}
	l.size, l.base = keep, base
	return nil
}

func (l *jobLog) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	liveLogs.CompareAndDelete(l.path, l)
	return l.f.Close()
}

func writeFileAtomic(path string, b []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// logBase is how many bytes of a job's log were dropped before its file's first.
func logBase(logPath string) int64 {
	b, err := os.ReadFile(logPath + ".base")
	if err != nil {
		return 0
	}
	n, _ := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	return max(n, 0)
}

// JobLog is a job's log from byte offset after, at most 1 MiB of it,
// secrets redacted, and the offset to ask from next. viewer is the agent
// asking, "" for the full scope and the console. An offset in what was
// dropped from a long log reads on from its kept tail.
func (f *Fleet) JobLog(id, viewer string, after int64) (string, int64, error) {
	if err := f.MayReadJob(id, viewer); err != nil {
		return "", after, err
	}
	lp := f.jobLogPath(id)
	lf, base, err := openLog(lp)
	if errors.Is(err, fs.ErrNotExist) {
		return "", after, nil
	}
	if err != nil {
		return "", after, err
	}
	defer lf.Close()
	if after < 0 {
		after = 0
	}
	note := ""
	if after < base {
		note = fmt.Sprintf("[fleet: %d bytes of this log were dropped: it keeps its last %d]\n", base-after, f.cfg.Compute.MaxJobLog/2)
		after = base
	}
	if _, err := lf.Seek(after-base, io.SeekStart); err != nil {
		return "", after, err
	}
	b, err := io.ReadAll(io.LimitReader(lf, 1<<20))
	if err != nil {
		return "", after, err
	}
	return note + f.redactSecrets(string(b)), after + int64(len(b)), nil
}

// MayReadJob says whether viewer may read a job's log: "" (the full scope
// and the console), the job's own agent, and the lead of its project may.
func (f *Fleet) MayReadJob(id, viewer string) error {
	j, err := f.db.GetJob(id)
	if err != nil {
		return err
	}
	if viewer == "" || viewer == j.Agent {
		return nil
	}
	if j.Project != "" {
		if p, err := f.db.Project(j.Project); err == nil && viewer == leadOf(*p) {
			return nil
		}
	}
	return fmt.Errorf("%w: job %s is %s's: an agent reads only its own jobs' logs", ErrForbidden, id, cmp.Or(j.Agent, fleetdAgent))
}

// logTail is the last n bytes of a log, "" when there is none.
func logTail(path string, n int64) string {
	if path == "" {
		return ""
	}
	lf, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer lf.Close()
	st, err := lf.Stat()
	if err != nil {
		return ""
	}
	off := max(st.Size()-n, 0)
	b := make([]byte, st.Size()-off)
	if _, err := lf.ReadAt(b, off); err != nil && !errors.Is(err, io.EOF) {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// collectArtifacts brings back what a job left in its artifacts dir to
// artifacts_dir/<project>/<task>/<job>/ and records each file; a file past
// compute.max_artifact_bytes is dropped, and a fetch past what is left of
// compute.max_task_artifacts, or that fails, keeps nothing.
func (f *Fleet) collectArtifacts(ctx context.Context, j ledger.Job, h sched.Host, sc sched.Config) {
	if len(j.Artifacts) == 0 {
		return
	}
	defer f.lockTaskQuota(j.Project, j.Task)()
	left := f.taskArtifactsLeft(j.Project, j.Task)
	if left <= 0 {
		f.Log("job %s: artifacts not fetched: task %s has max_task_artifacts %d bytes already", j.ID, j.Task, f.cfg.Compute.MaxTaskArtifacts)
		return
	}
	dest := filepath.Join(f.artifactDir(j.Project, j.Task), j.ID)
	if err := f.sched.hosts.Fetch(ctx, h, sc, j.ID, dest, left); err != nil {
		os.RemoveAll(dest)
		f.Log("job %s: fetch artifacts: %v", j.ID, err)
		return
	}
	now := f.sched.clock()
	_ = filepath.WalkDir(dest, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(dest, p)
		if _, err := f.recordArtifact(ledger.Artifact{Task: j.Task, Project: j.Project, Job: j.ID, Agent: j.Agent,
			Name: filepath.ToSlash(rel), Kind: ledger.ArtifactBuild, Path: p, At: now}); err != nil {
			f.Log("job %s: artifact %s: %v", j.ID, rel, err)
		}
		return nil
	})
}

// quotaLocks is a mutex for each task's artifacts dir: who reads what is
// left of max_task_artifacts holds it until what it takes is on disk, so
// two fetches or uploads never both spend the same bytes.
var quotaLocks sync.Map

func (f *Fleet) lockTaskQuota(project, task string) (unlock func()) {
	mu, _ := quotaLocks.LoadOrStore(f.artifactDir(project, task), &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	return mu.(*sync.Mutex).Unlock
}

// taskArtifactsLeft is how many bytes a task may still keep under compute.max_task_artifacts; MaxInt64 with no cap.
func (f *Fleet) taskArtifactsLeft(project, task string) int64 {
	limit := f.cfg.Compute.MaxTaskArtifacts
	if limit <= 0 {
		return math.MaxInt64
	}
	var used int64
	_ = filepath.WalkDir(f.artifactDir(project, task), func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				used += info.Size()
			}
		}
		return nil
	})
	return limit - used
}

// recordArtifact hashes and records a file already in place; one past the cap is removed.
func (f *Fleet) recordArtifact(a ledger.Artifact) (*ledger.Artifact, error) {
	fh, err := os.Open(a.Path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return nil, err
	}
	if limit := f.cfg.Compute.MaxArtifactBytes; limit > 0 && st.Size() > limit {
		fh.Close()
		os.Remove(a.Path)
		return nil, fmt.Errorf("%d bytes is past max_artifact_bytes %d: dropped", st.Size(), limit)
	}
	sum := sha256.New()
	if _, err := io.Copy(sum, fh); err != nil {
		return nil, err
	}
	a.Size, a.SHA256 = st.Size(), hex.EncodeToString(sum.Sum(nil))
	if a.Mime == "" {
		a.Mime = mime.TypeByExtension(filepath.Ext(a.Path))
	}
	id, err := f.db.AddArtifact(a)
	if err != nil {
		return nil, err
	}
	a.ID = id
	f.touch()
	return &a, nil
}

var artifactKinds = []string{ledger.ArtifactScreenshot, ledger.ArtifactReport, ledger.ArtifactBuild, ledger.ArtifactLog, ledger.ArtifactOther}

// PutArtifact keeps a file an agent uploads by hand (fleetctl artifacts add)
// under its task, whose name and project are the ledger's.
func (f *Fleet) PutArtifact(ctx context.Context, agent, name, kind string, r io.Reader, now time.Time) (*fleetapi.Artifact, error) {
	if err := f.known(agent); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrForbidden, err)
	}
	task := f.State(agent).Task
	if task == "" {
		return nil, fmt.Errorf("%s has no task: an artifact belongs to a task", agent)
	}
	project, _ := f.db.TaskProject(task)
	if kind == "" {
		kind = ledger.ArtifactOther
	}
	if !slices.Contains(artifactKinds, kind) {
		return nil, fmt.Errorf("%w: kind %q: want one of %s", ErrBadInput, kind, strings.Join(artifactKinds, ", "))
	}
	name = filepath.Base(filepath.Clean("/" + name))
	if name == "/" || name == "." {
		return nil, fmt.Errorf("%w: an artifact needs a file name", ErrBadInput)
	}
	limit := f.cfg.Compute.MaxArtifactBytes
	defer f.lockTaskQuota(project, task)()
	if left := f.taskArtifactsLeft(project, task); left < limit {
		if left <= 0 {
			return nil, fmt.Errorf("%w: task %s keeps max_task_artifacts %d bytes already", ErrRefused, task, f.cfg.Compute.MaxTaskArtifacts)
		}
		limit = left
	}
	dir := filepath.Join(f.artifactDir(project, task), "added")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	p := filepath.Join(dir, fmt.Sprintf("%d-%s", now.UnixNano(), name))
	out, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	n, err := io.Copy(out, io.LimitReader(r, limit+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > limit {
		err = fmt.Errorf("the file is past %d bytes (max_artifact_bytes, or what is left of max_task_artifacts)", limit)
	}
	if err != nil {
		os.Remove(p)
		return nil, err
	}
	a, err := f.recordArtifact(ledger.Artifact{Task: task, Project: project, Agent: agent, Name: name, Kind: kind, Path: p, At: now})
	if err != nil {
		os.Remove(p)
		return nil, err
	}
	f.event(agent, "fleet.artifact", "", map[string]any{"id": a.ID, "name": name, "kind": kind, "size": a.Size})
	out2 := apiArtifact(*a)
	return &out2, nil
}

// ArtifactList is a task's artifacts (a project's when task is empty).
func (f *Fleet) ArtifactList(project, task string) ([]fleetapi.Artifact, error) {
	as, err := f.db.Artifacts(project, task)
	if err != nil {
		return nil, err
	}
	out := []fleetapi.Artifact{}
	for _, a := range as {
		out = append(out, apiArtifact(a))
	}
	return out, nil
}

func apiArtifact(a ledger.Artifact) fleetapi.Artifact {
	return fleetapi.Artifact{ID: a.ID, Task: a.Task, Project: a.Project, Job: a.Job, Agent: a.Agent, Name: a.Name,
		Kind: a.Kind, Path: a.Path, Size: a.Size, Mime: a.Mime, At: a.At}
}

// pruneArtifacts, hourly, deletes artifacts older than keep_artifacts and job
// logs older than keep_logs.
func (f *Fleet) pruneArtifacts(now time.Time) {
	s := &f.sched
	s.mu.Lock()
	due := now.Sub(s.pruned) >= time.Hour
	if due {
		s.pruned = now
	}
	s.mu.Unlock()
	if !due {
		return
	}
	cp := f.cfg.Compute
	old, err := f.db.DropArtifactsBefore(now.Add(-cp.KeepArtifacts))
	if err != nil {
		f.Log("ledger: prune artifacts: %v", err)
	}
	root := filepath.Clean(cp.ArtifactsDir) + string(filepath.Separator)
	for _, a := range old {
		if strings.HasPrefix(filepath.Clean(a.Path), root) {
			os.Remove(a.Path)
		}
	}
	logs := filepath.Join(cp.ArtifactsDir, "logs")
	ents, _ := os.ReadDir(logs)
	for _, e := range ents {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() && now.Sub(info.ModTime()) > cp.KeepLogs {
			os.Remove(filepath.Join(logs, e.Name()))
		}
	}
}
