package fleetd

import (
	"context"
	"crypto/tls"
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
)

// Each listener that run opens answers only to fleetd's own names.
func TestEveryListenerAnswersToFleetdsOwnNamesAlone(t *testing.T) {
	if cfg := os.Getenv(wiringConfig); cfg != "" { // the child: fleetd itself
		if err := run(cfg, false); err != nil {
			t.Fatal(err)
		}
		return
	}
	t.Parallel()
	dir, err := os.MkdirTemp("", "names") // short: a unix socket is in it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock, err := net.Listen("unix", filepath.Join(dir, "ts.sock"))
	if err != nil {
		t.Fatal(err)
	}
	tailscaled := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		io.WriteString(w, `{"BackendState":"Running","Self":{"DNSName":"box-a.example.ts.net.","TailscaleIPs":["100.64.0.1"],"Online":true}}`)
	})}
	go tailscaled.Serve(sock)
	t.Cleanup(func() { tailscaled.Close() })
	addr := map[string]string{}
	var held []net.Listener
	for _, l := range []string{"api", "relay", "otlp", "tailnet", "files"} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}

		addr[l], held = ln.Addr().String(), append(held, ln)
	}
	for _, ln := range held {
		ln.Close()
	}
	cfg := filepath.Join(dir, "fleet.yaml")
	for file, text := range map[string]string{
		cfg: fmt.Sprintf(`home: %s
state_dir: %s
env_file: %s
listen: %s
relay_listen: %s
otlp_listen: %s
host_files: {lan_listen: "%s"}
tailnet: {listen: "%s", socket: %s}
token_env: FULL
relay_token_env: RELAY
quota_probe: -1s
karmax: {notify: false}
desk: {socket: fleetd-names-%d}
hosts: {box-b: {exec: ["false"]}}
orchestrator: {host: box-b, token_env: O}
slots: 1
agents: {agent-03: {host: box-b, token_env: T3}}
`, dir, filepath.Join(dir, "state"), filepath.Join(dir, "env"), addr["api"], addr["relay"], addr["otlp"], addr["files"], addr["tailnet"], filepath.Join(dir, "ts.sock"), os.Getpid()),
		filepath.Join(dir, "env"): "FULL=" + strings.Repeat("f0", 20) + "\nRELAY=" + strings.Repeat("e1", 20) + "\n",
	} {
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	c.Env = append(os.Environ(), wiringConfig+"="+cfg, "HOME="+dir)
	var said strings.Builder
	c.Stdout, c.Stderr = &said, &said
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		c.Process.Signal(syscall.SIGTERM)
		c.Wait() // killed when ctx ends
		if t.Failed() {
			t.Logf("fleetd said:\n%s", said.String())
		}
	}()

	hc := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	ask := func(l, host, path, token string) int {
		scheme := "http://"
		if l == "files" {
			scheme = "https://"
		}
		for ; ctx.Err() == nil; time.Sleep(50 * time.Millisecond) { // until it is up
			method := "GET"
			if path == "/v1/traces" {
				method = "POST"
			}
			req, _ := http.NewRequest(method, scheme+addr[l]+path, nil)
			if token != "" {
				req.Header.Set("Authorization", "Bearer "+token)
			}
			if host != "" {
				req.Host = host
			}
			r, err := hc.Do(req)
			if err != nil {
				continue
			}
			r.Body.Close()
			return r.StatusCode
		}
		return 0
	}
	for l := range addr {
		if code := ask(l, "other.example.com", "/healthz", ""); code != 403 {
			t.Errorf("%s at another name: %d", l, code)
		}
		want := 200
		if l == "otlp" || l == "files" {
			want = 404 // they have no /healthz
		}
		for _, host := range []string{"", "localhost:17878", "box-a.example.ts.net:7878", "box-a"} {
			if code := ask(l, host, "/healthz", ""); code != want {
				t.Errorf("%s at %q: %d, want %d", l, host, code, want)
			}
		}
	}
	// A token does not make another name fleetd's, a valid one neither.
	full, relay, wrong := strings.Repeat("f0", 20), strings.Repeat("e1", 20), strings.Repeat("d2", 20)
	for _, c := range []struct {
		l, path, token string
		own            int // the answer at fleetd's own name
	}{
		{"api", "/v1/status", full, 200}, {"api", "/v1/status", wrong, 401},
		{"relay", "/v1/status", relay, 200}, {"relay", "/v1/status", wrong, 401},
		{"otlp", "/v1/traces", relay, 200}, {"otlp", "/v1/traces", wrong, 401},
	} {
		if code := ask(c.l, "host.docker.internal:7879", c.path, c.token); code != c.own {
			t.Errorf("%s %s at the containers' name: %d, want %d", c.l, c.path, code, c.own)
		}
		if code := ask(c.l, "other.example.com", c.path, c.token); code != 403 {
			t.Errorf("%s %s at another name with a token: %d", c.l, c.path, code)
		}
	}
}
