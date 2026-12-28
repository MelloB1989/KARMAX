package daemon

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/sched"
)

func TestAShortSecretIsRefusedUnlessAllowedAndThenWarnsAtEveryGrant(t *testing.T) {
	t.Parallel()
	f, _, _ := newFleet(t)
	if _, err := f.SecretPut("pin", []byte("1234567"), false, t0); !errors.Is(err, ErrBadInput) ||
		!strings.Contains(err.Error(), "--allow-short") || strings.Contains(err.Error(), "1234567") {
		t.Fatalf("a 7-byte put: %v", err)
	}
	if _, err := f.SecretPut("pin", []byte("x"), false, t0); err == nil {
		t.Fatal("a 1-byte put was taken")
	}
	warn, err := f.SecretPut("pin", []byte("1234567"), true, t0)
	if err != nil || !strings.Contains(warn, "never redacted") {
		t.Fatalf("allowed: %q %v", warn, err)
	}
	if w, err := f.SecretPut("long", []byte("12345678"), false, t0); err != nil || w != "" {
		t.Fatalf("an 8-byte put: %q %v", w, err)
	}
	if w := f.SecretWarning("pin"); !strings.Contains(w, "never redacted") {
		t.Errorf("grant of a short one warns %q", w)
	}
	if w := f.SecretWarning("long"); w != "" {
		t.Errorf("grant of a long one warns %q", w)
	}
	if got := f.redactSecrets("pin 1234567, long 12345678"); got != "pin 1234567, long [secret:long]" {
		t.Errorf("redacted %q", got)
	}
}

// naiveCut is the rescanning cut the one-pass cut replaced, final only.
func naiveCut(r *redactor, b []byte) []byte {
	var out []byte
	for i := 0; ; {
		pos, at := -1, needle{}
		for _, n := range r.ns {
			if k := bytes.Index(b[i:], n.value); k >= 0 && (pos < 0 || i+k < pos) {
				pos, at = i+k, n
			}
		}
		if pos < 0 {
			return append(out, b[i:]...)
		}
		out = append(append(out, b[i:pos]...), at.repl...)
		i = pos + len(at.value)
	}
}

func testRedactor(values ...string) *redactor {
	r := &redactor{}
	for i, v := range values {
		r.ns = append(r.ns, needle{[]byte(v), []byte(fmt.Sprintf("[secret:s%d]", i))})
	}
	slices.SortStableFunc(r.ns, func(a, b needle) int { return len(b.value) - len(a.value) })
	r.build()
	return r
}

func TestTheOnePassCutAgreesWithRescanning(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(1, 2))
	r := testRedactor("abab", "aba", "bab", "abcab", "ca", "aaaaaaaa", "bc")
	for range 2000 {
		b := make([]byte, rng.IntN(60))
		for i := range b {
			b[i] = "abc"[rng.IntN(3)]
		}
		got, n := r.cut(b, true)
		if want := naiveCut(r, b); !bytes.Equal(got, want) || n != len(b) {
			t.Fatalf("%q: got %q (%d), want %q", b, got, n, want)
		}
		// Streamed in any steps it comes out the same.
		var out bytes.Buffer
		rw := &redactWriter{w: &out, r: r}
		for i, step := 0, 1+rng.IntN(7); i < len(b); i += step {
			rw.Write(b[i:min(i+step, len(b))])
		}
		rw.Flush()
		if want := naiveCut(r, b); !bytes.Equal(out.Bytes(), want) {
			t.Fatalf("%q streamed: got %q, want %q", b, out.Bytes(), want)
		}
	}
}

func TestAStreamHoldsBackOnlyWhatCouldBeginASecret(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("Q", 190<<10)
	r := testRedactor(apiKey, big)
	if h := r.hold([]byte("plain text\n")); h != 0 {
		t.Errorf("hold with no prefix = %d", h)
	}
	if h := r.hold([]byte("x sk-te")); h != len("sk-te") {
		t.Errorf("hold of a key's start = %d", h)
	}
	var out bytes.Buffer
	rw := &redactWriter{w: &out, r: r}
	rw.Write([]byte("line one\nline two\nkey sk-te"))
	if out.String() != "line one\nline two\n" {
		t.Errorf("after a partial key: %q", out.String())
	}
	rw.Write([]byte(apiKey[len("sk-te"):] + " done\n"))
	if out.String() != "line one\nline two\nkey [secret:s0] done\n" {
		t.Errorf("after its end: %q", out.String())
	}
	// A long line with no newline goes out once past maxHeldLine, less any prefix.
	out.Reset()
	rw.Write(bytes.Repeat([]byte("z"), maxHeldLine+10))
	if out.Len() != maxHeldLine+10 {
		t.Errorf("a long unended line: %d bytes out", out.Len())
	}
}

