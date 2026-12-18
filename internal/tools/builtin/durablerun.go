package builtin

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/tools"
)

// Background delegations outlive the daemon.
//
// A delegation's `claude` runs in a process group of its own, so a daemon
// restart (deploy, kickstart, crash) does not stop it. What used to die was
// the daemon's end of it: the output pipe (the child got SIGPIPE on its next
// write) and the goroutine waiting to announce it — and the restart then
// resumed the job, so for a while two processes did the same work.
//
// A durable run instead writes everything the process says to
// <DataDir>/delegations/<job>.out, its group's leader pid to <job>.pid, and,
// through a /bin/sh wrapper that outlives the daemon too, its exit status to
// <job>.exit once it ends. After a restart a delegation is:
//
//   - finished (an exit file): announced from its files, never run again;
//   - still running (its group alive): adopted — waited on, then announced;
//   - gone without an exit file (killed with the machine): resumed in its
//     own session, as before.

type durableRunKey struct{}

// durableRun names the files of one delegation's run.
type durableRun struct{ dir, job string }

func (d durableRun) path(ext string) string { return filepath.Join(d.dir, d.job+ext) }

func withDurableRun(ctx context.Context, d *durableRun) context.Context {
	if d == nil {
		return ctx
	}
	return context.WithValue(ctx, durableRunKey{}, d)
}

func durableRunFrom(ctx context.Context) *durableRun {
	d, _ := ctx.Value(durableRunKey{}).(*durableRun)
	return d
}

// durableRunFor is the delegation's run files, nil when the tool has no
// data directory to keep them in.
func (t *ClaudeCodeTool) durableRunFor(jobID string) *durableRun {
	if strings.TrimSpace(t.DataDir) == "" || jobID == "" {
		return nil
	}
	dir := filepath.Join(t.DataDir, "delegations")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil
	}
	return &durableRun{dir: dir, job: jobID}
}

// durableWrapper runs the command given as its arguments and records its
// exit status, atomically, in $KARMAX_DURABLE_EXIT.
const durableWrapper = `"$@"; s=$?; printf '%s\n' "$s" > "$KARMAX_DURABLE_EXIT.tmp" && mv -f "$KARMAX_DURABLE_EXIT.tmp" "$KARMAX_DURABLE_EXIT"; exit $s`

// command builds the durable form of `claude args...`: the wrapper, its
// output in the run's file. The caller sets Env, Dir and the process group.
func (d *durableRun) command(ctx context.Context, args []string) (*exec.Cmd, *os.File, error) {
	bin, err := exec.LookPath("claude")
	if err != nil {
		return nil, nil, err
	}
	for _, ext := range []string{".exit", ".exit.tmp", ".pid"} {
		_ = os.Remove(d.path(ext))
	}
	out, err := os.OpenFile(d.path(".out"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.CommandContext(ctx, "/bin/sh", append([]string{"-c", durableWrapper, "sh", bin}, args...)...)
	cmd.Stdout, cmd.Stderr = out, out
	return cmd, out, nil
}

// run starts cmd, records its pid, waits for it and returns its output.
func (d *durableRun) run(cmd *exec.Cmd, out *os.File) ([]byte, error) {
	cmd.Env = append(cmd.Env, "KARMAX_DURABLE_EXIT="+d.path(".exit"))
	if err := cmd.Start(); err != nil {
		out.Close()
		return nil, err
	}
	_ = os.WriteFile(d.path(".pid"), []byte(strconv.Itoa(cmd.Process.Pid)+"\n"), 0o600)
	err := cmd.Wait()
	out.Close()
	b, _ := os.ReadFile(d.path(".out"))
	return b, err
}

// durableState is what a delegation's files say after a restart.
type durableState int

const (
	durableNone     durableState = iota // no run on record, or it died with nothing recorded
	durableRunning                      // its process group is alive
	durableFinished                     // it ended and recorded its exit status
)

func (d *durableRun) state() (durableState, int) {
	if _, err := os.Stat(d.path(".exit")); err == nil {
		return durableFinished, 0
	}
	b, err := os.ReadFile(d.path(".pid"))
	if err != nil {
		return durableNone, 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if groupAlive(pid) {
		return durableRunning, pid
	}
	// It may have ended between the two reads.
	if _, err := os.Stat(d.path(".exit")); err == nil {
		return durableFinished, 0
	}
	return durableNone, 0
}

// result is a finished run as run() would have returned it.
func (d *durableRun) result(sessionID string) (tools.ToolResult, error) {
	raw, _ := os.ReadFile(d.path(".exit"))
	code, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		return tools.ToolResult{}, fmt.Errorf("delegation %s: unreadable exit status %q", d.job, strings.TrimSpace(string(raw)))
	}
	out, _ := os.ReadFile(d.path(".out"))
	res := map[string]any{"session_id": sessionID, "output": string(out), "status": "completed", "adopted": true}
	if code != 0 {
		res["status"] = "failed"
		return tools.ToolResult{IsError: true, Error: truncate(string(out), 2000), Output: res}, nil
	}
	return tools.SuccessResult(res), nil
}

// wait waits for an adopted run's group to end, ending it at deadline.
func (d *durableRun) wait(pid int, deadline time.Time, poll time.Duration) {
	for groupAlive(pid) {
		if !deadline.IsZero() && time.Now().After(deadline) {
			killGroup(pid, 5*time.Second)
			return
		}
		time.Sleep(poll)
	}
}

// startedAt is when the run began, from its pid file.
func (d *durableRun) startedAt() time.Time {
	st, err := os.Stat(d.path(".pid"))
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
}

// clean removes a delegation's files once it has been announced.
func (d *durableRun) clean() {
	if d == nil {
		return
	}
	for _, ext := range []string{".out", ".exit", ".exit.tmp", ".pid"} {
		_ = os.Remove(d.path(ext))
	}
}
