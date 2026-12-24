//go:build linux && amd64

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/selfcare"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// The probe is run as a process of its own, and every system call it makes is
// watched, so a dial from anywhere in the program is seen however it is made.

const childVar = "KARMAX_TEST_PROBE_CHILD"

// TestProbeChild is the process the tests below watch.
func TestProbeChild(t *testing.T) {
	switch os.Getenv(childVar) {
	case "":
		t.Skip("run by the tests of karmax probe")
	case "dial":
		// Proves the watching works: documentation addresses, never answered.
		d := net.Dialer{Timeout: 100 * time.Millisecond}
		if c, err := d.Dial("tcp", "192.0.2.1:9"); err == nil {
			c.Close()
		}
		if c, err := net.ListenPacket("udp", "127.0.0.1:0"); err == nil {
			_, _ = c.WriteTo([]byte("x"), &net.UDPAddr{IP: net.ParseIP("198.51.100.7"), Port: 9})
			c.Close()
		}
		if c, err := d.Dial("tcp", "127.0.0.1:9"); err == nil {
			c.Close()
		}
		return
	}
	root := newRootCmd()
	root.SetArgs(strings.Split(os.Getenv("KARMAX_TEST_PROBE_ARGS"), "\n"))
	if err := root.Execute(); err != nil {
		fmt.Println("probe failed:", err)
		os.Exit(3)
	}
}

// watched runs this test binary as mode under ptrace and returns the addresses
// it sent to, what it printed and how it exited.
func watched(t *testing.T, mode string, args []string, env ...string) (dialled []string, out string, code int) {
	t.Helper()
	runtime.LockOSThread() // a tracer is a thread, not a process
	defer runtime.UnlockOSThread()
	var buf bytes.Buffer
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestProbeChild$", "-test.v")
	cmd.Env = append([]string{childVar + "=" + mode, "KARMAX_TEST_PROBE_ARGS=" + strings.Join(args, "\n"),
		"PATH=" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir()}, env...)
	cmd.Stdout, cmd.Stderr = pw, pw
	cmd.SysProcAttr = &syscall.SysProcAttr{Ptrace: true}
	if err := cmd.Start(); err != nil {
		t.Skipf("this machine does not allow tracing: %v", err)
	}
	pw.Close()
	read := make(chan struct{})
	go func() { _, _ = buf.ReadFrom(pr); close(read) }()

	pid := cmd.Process.Pid
	var ws syscall.WaitStatus
	if _, err := syscall.Wait4(pid, &ws, 0, nil); err != nil {
		t.Fatal(err)
	}
	const exitKill = 0x100000
	opts := syscall.PTRACE_O_TRACESYSGOOD | syscall.PTRACE_O_TRACECLONE | syscall.PTRACE_O_TRACEFORK | syscall.PTRACE_O_TRACEVFORK | exitKill
	if err := syscall.PtraceSetOptions(pid, opts); err != nil {
		t.Fatal(err)
	}
	inCall := map[int]bool{}
	next := func(tid int, sig int) { _ = syscall.PtraceSyscall(tid, sig) }
	next(pid, 0)
	for {
		tid, err := syscall.Wait4(-1, &ws, syscall.WALL, nil)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			t.Fatalf("wait: %v", err)
		}
		if ws.Exited() || ws.Signaled() {
			if tid == pid {
				code = ws.ExitStatus()
				break
			}
			continue
		}
		sig := ws.StopSignal()
		switch {
		case sig == syscall.SIGTRAP|0x80:
			inCall[tid] = !inCall[tid]
			if inCall[tid] {
				dialled = append(dialled, outbound(tid)...)
			}
			next(tid, 0)
		case sig == syscall.SIGTRAP, sig == syscall.SIGSTOP:
			next(tid, 0)
		default:
			next(tid, int(sig))
		}
	}
	<-read
	return dialled, buf.String(), code
}

