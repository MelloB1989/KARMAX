package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// TestMain lets the test binary stand in for fleetctl, so that a real rsync
// can run it as its -e.
func TestMain(m *testing.M) {
	if os.Getenv("FLEETCTL_TEST_AS_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// lazyFlush starts the response at the first write and sends each write at
// once, like fleetd's rsh stream.
type lazyFlush struct {
	w       http.ResponseWriter
	started bool
}

func (f *lazyFlush) Write(p []byte) (int, error) {
	f.started = true
	n, err := f.w.Write(p)
	_ = http.NewResponseController(f.w).Flush()
	return n, err
}

// fakeRsh is fleetd's rsh route with the container swapped for this machine:
// the same Stream that runs docker exec -i runs the command here, and a
// token it does not know is refused before full duplex, as fleetd's scopes
// are.
func fakeRsh(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/rsh") {
			http.Error(w, `{"error":"not here"}`, 404)
			return
		}
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(403)
			_, _ = io.WriteString(w, `{"error":"this token may not use rsh"}`)
			return
		}
		_ = http.NewResponseController(w).EnableFullDuplex()
		if len(r.URL.Query()["arg"]) == 0 {
			w.WriteHeader(400)
			_, _ = io.WriteString(w, `{"error":"bad input: rsh needs a command"}`)
			return
		}
		w.Header().Set("Trailer", "X-Fleet-Exit, X-Fleet-Stderr, X-Fleet-Error")
		w.Header().Set("Content-Type", "application/octet-stream")
		out := &lazyFlush{w: w}
		res, err := target.Exec{}.Stream(r.Context(), r.URL.Query()["arg"], r.Body, out)
		if err != nil {
			w.Header().Set("X-Fleet-Error", err.Error())
		}
		if !out.started {
			w.WriteHeader(200)
		}
		w.Header().Set("X-Fleet-Exit", strconv.Itoa(res.Exit))
		w.Header().Set("X-Fleet-Stderr", url.QueryEscape(res.Stderr))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// asFleetctl is cmd run with this test binary as fleetctl, against srv.
func asFleetctl(t *testing.T, srv *httptest.Server, token string, cmd *exec.Cmd, env ...string) *exec.Cmd {
	cmd.Env = append(os.Environ(), "FLEETCTL_TEST_AS_MAIN=1", "FLEETD_URL="+srv.URL, "FLEET_TOKEN="+token,
		"FLEET_AGENT_KEY=", "FLEET_SANDBOX_KEY=", "FLEET_CONFIG="+filepath.Join(t.TempDir(), "none.yaml"))
	cmd.Env = append(cmd.Env, env...)
	return cmd
}

func testBinary(t *testing.T) string {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return self
}

// runWithin runs cmd and kills it if it is not done in d.
func runWithin(cmd *exec.Cmd, d time.Duration) (string, error) {
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = time.Second // fleetctl rsh may outlive a killed rsync with the output open
	if err := cmd.Start(); err != nil {
		return "", err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return out.String(), err
	case <-time.After(d):
		_ = cmd.Process.Kill()
		<-done
		return out.String(), errHung
	}
}

type hungError struct{}

func (hungError) Error() string { return "hung" }

var errHung error = hungError{}

// openStdin is a stdin that stays open until the test ends. It is a file,
// so that a killed command's Wait does not wait on a copy from it.
func openStdin(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	return r, w
}

// rsyncFlavors are the rsync clients this machine has: Samba rsync as rsync,
// and openrsync (macOS's /usr/bin/rsync) if OPENRSYNC names one or it is on
// the PATH.
func rsyncFlavors(t *testing.T) map[string]string {
	t.Helper()
	got := map[string]string{}
	if p, err := exec.LookPath("rsync"); err == nil {
		got["rsync"] = p
	}
	if p := os.Getenv("OPENRSYNC"); p != "" {
		got["openrsync"] = p
	} else if p, err := exec.LookPath("openrsync"); err == nil {
		got["openrsync"] = p
	}
	if _, ok := got["openrsync"]; !ok {
		t.Log("openrsync is not installed here (set OPENRSYNC to one): its case is skipped")
	}
	return got
}

// A real rsync pushes and pulls through fleetctl rsh, against a fake fleetd
// that runs the server side (Samba rsync) here, and neither hangs. Built with
// Go 1.26.11 or later and the rsh stream asking Expect: 100-continue, both
// flavors hang on the push.
func TestSyncThroughRshWithARealRsync(t *testing.T) {
	flavors := rsyncFlavors(t)
	if _, ok := flavors["rsync"]; !ok {
		t.Skip("rsync is not installed: the server side needs it")
	}
	self := testBinary(t)
	srv := fakeRsh(t)
	for name, bin := range flavors {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			src := filepath.Join(root, "src")
			_ = os.MkdirAll(filepath.Join(src, "sub"), 0o755)
			_ = os.WriteFile(filepath.Join(src, "a.txt"), []byte("hello"), 0o644)
			_ = os.WriteFile(filepath.Join(src, "sub", "b.txt"), []byte(strings.Repeat("b", 300<<10)), 0o644)
			sync := func(from, to string) {
				t.Helper()
				out, err := runWithin(asFleetctl(t, srv, "tok", exec.Command(bin, "-a", "-e", self+" rsh", from, to)), 20*time.Second)
				if err != nil {
					t.Fatalf("%s %s → %s: %v\n%s", name, from, to, err, out)
				}
			}
			same := func(dir string) {
				t.Helper()
				for _, f := range []string{"a.txt", "sub/b.txt"} {
					want, _ := os.ReadFile(filepath.Join(src, f))
					if got, err := os.ReadFile(filepath.Join(dir, f)); err != nil || string(got) != string(want) {
						t.Errorf("%s did not arrive in %s: %v", f, dir, err)
					}
				}
			}
			pushed := filepath.Join(root, "pushed")
			sync(src+"/", "agent-03:"+pushed+"/")
			same(pushed)
			if name == "openrsync" {
				// Upstream openrsync aborts on a pull from rsync 3.x over a
				// plain pipe too (io.c: iotag == IT_DATA): not ours to test.
				return
			}
			pulled := filepath.Join(root, "pulled")
			sync("agent-03:"+pushed+"/", pulled+"/")
			same(pulled)
		})
	}
}