func TestStdoutAndStderrInterleaveByWholeLines(t *testing.T) {
	t.Parallel()
	r := testRedactor(apiKey)
	var log bytes.Buffer
	stdout, stderr := &redactWriter{w: &log, r: r}, &redactWriter{w: &log, r: r}
	stdout.Write([]byte("out: building"))
	stderr.Write([]byte("err: warning one\n"))
	stdout.Write([]byte(" done\nout: next"))
	stderr.Write([]byte("err: two\n"))
	stdout.Flush()
	stderr.Flush()
	want := "err: warning one\nout: building done\nerr: two\nout: next"
	if log.String() != want {
		t.Errorf("log %q\nwant %q", log.String(), want)
	}
}

func redactLoad() (*redactor, []byte) {
	var vals []string
	for i := range 20 {
		vals = append(vals, fmt.Sprintf("sk-live-%02d-%s", i, strings.Repeat("k", 24)))
	}
	r := testRedactor(vals...)
	var b []byte
	for i := 0; len(b) < 1<<20; i++ {
		b = append(b, "some log text "...)
		if i < 10000 {
			b = append(b, vals[i%20]...)
		}
		b = append(b, '\n')
	}
	return r, b[:1<<20]
}

func BenchmarkRedact1MiB10kMatches20Secrets(b *testing.B) {
	r, in := redactLoad()
	b.SetBytes(int64(len(in)))
	for b.Loop() {
		r.cut(in, true)
	}
}

func TestRedactingAMiBWithTenThousandMatchesIsFast(t *testing.T) {
	t.Parallel()
	if raceOn || testing.Short() {
		t.Skip("timed: not under -race or -short")
	}
	r, in := redactLoad()
	out, _ := r.cut(in, true)
	if n := bytes.Count(out, []byte("[secret:")); n != 10000 {
		t.Fatalf("%d matches", n)
	}
	best := time.Hour // the best of a few: a loaded machine slows some
	for range 10 {
		start := time.Now()
		r.cut(in, true)
		best = min(best, time.Since(start))
	}
	if best > 50*time.Millisecond {
		t.Errorf("1 MiB took %s, want under 50ms", best)
	}
}

func TestAJobsErrorIsRedactedWhenShown(t *testing.T) {
	t.Parallel()
	f, _, _ := jobFleet(t, nil)
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	msg := "exit 1: auth " + apiKey + " refused"
	if err := f.db.UpdateJob(j.ID, ledger.JobUpdate{Error: &msg}); err != nil {
		t.Fatal(err)
	}
	putSecret(t, f, "npm", apiKey) // put after the job ended: its stored error still holds the value
	info, _ := f.JobInfo(j.ID)
	board, _ := f.JobBoard(fleetapi.JobQuery{})
	if strings.Contains(info.Error, apiKey) || !strings.Contains(info.Error, "[secret:npm]") ||
		len(board.Jobs) != 1 || strings.Contains(board.Jobs[0].Error, apiKey) {
		t.Errorf("info %q, board %+v", info.Error, board.Jobs)
	}
}