// outbound is the address a call is about to send to, unless it is loopback.
func outbound(tid int) []string {
	var regs syscall.PtraceRegs
	if err := syscall.PtraceGetRegs(tid, &regs); err != nil {
		return nil
	}
	word := func(at uint64) uint64 {
		b := make([]byte, 8)
		_, _ = syscall.PtracePeekData(tid, uintptr(at), b)
		return binary.LittleEndian.Uint64(b)
	}
	var at, size uint64
	switch regs.Orig_rax {
	case syscall.SYS_CONNECT:
		at, size = regs.Rsi, regs.Rdx
	case syscall.SYS_SENDTO:
		at, size = regs.R8, regs.R9
	case syscall.SYS_SENDMSG, 307: // sendmmsg starts with a msghdr too
		at, size = word(regs.Rsi), word(regs.Rsi+8)&0xffffffff
	case 425: // io_uring_setup could send without a call to watch
		return []string{"io_uring"}
	default:
		return nil
	}
	if at == 0 || size < 8 {
		return nil
	}
	b := make([]byte, min(size, 28))
	if _, err := syscall.PtracePeekData(tid, uintptr(at), b); err != nil {
		return []string{"an address that could not be read"}
	}
	var ip net.IP
	switch binary.LittleEndian.Uint16(b) {
	case syscall.AF_INET:
		ip = net.IP(b[4:8])
	case syscall.AF_INET6:
		if len(b) < 24 {
			return []string{"a short address"}
		}
		ip = net.IP(b[8:24])
	default:
		return nil // a local socket
	}
	if ip.IsLoopback() {
		return nil
	}
	return []string{fmt.Sprintf("%s port %d", ip, binary.BigEndian.Uint16(b[2:4]))}
}

func TestTheWatcherSeesADial(t *testing.T) {
	got, out, code := watched(t, "dial", nil)
	if code != 0 || len(got) != 2 || !strings.HasPrefix(got[0], "192.0.2.1 ") || !strings.HasPrefix(got[1], "198.51.100.7 ") {
		t.Errorf("saw %q (exit %d)\n%s", got, code, out)
	}
}