// A refusal comes back while rsync still holds stdin open: fleetd sends one
// made before full duplex only once the request body ends.
func TestRshRefusalComesBackWithStdinOpen(t *testing.T) {
	srv := fakeRsh(t)
	pr, pw := openStdin(t)
	_, _ = io.WriteString(pw, "hello") // and then nothing, like rsync waiting
	cmd := asFleetctl(t, srv, "relay", exec.Command(testBinary(t), "rsh", "agent-03", "cat"))
	cmd.Stdin = pr
	out, err := runWithin(cmd, 10*time.Second)
	if err == nil || err == errHung || !strings.Contains(out, "may not use rsh") {
		t.Fatalf("%v: %s", err, out)
	}
}

// A stream that stalls both ways is stopped at the idle timeout, saying so.
func TestRshStallEndsAtTheIdleTimeout(t *testing.T) {
	srv := fakeRsh(t)
	pr, _ := openStdin(t)
	cmd := asFleetctl(t, srv, "tok", exec.Command(testBinary(t), "rsh", "agent-03", "sleep", "30"), rshIdleEnv+"=1s")
	cmd.Stdin = pr
	start := time.Now()
	out, err := runWithin(cmd, 15*time.Second)
	if err == nil || err == errHung || !strings.Contains(out, "nothing moved either way for 1s") {
		t.Fatalf("%v: %s", err, out)
	}
	if d := time.Since(start); d > 8*time.Second {
		t.Errorf("stopped after %s", d)
	}
}

// Output that keeps coming is not a stall, though stdin is quiet.
func TestRshIdleTimeoutCountsBothWays(t *testing.T) {
	srv := fakeRsh(t)
	pr, _ := openStdin(t)
	cmd := asFleetctl(t, srv, "tok", exec.Command(testBinary(t), "rsh", "agent-03", "sh", "-c", "for i in 1 2 3 4 5 6; do echo $i; sleep 0.5; done"), rshIdleEnv+"=1s")
	cmd.Stdin = pr
	out, err := runWithin(cmd, 15*time.Second)
	if err != nil || !strings.HasSuffix(out, "6\n") {
		t.Fatalf("%v: %q", err, out)
	}
}

func TestRshIdleTimeoutIsADuration(t *testing.T) {
	for v, want := range map[string]time.Duration{"": rshIdleDefault, "90s": 90 * time.Second, "0": 0} {
		t.Setenv(rshIdleEnv, v)
		if got, err := rshIdle(); err != nil || got != want {
			t.Errorf("%q = %s, %v", v, got, err)
		}
	}
	for _, v := range []string{"soon", "-1s"} {
		t.Setenv(rshIdleEnv, v)
		if _, err := rshIdle(); err == nil {
			t.Errorf("%q allowed", v)
		}
	}
}

func TestIdleWatchOfZeroNeverFires(t *testing.T) {
	fired := make(chan struct{})
	w := newIdleWatch(0, func() { close(fired) })
	defer w.stop()
	select {
	case <-fired:
		t.Fatal("a watch of 0 fired")
	case <-time.After(50 * time.Millisecond):
	}
	if err := w.why(io.ErrUnexpectedEOF); err != io.ErrUnexpectedEOF {
		t.Errorf("why = %v", err)
	}
}
