package daemon

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// A job's secrets come through JobSecretEnv, and the file the job's wrapper sources gives back each value exactly:
// a value that looks like shell runs nothing.
func TestAJobsEnvFileIsSourcedAsItsSecretsExactly(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	assignAs(t, f, "agent-03", "T1", "operator")
	value := `p@$(touch pwned)$HOME${X}"it's"\ ` + "`id`  #x"
	putSecret(t, f, "shell", value)
	_ = f.SecretGrant("shell", "T1", "", "operator", 0, t0)
	env, err := f.jobEnvFile(context.Background(), ledger.Job{ID: "job-1", Task: "T1", Agent: "agent-03", Secrets: []string{"V=shell"}})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "job.env")
	if err := os.WriteFile(file, env, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", `set -a; . "$1"; set +a; printf %s "$V"`, "sh", file)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil || string(out) != value {
		t.Fatalf("the job reads %q, %v; want %q", out, err, value)
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Fatal("a secret's value ran as shell")
	}
	if rs, _ := f.SecretAudit("shell", t0.Add(-1)); len(rs) != 1 || rs[0].Via != "job" || rs[0].Job != "job-1" {
		t.Fatalf("the release was not logged: %+v", rs)
	}

	// The job's task must be its agent's open task when it starts.
	if _, err := f.jobEnvFile(context.Background(), ledger.Job{ID: "job-2", Task: "T0", Agent: "agent-03", Secrets: []string{"V=shell"}}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a job of another task got its secrets: %v", err)
	}
	if env, err := f.jobEnvFile(context.Background(), ledger.Job{ID: "job-3", Task: "T1", Agent: "agent-03"}); env != nil || err != nil {
		t.Fatalf("a job with no secrets: %q %v", env, err)
	}
}
