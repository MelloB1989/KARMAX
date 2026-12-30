package daemon

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

type entry struct {
	name, link string
	typ        byte
	body       string
}

func tarOf(t *testing.T, es ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range es {
		h := &tar.Header{Name: e.name, Linkname: e.link, Typeflag: e.typ, Mode: 0o644, Size: int64(len(e.body))}
		if e.typ != tar.TypeReg {
			h.Size = 0
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if e.typ == tar.TypeReg {
			tw.Write([]byte(e.body))
		}
	}
	tw.Close()
	return buf.Bytes()
}

func TestUntarRefusesWhatWouldLeaveItsRoot(t *testing.T) {
	t.Parallel()
	outside := t.TempDir()
	for name, tc := range map[string]struct {
		es  []entry
		lim untarLimits
	}{
		"symlink then a file through it": {es: []entry{{name: "evil", link: outside, typ: tar.TypeSymlink}, {name: "evil/authorized_keys", typ: tar.TypeReg, body: "key"}}},
		"relative symlink out":           {es: []entry{{name: "a/evil", link: "../../x", typ: tar.TypeSymlink}}},
		"file under an inside symlink":   {es: []entry{{name: "d", typ: tar.TypeDir}, {name: "l", link: "d", typ: tar.TypeSymlink}, {name: "l/f", typ: tar.TypeReg, body: "x"}}},
		"absolute name":                  {es: []entry{{name: outside + "/f", typ: tar.TypeReg, body: "x"}}},
		"dot dot":                        {es: []entry{{name: "a/../../f", typ: tar.TypeReg, body: "x"}}},
		"hard link out":                  {es: []entry{{name: "h", link: "../f", typ: tar.TypeLink}}},
		"device":                         {es: []entry{{name: "dev", typ: tar.TypeChar}}},
		"fifo":                           {es: []entry{{name: "fifo", typ: tar.TypeFifo}}},
		"too many bytes":                 {es: []entry{{name: "a", typ: tar.TypeReg, body: "12345"}, {name: "b", typ: tar.TypeReg, body: "67890"}}, lim: untarLimits{MaxBytes: 8}},
		"too many files":                 {es: []entry{{name: "a", typ: tar.TypeReg}, {name: "b", typ: tar.TypeReg}, {name: "c", typ: tar.TypeReg}}, lim: untarLimits{MaxFiles: 2}},
	} {
		dir := t.TempDir()
		if _, err := untar(bytes.NewReader(tarOf(t, tc.es...)), dir, tc.lim); err == nil {
			t.Errorf("%s: taken", name)
		}
		if ents, _ := os.ReadDir(outside); len(ents) != 0 {
			t.Fatalf("%s: wrote outside the root: %v", name, ents)
		}
	}

	dir := t.TempDir()
	u, err := untar(bytes.NewReader(tarOf(t, entry{name: "./", typ: tar.TypeDir}, entry{name: "src/a.go", typ: tar.TypeReg, body: "package a"},
		entry{name: "src/link", link: "a.go", typ: tar.TypeSymlink}, entry{name: "src/hard", link: "src/a.go", typ: tar.TypeLink})), dir, untarLimits{MaxBytes: 100, MaxFiles: 10})
	if err != nil || u.Bytes != 9 {
		t.Fatalf("a good tar: %d %v", u.Bytes, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "src", "link")); err != nil || string(b) != "package a" {
		t.Errorf("link: %q %v", b, err)
	}
}

func TestRealGNUTarOutputUnpacksPaddingAndAll(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("tar"); err != nil {
		t.Skip("no tar here")
	}
	src := t.TempDir()
	os.MkdirAll(filepath.Join(src, "pkg"), 0o755)
	os.WriteFile(filepath.Join(src, "pkg", "x.go"), []byte("package pkg\n"), 0o644)
	os.Symlink("pkg/x.go", filepath.Join(src, "x"))
	// GNU tar pads its output to a 10 KiB record, well past the end marker.
	out, err := exec.Command("tar", "-C", src, "-cf", "-", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	if len(out)%10240 != 0 {
		t.Fatalf("tar wrote %d bytes, not whole records", len(out))
	}
	stage := t.TempDir()
	if _, err := unpack(stage, untarLimits{}, packLocal(context.Background(), []string{"tar", "-C", src, "-cf", "-", "."})); err != nil {
		t.Fatalf("unpack: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(stage, "x")); err != nil || string(b) != "package pkg\n" {
		t.Errorf("unpacked: %q %v", b, err)
	}
}

func TestTheShipKeepsBackSecretsTrackedOrNotAndStaysInItsWorktrees(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git here")
	}
	root := t.TempDir()
	wt := filepath.Join(root, "wt", "shop")
	os.MkdirAll(filepath.Join(wt, ".secrets"), 0o755)
	git := func(args ...string) {
		c := exec.Command("git", append([]string{"-C", wt, "-c", "user.email=ram@example.com", "-c", "user.name=ram"}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	for name, body := range map[string]string{"main.go": "package main", "test.key": "tracked fixture", ".gitignore": "build/\n",
		".env": "TOKEN=x", "id_ed25519": "k", "cert.pem": "c", ".secrets/a": "s", "notes.txt": "n", "build/out": "o",
		"web/.npmrc": "//registry/:_authToken=x", ".aws/credentials": "a", "infra/prod.tfstate.backup": "t", "id_list.go": "package main",
		"vendor/lib/.git/config": "[core]", "vendor/lib/x.go": "package lib"} {
		os.MkdirAll(filepath.Dir(filepath.Join(wt, name)), 0o755)
		os.WriteFile(filepath.Join(wt, name), []byte(body), 0o644)
	}
	git("add", "main.go", "test.key", ".gitignore", "web/.npmrc", "id_list.go")
	git("commit", "-qm", "init")

	stage := t.TempDir()
	u, err := unpack(stage, untarLimits{Deny: config.DefaultShipDeny}, packLocal(context.Background(), packArgs(wt, []string{filepath.Join(root, "wt")})))
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(u.Skipped)
	if want := []string{".aws/credentials", ".env", ".secrets/a", "cert.pem", "id_ed25519", "infra/prod.tfstate.backup", "test.key", "web/.npmrc"}; !slices.Equal(u.Skipped, want) {
		t.Errorf("skipped %q, want %q", u.Skipped, want)
	}
	var got []string
	filepath.WalkDir(stage, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(stage, p)
			got = append(got, filepath.ToSlash(rel))
		}
		return nil
	})
	slices.Sort(got)
	if want := []string{".gitignore", "id_list.go", "main.go", "notes.txt", "vendor/lib/x.go"}; !slices.Equal(got, want) {
		t.Errorf("shipped %q, want %q", got, want)
	}

	os.Symlink("/etc", filepath.Join(root, "wt", "escape"))
	for _, dir := range []string{filepath.Join(root, "wt", "escape"), root} {
		if _, err := unpack(t.TempDir(), untarLimits{}, packLocal(context.Background(), packArgs(dir, []string{filepath.Join(root, "wt")}))); err == nil ||
			!strings.Contains(err.Error(), "not inside") {
			t.Errorf("packed %s: %v", dir, err)
		}
	}
}

func TestAJobShipsItsWorktreeAndUsesItsTasksGrantedSecret(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	putSecret(t, f, "npm", apiKey)
	if err := f.SecretGrant("npm", "T1", "", "operator", 0, t0); err != nil {
		t.Fatal(err)
	}
	hosts.say = "token is " + apiKey + "\n"
	os.WriteFile(filepath.Join(hosts.src, ".env.local"), []byte(apiKey), 0o600)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make fail", Secrets: []string{"NPM_TOKEN=npm"}}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()
	if !slices.Equal(hosts.shipped, []string{"main.go"}) {
		t.Errorf("shipped %q", hosts.shipped)
	}
	if env := hosts.env[j.ID]; env != "NPM_TOKEN='"+apiKey+"'\n" {
		t.Errorf("env file %q", env)
	}
	text, _, _ := f.JobLog(j.ID, "", 0)
	got := jobState(t, f, j.ID)
	if strings.Contains(text, apiKey) || !strings.Contains(text, "[secret:npm]") || strings.Contains(got.Error, apiKey) {
		t.Errorf("the secret leaked: log %q, error %q", text, got.Error)
	}
	if raw, _ := os.ReadFile(f.jobLogPath(j.ID)); bytes.Contains(raw, []byte(apiKey)) {
		t.Error("the stored log holds the secret")
	}
}

func TestAJobsSecretsAreItsOwnTasksNotItsAgentsNext(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	putSecret(t, f, "npm", apiKey)
	if err := f.SecretGrant("npm", "T1", "", "operator", 0, t0); err != nil {
		t.Fatal(err)
	}
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make", Secrets: []string{"NPM_TOKEN=npm"}}, t0)
	if err := f.Close("agent-03", "T1", "", "", "", t0); err != nil {
		t.Fatal(err)
	}
	assignAs(t, f, "agent-03", "T2", "operator")
	if err := f.SecretGrant("npm", "T2", "", "operator", 0, t0); err != nil {
		t.Fatal(err)
	}
	f.tickJobs(context.Background(), t0.Add(time.Second))
	f.sched.wg.Wait()
	got := jobState(t, f, j.ID)
	if got.State != ledger.JobFailed || !strings.Contains(got.Error, "secrets") || hosts.did("start") != 0 {
		t.Fatalf("a job of a closed task got its agent's new task's secret: %+v", got)
	}
}

func TestOnlyAJobsAgentOrItsLeadReadsItsLog(t *testing.T) {
	t.Parallel()
	f, _, _ := jobFleet(t, nil)
	if err := f.db.SetTaskPlan("T1", "shop", "m1", "api"); err != nil {
		t.Fatal(err)
	}
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	if _, _, err := f.JobLog(j.ID, "agent-05", 0); !errors.Is(err, ErrForbidden) {
		t.Errorf("another agent read the log: %v", err)
	}
	for _, v := range []string{"", "agent-03"} {
		if _, _, err := f.JobLog(j.ID, v, 0); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
}

func TestACancelledQueuedJobNeverStarts(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	jobs, _ := f.db.Jobs(ledger.JobQuery{States: openJobStates})
	if err := f.CancelJob(context.Background(), j.ID, "agent-03", t0); err != nil {
		t.Fatal(err)
	}
	f.observeBuildHosts(context.Background(), t0)
	f.placeJobs(context.Background(), jobs, t0) // the tick read the job as queued before the cancel
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.State != ledger.JobCancelled || hosts.did("ship") != 0 {
		t.Fatalf("job %+v, calls %v", got, hosts.calls)
	}
	if err := f.CancelJob(context.Background(), j.ID, "nobody-known", t0); !errors.Is(err, ErrForbidden) {
		t.Errorf("an unknown name cancelled: %v", err)
	}
}

func TestACancelKillsTheContainerAndFetchesNothing(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	hosts.hold = make(chan struct{})
	j := submit(t, f, fleetapi.JobRequest{Cmd: "sleep 100", Artifacts: []string{"out/**"}}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	waitFor(t, func() bool { return hosts.did("start "+j.ID) == 1 })
	if err := f.CancelJob(context.Background(), j.ID, "operator", t0); err != nil {
		t.Fatal(err)
	}
	f.sched.wg.Wait()
	if hosts.did("kill fleet-job-"+j.ID) != 1 || hosts.did("fetch") != 0 || hosts.did("cleanup "+j.ID) != 1 {
		t.Errorf("calls: %v", hosts.calls)
	}
}

func TestAReconcileTimeoutKillsBeforeItFetches(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	hosts.hold = make(chan struct{})
	j := submit(t, f, fleetapi.JobRequest{Cmd: "sleep 100", Artifacts: []string{"out/**"}}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	waitFor(t, func() bool { return jobState(t, f, j.ID).State == ledger.JobRunning })
	f.tickJobs(context.Background(), t0.Add(2*time.Hour)) // past its 1h timeout, by the ledger
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.State != ledger.JobTimeout {
		t.Fatalf("job: %+v", got)
	}
	kill, fetch := slices.Index(hosts.calls, "kill fleet-job-"+j.ID), slices.Index(hosts.calls, "fetch "+j.ID)
	if kill < 0 || fetch < kill || hosts.did("cleanup "+j.ID) != 1 {
		t.Errorf("want kill, then fetch, then cleanup: %v", hosts.calls)
	}
}

func TestAFollowedJobWhoseContainerVanishedIsLostAfterTheGrace(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, func(c *config.Config) { c.Compute.OrphanGrace = time.Minute })
	hosts.hold = make(chan struct{})
	j := submit(t, f, fleetapi.JobRequest{Cmd: "sleep 100"}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	waitFor(t, func() bool { return jobState(t, f, j.ID).State == ledger.JobRunning })
	hosts.mu.Lock()
	hosts.containers["build-1"] = nil
	hosts.mu.Unlock()
	for _, at := range []time.Duration{10, 20, 30, 40} {
		f.tickJobs(context.Background(), t0.Add(at*time.Second))
	}
	if s := jobState(t, f, j.ID).State; s != ledger.JobRunning {
		t.Fatalf("lost within the grace: %s", s)
	}
	for _, at := range []time.Duration{90, 100, 110} {
		f.tickJobs(context.Background(), t0.Add(at*time.Second))
	}
	f.sched.wg.Wait()
	if s := jobState(t, f, j.ID).State; s != ledger.JobLost {
		t.Fatalf("after the grace: %s", s)
	}
}

// The reaper counts a followed job's grace from the first tick that sees it running without a container, however long
// the runner takes to open the log: here it never does.
func TestARunningJobIsFollowedFromTheStart(t *testing.T) {
	t.Parallel()
	f, _, _ := jobFleet(t, nil)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	p := f.jobLogPath(j.ID)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("mkfifo", p).CombinedOutput(); err != nil {
		t.Skipf("mkfifo: %v: %s", err, out)
	}
	f.tickJobs(context.Background(), t0.Add(time.Second))
	waitFor(t, func() bool { return jobState(t, f, j.ID).State == ledger.JobRunning })
	f.sched.mu.Lock()
	following := f.sched.follow[j.ID]
	f.sched.mu.Unlock()
	r, err := os.Open(p) // lets the runner go on
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	f.sched.wg.Wait()
	if !following {
		t.Error("running, and not followed yet")
	}
	f.sched.mu.Lock()
	defer f.sched.mu.Unlock()
	if len(f.sched.follow) != 0 {
		t.Errorf("still followed after its end: %v", f.sched.follow)
	}
}

// A docker that is a script, or one that leaves a connection behind, has children that keep its output open.
func TestFollowAndRunEndWhateverHoldsTheOutput(t *testing.T) {
	t.Parallel()
	f, _, _ := jobFleet(t, nil)
	f.logsTail = 100 * time.Millisecond
	docker := func(t *testing.T, logs, wait string) sched.Host {
		p := filepath.Join(t.TempDir(), "docker")
		body := "#!/bin/sh\ncase $1 in\nlogs) echo line; " + logs + " ;;\nwait) " + wait + " ;;\nesac\n"
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
		return sched.Host{Name: "build-1", Exec: []string{p}}
	}
	within := func(t *testing.T, do func()) {
		t.Helper()
		done := make(chan struct{})
		go func() { defer close(done); do() }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("it does not end")
		}
	}
	t.Run("a cancelled job", func(t *testing.T) {
		t.Parallel()
		h := docker(t, "sleep 60", "exec sleep 60")
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		within(t, func() {
			if _, err := (&dockerHosts{f}).Follow(ctx, h, f.schedConfig(), "j-1", io.Discard, io.Discard); !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("err = %v", err)
			}
		})
	})
	t.Run("a log that goes on after the job", func(t *testing.T) {
		t.Parallel()
		h := docker(t, "exec sleep 60", "echo 3")
		within(t, func() {
			if code, err := (&dockerHosts{f}).Follow(context.Background(), h, f.schedConfig(), "j-1", io.Discard, io.Discard); code != 3 || err != nil {
				t.Errorf("exit %d, %v", code, err)
			}
		})
	})
	t.Run("a command that leaves a child", func(t *testing.T) {
		t.Parallel()
		within(t, func() {
			if out, err := run(context.Background(), []string{"sh", "-c", "echo hi; sleep 60 &"}, nil); string(out) != "hi\n" || err != nil {
				t.Errorf("%q, %v", out, err)
			}
		})
	})
}

func TestReapingAndTheStartSweepCleanUpEverything(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	hosts.hold = make(chan struct{})
	live := submit(t, f, fleetapi.JobRequest{Cmd: "sleep 100"}, t0)
	hosts.containers["build-1"] = []sched.Container{{ID: "c-ghost", Job: "j-ghost", State: "exited", Owner: f.schedConfig().OwnerOn("build-1")}}
	if err := f.db.AddJob(ledger.Job{ID: "j-old", Agent: "agent-03", Kind: "build", Cmd: "make", Queued: t0}); err != nil {
		t.Fatal(err)
	}
	st, host := ledger.JobDone, "build-1"
	if err := f.db.UpdateJob("j-old", ledger.JobUpdate{State: &st, Host: &host, Ended: &t0}); err != nil {
		t.Fatal(err)
	}
	hosts.jobFiles = []string{"j-old", "j-of-another-fleet", live.ID}
	f.tickJobs(context.Background(), t0.Add(time.Second))
	eventually(t, "the sweep of j-old", func() bool { return hosts.did("cleanup j-old") > 0 })
	for _, step := range []string{"kill c-ghost", "cleanup j-ghost", "cleanup j-old"} {
		if hosts.did(step) != 1 {
			t.Errorf("no %q in %v", step, hosts.calls)
		}
	}
	if hosts.did("cleanup "+live.ID) != 0 {
		t.Errorf("the sweep removed an open job's files: %v", hosts.calls)
	}
	if hosts.did("cleanup j-of-another-fleet") != 0 {
		t.Errorf("the sweep removed what this fleetd did not start: %v", hosts.calls)
	}
	f.tickJobs(context.Background(), t0.Add(time.Minute))
	if hosts.did("cleanup j-old") != 1 {
		t.Errorf("swept twice: %v", hosts.calls)
	}
	close(hosts.hold)
	f.sched.wg.Wait()
}

func TestFollowRetriesUntilDockerKnows(t *testing.T) {
	t.Parallel()
	gone := errors.New("docker: Error: No such container: fleet-job-j1")
	flaky := errors.New("ssh: connection reset")
	back := [2]time.Duration{time.Millisecond, time.Millisecond}
	ret := func(out string, err error) func(context.Context) ([]byte, error) {
		return func(context.Context) ([]byte, error) { return []byte(out), err }
	}
	seq := func(steps ...func(context.Context) ([]byte, error)) func(context.Context) ([]byte, error) {
		i := 0
		return func(ctx context.Context) ([]byte, error) {
			s := steps[min(i, len(steps)-1)]
			i++
			return s(ctx)
		}
	}
	for name, tc := range map[string]struct {
		wait, inspect, recorded func(context.Context) ([]byte, error)
		code                    int
		fails                   bool
	}{
		"wait answers":              {wait: ret("0\n", nil), code: 0},
		"wait flakes, still runs":   {wait: seq(ret("", flaky), ret("", flaky), ret("4", nil)), inspect: ret("running 0", nil), code: 4},
		"wait flakes, exited":       {wait: ret("", flaky), inspect: ret("exited 3", nil), code: 3},
		"host away a while":         {wait: seq(ret("", flaky), ret("", flaky), ret("7", nil)), inspect: ret("", flaky), code: 7},
		"gone: the wrapper's code":  {wait: ret("", flaky), inspect: ret("", gone), recorded: ret("5\n", nil), code: 5},
		"gone and no record either": {wait: ret("", flaky), inspect: ret("", gone), recorded: ret("", flaky), fails: true},
	} {
		code, err := waitExit(context.Background(), back, tc.wait, tc.inspect, tc.recorded)
		if (err != nil) != tc.fails || (!tc.fails && code != tc.code) {
			t.Errorf("%s: %d %v", name, code, err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := waitExit(ctx, back, ret("", flaky), ret("running 0", nil), nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a running job that docker wait cannot reach: %v", err)
	}
}

func TestTheBoardListsTheNewestJobs(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	hosts.down = true
	f.jobBoardLimit = 3
	for i := range f.jobBoardLimit + 2 {
		submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0.Add(time.Duration(i)*time.Second))
	}
	board, err := f.JobBoard(fleetapi.JobQuery{})
	if err != nil || len(board.Jobs) != f.jobBoardLimit || !board.Jobs[0].Queued.Equal(t0.Add(time.Duration(f.jobBoardLimit+1)*time.Second)) {
		t.Fatalf("board: %d jobs, first %v, %v", len(board.Jobs), board.Jobs[0].Queued, err)
	}
}
