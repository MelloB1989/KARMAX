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
	"mime"
	"os"
	"path/filepath"
	"slices"
	"strings"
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

// JobLog is a job's log from byte offset after, at most 1 MiB of it,
// secrets redacted, and the offset to ask from next. viewer is the agent
// asking, "" for the full scope and the console.
func (f *Fleet) JobLog(id, viewer string, after int64) (string, int64, error) {
	if err := f.MayReadJob(id, viewer); err != nil {
		return "", after, err
	}
	lf, err := os.Open(f.jobLogPath(id))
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
	if _, err := lf.Seek(after, io.SeekStart); err != nil {
		return "", after, err
	}
	b, err := io.ReadAll(io.LimitReader(lf, 1<<20))
	if err != nil {
		return "", after, err
	}
	return f.redactSecrets(string(b)), after + int64(len(b)), nil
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
// compute.max_artifact_bytes is dropped.
func (f *Fleet) collectArtifacts(ctx context.Context, j ledger.Job, h sched.Host, sc sched.Config) {
	if len(j.Artifacts) == 0 {
		return
	}
	dest := filepath.Join(f.artifactDir(j.Project, j.Task), j.ID)
	if err := f.sched.hosts.Fetch(ctx, h, sc, j.ID, dest); err != nil {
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
	project, err := f.db.TaskProject(task)
	if err != nil {
		return nil, err
	}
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
	dir := filepath.Join(f.artifactDir(project, task), "added")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	p := filepath.Join(dir, fmt.Sprintf("%d-%s", now.UnixNano(), name))
	out, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	limit := f.cfg.Compute.MaxArtifactBytes
	n, err := io.Copy(out, io.LimitReader(r, limit+1))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > limit {
		err = fmt.Errorf("the file is past max_artifact_bytes %d", limit)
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
