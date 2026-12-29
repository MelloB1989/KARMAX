package daemon

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// TaskAgent is a task's ledger row; ErrNoTask when the ledger has never
// heard of it.
func (f *Fleet) TaskAgent(task string) (*ledger.Task, error) {
	t, err := f.db.Task(task)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("%w %s", ErrNoTask, task)
	}
	return t, err
}

// TaskResult is everything a caller reads back about a task: the row, whether
// it is open, the conversation filed under it (brief, reports, follow-ups) and the commits on its branch.
type TaskResult struct {
	Task         ledger.Task    `json:"task"`
	State        string         `json:"state"` // open | closed
	Reports      []ledger.Relay `json:"reports"`
	Commits      []string       `json:"commits"`
	Ahead        int            `json:"ahead"`
	CommitsError string         `json:"commits_error,omitempty"`
	Stale        string         `json:"stale,omitempty"` // links.go: the branch in its host's checkout is not canonical's
	// Skills is nil when the task was given none and its session was not read yet (skillsused.go).
	Skills *fleetapi.TaskSkills `json:"skills,omitempty"`
}

// Result reads a task back. Commits come from git on fleetd's host, when the
// task has both a repo and a branch; a git failure is a note, not an error.
func (f *Fleet) Result(task string) (TaskResult, error) {
	t, err := f.TaskAgent(task)
	if err != nil {
		return TaskResult{}, err
	}
	reports, err := f.db.TaskThread(task)
	if err != nil {
		return TaskResult{}, err
	}
	if reports == nil {
		reports = []ledger.Relay{}
	}
	r := TaskResult{Task: *t, State: "open", Reports: reports, Commits: []string{}}
	if !t.Closed.IsZero() {
		r.State = "closed"
	}
	if t.Repo != "" && t.Branch != "" {
		r.Commits, r.CommitsError = f.commits(t.Repo, t.Branch)
		r.Ahead = len(r.Commits)
		r.Stale = f.staleTip(t.Repo, t.Branch, t.Agent)
	}
	if r.Skills, err = f.skillsOf(task); err != nil {
		return TaskResult{}, err
	}
	return r, nil
}

func (f *Fleet) commits(repo, branch string) ([]string, string) {
	if strings.Contains(repo, "..") || filepath.IsAbs(repo) || strings.HasPrefix(repo, "/") {
		return []string{}, fmt.Sprintf("repo %q is not a path under the code root", repo)
	}
	if safegit.CheckBranch(branch) != nil {
		return []string{}, fmt.Sprintf("branch %q is not a branch name", branch)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := f.git(ctx, filepath.Join(f.cfg.Code, repo), "log", "--format=%h %s", "--end-of-options", "main.."+branch)
	if err != nil {
		return []string{}, err.Error()
	}
	commits := []string{}
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			commits = append(commits, l)
		}
	}
	return commits, ""
}

// runGit runs git in dir and returns its stdout; stderr goes only into the error.
func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	return runGitEnv(ctx, dir, nil, args...)
}

// runGitEnv is runGit with env over safegit's.
func runGitEnv(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	cmd, err := gitCommand(ctx, dir, env, args...)
	if err != nil {
		return "", err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr // apart: -z output is read as it is
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", gitVerb(args), err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// gitCommand is the git runGitEnv runs.
func gitCommand(ctx context.Context, dir string, env []string, args ...string) (*exec.Cmd, error) {
	return safegit.Command(ctx, dir, append(onlyProtocol(args), env...), args...)
}

// onlyProtocol is the transport a command that names one (-c protocol.<name>.allow=always: the merge pipeline's push
// and fetches) may use, and no other.
func onlyProtocol(args []string) []string {
	for i := 0; i+1 < len(args) && args[i] == "-c"; i += 2 {
		if p, ok := strings.CutPrefix(args[i+1], "protocol."); ok {
			if name, ok := strings.CutSuffix(p, ".allow=always"); ok && name != "" && !strings.ContainsAny(name, ":=.") {
				return []string{"GIT_ALLOW_PROTOCOL=" + name}
			}
		}
	}
	return nil
}

// gitVerb is git's subcommand, past any -c settings.
func gitVerb(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "-c" {
			i++
			continue
		}
		return args[i]
	}
	return ""
}