func TestTheDenyListIgnoresCaseAndKeepsBackKeystoresAndSSH(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	u, err := untar(bytes.NewReader(tarOf(t, entry{name: "main.go", typ: tar.TypeReg, body: "package main"},
		entry{name: "home/.SSH/config", typ: tar.TypeReg, body: "Host x"}, entry{name: "Prod.PEM", typ: tar.TypeReg, body: "k"},
		entry{name: "gcp-Service-Account-1.json", typ: tar.TypeReg, body: "{}"}, entry{name: "app/release.keystore", typ: tar.TypeReg, body: "k"},
		entry{name: "a.JKS", typ: tar.TypeReg, body: "k"}, entry{name: ".NPMRC", typ: tar.TypeReg, body: "k"})),
		dir, untarLimits{Deny: config.DefaultShipDeny})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(u.Skipped, " "); got != "home/.SSH/config Prod.PEM gcp-Service-Account-1.json app/release.keystore a.JKS .NPMRC" {
		t.Errorf("skipped %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "main.go")); err != nil {
		t.Error(err)
	}
	for _, c := range []struct{ in, want string }{
		{"*.pem", "*.[pP][eE][mM]"},
		{".ssh/", ".[sS][sS][hH]/"},
		{"[Ss]ecret?", "[Ss][eE][cC][rR][eE][tT]?"},
		{`\*x`, `\*[xX]`},
		{"[]a]b", "[]a][bB]"},
	} {
		if got := foldCase(c.in); got != c.want {
			t.Errorf("foldCase(%q) = %q, want %q", c.in, got, c.want)
		}
	}
	if f := rsyncFilter([]string{".env*", "!*.ex"}); f != "- .git\n+ *.[eE][xX]\n- .[eE][nN][vV]*\n" {
		t.Errorf("a name excepted: %q", f)
	}
	for name, want := range map[string]bool{".env": true, ".env.example": false, "a/.ENV.Sample": false, ".npmrc.template": false,
		".env.example/id_rsa": true, ".ssh/config.example": true, ".env.examples": true} {
		if _, got := shipDenied(name, config.DefaultShipDeny); got != want {
			t.Errorf("%s denied: %v", name, got)
		}
	}
	if f := rsyncFilter([]string{"*.jks"}); f != "- .git\n- *.[jJ][kK][sS]\n" {
		t.Errorf("rsync filter %q", f)
	}
}

func TestConcurrentFetchesShareATasksQuota(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, func(c *config.Config) { c.Compute.MaxTaskArtifacts = 100 })
	hosts.files = map[string]string{"out/part.bin": strings.Repeat("x", 60)}
	var wg sync.WaitGroup
	for _, id := range []string{"job-a", "job-b"} {
		wg.Go(func() {
			f.collectArtifacts(context.Background(), ledger.Job{ID: id, Task: "T1", Agent: "agent-03", Artifacts: []string{"out/**"}},
				sched.Host{}, sched.Config{})
		})
	}
	wg.Wait()
	got := slices.Sorted(slices.Values(hosts.fetchMaxes))
	if !slices.Equal(got, []int64{40, 100}) {
		t.Errorf("fetches allowed %v bytes, want 100 then the 40 left", got)
	}
}

func TestAJobLogReadWhileItTrimsPairsItsBaseWithItsFile(t *testing.T) {
	t.Parallel()
	f, _, _ := jobFleet(t, func(c *config.Config) { c.Compute.MaxJobLog = 600 })
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	os.MkdirAll(filepath.Dir(f.jobLogPath(j.ID)), 0o755)
	lw, err := openJobLog(f.jobLogPath(j.ID), 600)
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for i := range 3000 {
		fmt.Fprintf(&all, "%05d\n", i)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 3000 {
			fmt.Fprintf(lw, "%05d\n", i)
		}
	}()
	for reading := true; reading; {
		select {
		case <-done:
			reading = false
		default:
		}
		text, next, err := f.JobLog(j.ID, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		if i := strings.Index(text, "]\n"); strings.HasPrefix(text, "[fleet: ") && i >= 0 {
			text = text[i+2:]
		}
		if next > int64(all.Len()) || all.String()[next-int64(len(text)):next] != text {
			t.Fatalf("read %q ending at %d: not the log's bytes there", clip(text, 40), next)
		}
	}
	lw.Close()
}

func TestFleetdsOwnPackRunsGitThroughSafegitAndLeavesIgnoredFilesOut(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "ram@example.com"}, {"config", "user.name", "ram"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	for name, body := range map[string]string{"main.go": "package main", ".gitignore": "build/\n", "build/out.bin": "x", "notes.txt": "untracked"} {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
		os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644)
	}
	if out, err := exec.Command("git", "-C", dir, "add", "main.go", ".gitignore").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v %s", err, out)
	}
	stage := t.TempDir()
	if _, err := unpack(stage, untarLimits{}, packGitLocal(context.Background(), dir)); err != nil {
		t.Fatal(err)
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
	if !slices.Equal(got, []string{".gitignore", "main.go", "notes.txt"}) {
		t.Errorf("packed %v", got)
	}
}

