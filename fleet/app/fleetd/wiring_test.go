package fleetd

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const wiringConfig = "FLEETD_TEST_WIRING"

// A lead that reads a task back over the API is recorded in the ledger by fleetd as run wires it, with every layer that
// is on by default around the daemon.
func TestALeadsResultIsRecordedByTheRealFleetd(t *testing.T) {
	if cfg := os.Getenv(wiringConfig); cfg != "" { // the child: fleetd itself
		if err := run(cfg, false); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Parallel()
	dir := t.TempDir()
	state, token := filepath.Join(dir, "state"), strings.Repeat("a1", 20)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	cfg := filepath.Join(dir, "fleet.yaml")
	for file, text := range map[string]string{
		cfg: fmt.Sprintf(`home: %s
state_dir: %s
env_file: %s
listen: %s
token_env: FULL
quota_probe: -1s
karmax: {notify: false}
desk: {socket: fleetd-wiring-%d}
hosts: {pc2: {exec: ["false"]}}
orchestrator: {host: pc2, token_env: O}
slots: 1
agents: {agent-03: {host: pc2, token_env: T3}}
`, dir, state, filepath.Join(dir, "env"), addr, os.Getpid()),
		filepath.Join(dir, "env"):                "FULL=" + strings.Repeat("f0", 20) + "\n",
		filepath.Join(state, "leads/shop.token"): token + "\n",
	} {
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := ledger.Open(filepath.Join(state, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	for _, err := range []error{
		db.PutProject(ledger.Project{ID: "shop", Repo: "shop", PlanPath: "plan.yaml", Base: "main", Lead: "lead-shop", State: ledger.ProjectActive, Created: now, Updated: now}),
		db.OpenTask("T1", "agent-03", "lead-shop", now),
		db.SetTaskPlan("T1", "shop", "", ""),
		db.AddRelay(ledger.Relay{From: "agent-03", To: "lead-shop", Task: "T1", Text: "finished", At: now, Delivered: true}),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}

	c := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$")
	c.Env = append(os.Environ(), wiringConfig+"="+cfg, "HOME="+dir)
	var log strings.Builder
	c.Stdout, c.Stderr = &log, &log
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- c.Wait() }()
	stopped := false
	stop := func() {
		if stopped {
			return
		}
		stopped = true
		c.Process.Signal(syscall.SIGTERM)
		select {
		case <-ended:
		case <-time.After(20 * time.Second):
			c.Process.Kill()
			<-ended
		}
	}
	defer stop()

	var code int
	var body []byte
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		req, _ := http.NewRequest("GET", "http://"+addr+"/v1/tasks/T1", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			continue // not up yet
		}
		code = r.StatusCode
		body, _ = io.ReadAll(r.Body)
		r.Body.Close()
		break
	}
	seen, err := db.Cursor("T1", "result:shop")
	if err != nil {
		t.Fatal(err)
	}
	if code != http.StatusOK || seen == 0 {
		stop()
		t.Errorf("answer %d %s, read up to message %d; fleetd said:\n%s", code, body, seen, log.String())
	}
}
