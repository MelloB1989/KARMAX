//go:build !windows

package builtin

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
)

// A durable delegation leaves no files behind once it is announced.
func TestADurableDelegationCleansUpOnceAnnounced(t *testing.T) {
	fakeClaudeHarness(t)
	tool, _ := newSessionKeyTestTool(t)
	tool.DataDir = t.TempDir()
	events := published(tool)
	res, err := tool.Execute(t.Context(), map[string]any{"prompt": "Write the report", "background": true})
	if err != nil || res.IsError {
		t.Fatalf("execute: %v %v", err, res.Error)
	}
	jobID, _ := res.Output.(map[string]any)["job_id"].(string)
	evt := waitEvent(t, events)
	if evt.Payload["status"] != "completed" {
		t.Fatalf("announced %v", evt.Payload)
	}
	d := tool.durableRunFor(jobID)
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(d.path(".out")); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("the run's files were left behind")
}

// A delegation that finished while the daemon was down (its exit status on
// disk) is announced from its files after the restart, never run again.
func TestADelegationThatFinishedWhileTheDaemonWasDownIsAnnouncedNotRerun(t *testing.T) {
	_, logPath := fakeClaudeHarness(t)
	tool, wd := newSessionKeyTestTool(t)
	tool.DataDir = t.TempDir()
	events := published(tool)
	jobID, _ := crashedDelegation(t, tool, wd)
	d := tool.durableRunFor(jobID)
	_ = os.WriteFile(d.path(".out"), []byte("deck written to deck.pdf"), 0o600)
	_ = os.WriteFile(d.path(".exit"), []byte("0\n"), 0o600)

	if n := ResumeDelegations(*tool); n != 1 {
		t.Fatalf("handled %d, want 1", n)
	}
	evt := waitEvent(t, events)
	if evt.ID != DelegationEventID(jobID) || evt.Payload["output"] != "deck written to deck.pdf" || evt.Payload["status"] != "completed" {
		t.Errorf("announced %q %v", evt.ID, evt.Payload)
	}
	if got := invocations(t, logPath); len(got) != 0 {
		t.Errorf("the CLI ran again: %v", got)
	}
}

// A delegation whose process outlived the daemon is adopted: waited on, then
// announced once, with no second process started.
func TestADelegationStillRunningAfterARestartIsAdoptedNotDuplicated(t *testing.T) {
	adoptPoll = 50 * time.Millisecond
	_, logPath := fakeClaudeHarness(t)
	tool, wd := newSessionKeyTestTool(t)
	tool.DataDir = t.TempDir()
	events := published(tool)
	jobID, _ := crashedDelegation(t, tool, wd)
	d := tool.durableRunFor(jobID)

	// The orphan: the wrapper around a "claude" that takes a moment, in its
	// own process group, started by a daemon that has since died.
	out, _ := os.Create(d.path(".out"))
	cmd := exec.Command("/bin/sh", "-c", durableWrapper, "sh", "/bin/sh", "-c", "sleep 0.6; echo finished after the restart")
	cmd.Env = append(os.Environ(), "KARMAX_DURABLE_EXIT="+d.path(".exit"))
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = cmd.Wait(); out.Close() }()
	_ = os.WriteFile(d.path(".pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600)

	if state, _ := d.state(); state != durableRunning {
		t.Fatalf("state = %v, want running", state)
	}
	if n := ResumeDelegations(*tool); n != 1 {
		t.Fatalf("handled %d, want 1", n)
	}
	evt := waitEvent(t, events)
	if evt.Payload["status"] != "completed" || evt.Payload["output"] != "finished after the restart\n" {
		t.Errorf("announced %v", evt.Payload)
	}
	if got := invocations(t, logPath); len(got) != 0 {
		t.Errorf("a second claude was started: %v", got)
	}
	row, _, _ := tool.Store.GetTask(delegationRowID(jobID))
	for i := 0; i < 50 && row.Status != store.TaskDone; i++ {
		time.Sleep(20 * time.Millisecond)
		row, _, _ = tool.Store.GetTask(delegationRowID(jobID))
	}
	if row.Status != store.TaskDone {
		t.Errorf("row %q, want done", row.Status)
	}
}

// One whose process died without recording an end is resumed as before.
func TestADelegationKilledWithoutAnEndIsResumed(t *testing.T) {
	_, logPath := fakeClaudeHarness(t)
	tool, wd := newSessionKeyTestTool(t)
	tool.DataDir = t.TempDir()
	events := published(tool)
	jobID, sid := crashedDelegation(t, tool, wd)
	d := tool.durableRunFor(jobID)
	_ = os.WriteFile(d.path(".pid"), []byte("999999"), 0o600) // long gone
	_ = os.WriteFile(filepath.Join(d.dir, jobID+".out"), []byte("half"), 0o600)

	ResumeDelegations(*tool)
	waitEvent(t, events)
	if got := invocations(t, logPath); len(got) != 1 || got[0] != "new "+sid {
		t.Errorf("CLI calls = %v, want the work started again under its id", got)
	}
}