func TestAJobWaitsQueuedWhileItsHostWakesThenRunsThere(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, func(c *config.Config) {
		h := c.BuildHosts["build-1"]
		h.Wake, h.WakeTimeout = []string{"wake-build-1"}, time.Minute
		c.BuildHosts["build-1"] = h
	})
	hosts.down = true // it answers no docker ps: placement sees it as down
	var mu sync.Mutex
	up, release := false, make(chan struct{})
	f.wake.ping = func(context.Context, string) error {
		mu.Lock()
		defer mu.Unlock()
		if up {
			return nil
		}
		return errors.New("connection refused")
	}
	f.wake.run = func(context.Context, []string) ([]byte, error) { <-release; return nil, nil }
	f.wake.sleep = func(context.Context, time.Duration) {}

	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	if got := jobState(t, f, j.ID); got.State != ledger.JobQueued {
		t.Fatalf("placed on a host that is down: %+v", got)
	}
	board, _ := f.JobBoard(fleetapi.JobQuery{})
	if len(board.Hosts) != 1 || !board.Hosts[0].Waking {
		t.Errorf("the board does not show build-1 waking: %+v", board.Hosts)
	}

	mu.Lock()
	up = true
	mu.Unlock()
	close(release)
	f.wake.wg.Wait()
	f.tickJobs(context.Background(), t0.Add(10*time.Second))
	f.sched.wg.Wait()
	if got := jobState(t, f, j.ID); got.State == ledger.JobQueued || got.Host != "build-1" {
		t.Errorf("not placed once build-1 answered: %+v", got)
	}
	if board, _ := f.JobBoard(fleetapi.JobQuery{}); board.Hosts[0].Waking {
		t.Error("still waking after it answered")
	}
}

func TestAHostWithNoWakeIsNotWokenAndItsJobWaits(t *testing.T) {
	t.Parallel()
	f, hosts, _ := jobFleet(t, nil)
	hosts.down = true
	pings := 0
	f.wake.ping = func(context.Context, string) error { pings++; return errors.New("connection refused") }
	j := submit(t, f, fleetapi.JobRequest{Cmd: "make"}, t0)
	f.tickJobs(context.Background(), t0.Add(time.Second))
	if got := jobState(t, f, j.ID); got.State != ledger.JobQueued || pings != 0 {
		t.Errorf("job %s, %d pings", got.State, pings)
	}
}

// One list, three readers: shipDenied, which fills fleetd's copy and says what is held, and rsync by rsyncFilter must
// agree on every path, or a job's record would say what did not ship.
func TestAShipDenyPatternMayNameADirectory(t *testing.T) {
	t.Parallel()
	deny := append(slices.Clone(config.DefaultShipDeny), "!__fixtures__/*.pem", "!__fixtures__/*/*.pem", "certs/live/", "conf/*.json", "!conf/pub*.json")
	paths := map[string]bool{ // denied
		"x.pem": true, "a/x.pem": true, "__fixtures__/x.pem": false, "a/__fixtures__/x.pem": false, "a/__FIXTURES__/X.PEM": false,
		"a/__fixtures__/tls/x.pem": false, "a/__fixtures__/tls/deep/x.pem": true, "a/my__fixtures__/x.pem": true,
		"a/__fixtures__/x.key": true, "a/__fixtures__/.env": true, "__fixtures__.pem": true,
		".ssh/__fixtures__/x.pem": true, "a/dir.pem/__fixtures__/x.pem": true, "a/__fixtures__/dir.pem/id_rsa": true,
		"certs/live/a.txt": true, "a/certs/live/b/c.txt": true, "live/a.txt": false, "certs/a.txt": false, "mycerts/live/a.txt": false,
		"conf/a.json": true, "conf/public.json": false, "a.json": false, "conf/deep/a.json": false,
	}
	src, dst := t.TempDir(), t.TempDir()
	for p, want := range paths {
		if _, got := shipDenied(p, deny); got != want {
			t.Errorf("%s denied: %v, want %v", p, got, want)
		}
		file := filepath.Join(src, p)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := exec.LookPath("rsync"); err != nil {
		t.Skip("needs rsync")
	}
	filter := filepath.Join(t.TempDir(), "filter")
	if err := os.WriteFile(filter, []byte(rsyncFilter(deny)), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("rsync", "-a", "--filter=merge "+filter, src+"/", dst+"/").CombinedOutput(); err != nil {
		t.Fatalf("rsync: %v: %s", err, out)
	}
	for p, want := range paths {
		if _, err := os.Lstat(filepath.Join(dst, p)); os.IsNotExist(err) != want {
			t.Errorf("rsync keeps back %s: %v, want %v", p, os.IsNotExist(err), want)
		}
	}
}