// busyInstall is a data directory as a running daemon leaves it: a task being
// worked on, an outbox full of what GitLoom has not had, channels and
// services configured at addresses that must never be asked.
func busyInstall(t *testing.T) (cfg, db string) {
	t.Helper()
	dir := t.TempDir()
	db = filepath.Join(dir, "karmax.db")
	st, err := store.New(db, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	task, err := st.CreateTask(store.Task{AgentID: "main", Title: "t", Goal: "g"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE tasks SET status = 'running', next_action_at = ? WHERE id = ?`, time.Now().Add(-time.Hour), task.ID); err != nil {
		t.Fatal(err)
	}
	e := work.New(st, work.Options{Mode: work.On})
	for i := 0; i < 30; i++ {
		if _, err := e.Create(t.Context(), work.Event{ID: fmt.Sprint("e", i), Title: "x", Refs: []work.Ref{{Kind: work.RefTask, Key: fmt.Sprint(i)}},
			Arrival: work.Arrival{Accounts: []string{work.AccountKey("test", "one")}}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.StartAgentTurn(store.AgentTurn{ID: "turn", AgentID: "main", EventID: "ev", Attempt: 1}); err != nil {
		t.Fatal(err)
	}
	cfg = filepath.Join(dir, "karmax.yaml")
	if err := os.WriteFile(cfg, []byte(`karmax:
  data_dir: `+dir+`
api:
  enabled: true
  host: 0.0.0.0
  port: ${KARMAX_TEST_PORT}
agents:
  - id: ${KARMAX_TEST_AGENT}
    name: Main
    triggers:
      run_on_start: true
comms:
  channels:
    - id: chat
      type: slack
      token: xoxb-not-a-token
      agent_id: ${KARMAX_TEST_AGENT}
      settings:
        app_token: xapp-not-a-token
reflex:
  enabled: true
  api_key: not-a-key
  base_url: http://192.0.2.10:8080
`), 0o600); err != nil {
		t.Fatal(err)
	}
	return cfg, db
}

func fileHash(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func TestTheProbeAnswersAndCallsNobody(t *testing.T) {
	cfg, db := busyInstall(t)
	const install = "0123456789abcdef01234567"
	if err := os.WriteFile(filepath.Join(filepath.Dir(cfg), ".install-id"), []byte(install+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	was := waiting(t, db)
	before := fileHash(t, db)
	wal := fileHash(t, db+"-wal")
	tmp := t.TempDir()
	got, out, code := watched(t, "probe", []string{"probe", "--config", cfg, "--database", db},
		"HOME="+filepath.Dir(cfg), "TMPDIR="+tmp,
		// Everything the daemon's environment would have said.
		"GITLOOM_BASE_URL=http://192.0.2.11", "GITLOOM_API_KEY=not-a-key", "KARMAX_DB_URL=postgres://192.0.2.12/karmax",
		"KARMAX_WORK=on", "KARMAX_SELFCHECK=1", "HTTP_PROXY=http://192.0.2.13:3128", "ANTHROPIC_BASE_URL=http://192.0.2.14")
	if code != 0 || !strings.Contains(out, "probe ok") {
		t.Fatalf("exit %d\n%s", code, out)
	}
	if len(got) != 0 {
		t.Errorf("it sent to %q", got)
	}
	if strings.Contains(out, "schema changed") {
		t.Error("a database of this very build needs no new schema")
	}
	if strings.Contains(out, install) || !strings.Contains(out, "install ") {
		t.Errorf("it ran under the id of the install it was copied from:\n%s", out)
	}
	if fileHash(t, db) != before || fileHash(t, db+"-wal") != wal {
		t.Error("the database in use was changed")
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if after := waiting(t, db); after != was {
		t.Errorf("waiting work went from %v to %v", was, after)
	}
}

// waiting counts what a daemon started on this database would go on with:
// running tasks, running turns, and the outbox.
func waiting(t *testing.T, db string) (n [3]int) {
	t.Helper()
	st, err := store.New(db, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for i, q := range []string{
		"SELECT COUNT(*) FROM tasks WHERE status = 'running'",
		"SELECT COUNT(*) FROM agent_turns WHERE status = 'running'",
		"SELECT COUNT(*) FROM state_outbox WHERE status = 'pending' AND attempts = 0",
	} {
		if err := st.DB().QueryRow(q).Scan(&n[i]); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		if n[i] == 0 {
			t.Fatalf("nothing is waiting, so the test proves nothing: %s", q)
		}
	}
	return n
}

func TestTheProbeFailsOnWhatWouldNotStart(t *testing.T) {
	cfg, db := busyInstall(t)
	bad := filepath.Join(t.TempDir(), "bad.yaml")
	if err := os.WriteFile(bad, []byte("agents:\n  - name: nobody\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	garbage := filepath.Join(t.TempDir(), "garbage.db")
	if err := os.WriteFile(garbage, bytes.Repeat([]byte("not a database "), 1000), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct{ cfg, db, says string }{
		"a config that does not check": {bad, db, "config"},
		"a database that is not one":   {cfg, garbage, "database"},
		"no database":                  {cfg, filepath.Join(t.TempDir(), "none.db"), "database"},
		"a database on a server":       {cfg, "postgres://192.0.2.12/karmax", "SQLite"},
	} {
		got, out, code := watched(t, "probe", []string{"probe", "--config", tc.cfg, "--database", tc.db}, "HOME="+t.TempDir())
		if code == 0 || !strings.Contains(out, tc.says) {
			t.Errorf("%s: exit %d\n%s", name, code, out)
		}
		if len(got) != 0 {
			t.Errorf("%s: it sent to %q", name, got)
		}
	}
	if _, err := os.Stat(filepath.Join(t.TempDir(), "none.db")); err == nil {
		t.Error("a missing database was created")
	}
}

// A new migration is said, so that whoever ships it keeps the database first.
func TestTheProbeSaysWhenTheSchemaChanges(t *testing.T) {
	cfg, db := busyInstall(t)
	st, err := store.New(db, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec("DROP TABLE selfcare_rows"); err != nil {
		t.Fatal(err)
	}
	st.Close()
	_, out, code := watched(t, "probe", []string{"probe", "--config", cfg, "--database", db}, "HOME="+t.TempDir())
	if code != 0 || !strings.Contains(out, "schema changed\n") {
		t.Errorf("exit %d\n%s", code, out)
	}
}

func TestAProbeThatHangsOrWasKilledLeavesNoCopy(t *testing.T) {
	cfg, db := busyInstall(t)
	tmp := t.TempDir()
	stale, recent := filepath.Join(tmp, probeDir+"old"), filepath.Join(tmp, probeDir+"now")
	for _, dir := range []string{stale, recent} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(stale, time.Time{}, time.Now().Add(-25*time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, out, code := watched(t, "probe", []string{"probe", "--config", cfg, "--database", db, "--timeout", "1ns"}, "TMPDIR="+tmp)
	if code == 0 || !strings.Contains(out, "did not finish") {
		t.Errorf("exit %d\n%s", code, out)
	}
	left, _ := os.ReadDir(tmp)
	if len(left) != 1 || left[0].Name() != filepath.Base(recent) {
		t.Errorf("left %v", left)
	}
}

func TestADatabaseIsKeptOnlyWhereThereIsRoom(t *testing.T) {
	_, db := busyInstall(t)
	file := filepath.Join(t.TempDir(), "kept.db")
	if err := backupDatabase(db, file); err != nil {
		t.Fatal(err)
	}
	if waiting(t, file) != waiting(t, db) {
		t.Error("the copy differs")
	}
	if err := backupDatabase(db, file); err == nil {
		t.Error("wrote over a copy")
	}
	// As large as a disk, without using it.
	big := filepath.Join(t.TempDir(), "big.db")
	if err := os.WriteFile(big, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, 1<<43); err != nil {
		t.Skip("no sparse files here: ", err)
	}
	if err := backupDatabase(big, filepath.Join(t.TempDir(), "no.db")); err == nil || !strings.Contains(err.Error(), "MB are free") {
		t.Errorf("no room: %v", err)
	}
}

func TestTheShipAsksThisBinaryForTheApproval(t *testing.T) {
	cfg, db := busyInstall(t)
	rev := strings.Repeat("a1", 20)
	token := "KARMAX_API_TOKEN=t"
	ask := func() (string, int) {
		_, out, code := watched(t, "probe", []string{"selfcare", "approved", rev, "--config", cfg}, "KARMAX_DB_URL="+db, "HOME="+t.TempDir(),
			"KARMAX_TEST_AGENT=main", "KARMAX_TEST_PORT=1", token)
		return out, code
	}
	if out, code := ask(); code == 0 {
		t.Fatalf("approved by nobody:\n%s", out)
	}
	st, err := store.New(db, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.CreateProposal(store.StoredProposal{ID: "p", AgentID: "main", Kind: selfcare.ShipApproval, Title: "t", ProposedAction: "karmax-ship ship " + rev, Status: "pending"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DecideProposalIfPending("p", "approved", "", ""); err != nil {
		t.Fatal(err)
	}
	if out, code := ask(); code != 0 || !regexp.MustCompile(`(?m)^\d{13}$`).MatchString(out) {
		t.Errorf("exit %d\n%s", code, out)
	}
	token = "KARMAX_API_TOKEN="
	if out, code := ask(); code == 0 {
		t.Errorf("an API that anybody may call proves nothing\n%s", out)
	}
}

func TestWhatTheShipHooksAskThisBinary(t *testing.T) {
	cfg, db := busyInstall(t)
	st, err := store.New(db, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	running, err := st.RunningNow()
	if err != nil || running == 0 {
		t.Fatalf("%d run, %v", running, err)
	}
	pending := func() (n int) {
		if err := st.WorkRead(func(tx *store.WorkTx) (err error) {
			n, _, _, err = tx.StateCounts()
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := pending()
	put := func(key string) {
		if err := st.WorkTx(func(tx *store.WorkTx) error {
			return tx.QueueState(store.StateRow{Key: key, Boundary: "b", Rev: 1, Value: "{}", WriteID: key, WrittenAt: 1})
		}); err != nil {
			t.Fatal(err)
		}
	}
	put("work/a")
	put("work/b")
	dir := t.TempDir()
	ask := func(args ...string) (string, int) {
		_, out, code := watched(t, "probe", append(append([]string{"selfcare"}, args...), "--config", cfg), "KARMAX_DB_URL="+db, "HOME="+t.TempDir(),
			"KARMAX_TEST_AGENT=main", "KARMAX_TEST_PORT=1")
		return out, code
	}
	for what, want := range map[string]int{"running": running, "outbox": before + 2} {
		if out, code := ask(what); code != 0 || !regexp.MustCompile(fmt.Sprintf(`(?m)^%d$`, want)).MatchString(out) {
			t.Errorf("%s: want %d, exit %d\n%s", what, want, code, out)
		}
	}
	if out, code := ask("export", dir); code != 0 {
		t.Fatalf("exit %d\n%s", code, out)
	}
	b, err := os.ReadFile(filepath.Join(dir, "state-outbox.jsonl"))
	if err != nil || strings.Count(string(b), "\n") != before+2 || !strings.Contains(string(b), "work/b") {
		t.Errorf("exported %d lines, want %d; %v", strings.Count(string(b), "\n"), before+2, err)
	}
}
