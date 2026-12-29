package fleetctl

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// connCount is a fleetd that counts its connections.
type connCount struct {
	*httptest.Server
	mu   sync.Mutex
	open map[net.Conn]bool
	most int
	made int
}

func countConns(t *testing.T) *connCount {
	c := &connCount{open: map[net.Conn]bool{}}
	c.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/refused" {
			w.WriteHeader(http.StatusForbidden)
		}
		io.WriteString(w, `{"scope":"full"}`)
	}))
	c.Config.ConnState = func(n net.Conn, s http.ConnState) {
		c.mu.Lock()
		defer c.mu.Unlock()
		switch s {
		case http.StateNew:
			c.open[n] = true
			c.made++
			c.most = max(c.most, len(c.open))
		case http.StateClosed, http.StateHijacked:
			delete(c.open, n)
		}
	}
	c.Start()
	t.Cleanup(c.Close)
	return c
}

func (c *connCount) counts() (open, most, made int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.open), c.most, c.made
}

// A TUI that is open for days asks every few seconds: its connections are a handful, however often it asks.
func TestTheTUIsPollsShareConnections(t *testing.T) {
	srv := countConns(t)
	a := &hosts.API{C: &hosts.Conn{Base: srv.URL}}
	for i := range 200 {
		var out map[string]string
		path := "/v1/whoami"
		if i%10 == 0 {
			path = "/refused"
		}
		if err := a.Do(t.Context(), "GET", path, nil, &out, 10*time.Second); (err != nil) != (path == "/refused") {
			t.Fatal(err)
		}
	}
	if open, most, made := srv.counts(); most > 5 || made > 5 {
		t.Errorf("200 polls: %d connections open, %d at most, %d made", open, most, made)
	}
}

// What makes a client for one request leaves no connection behind.
func TestASingleRequestLeavesNoConnection(t *testing.T) {
	for name, ask := range map[string]func(ctx context.Context, base string) error{
		"a command": func(_ context.Context, base string) error {
			return (&hosts.Conn{Base: base}).Do("GET", "/v1/whoami", nil, nil)
		},
		"a file": func(ctx context.Context, base string) error {
			resp, err := (&hosts.Conn{Base: base}).Open(ctx, "GET", "/v1/file", nil, nil)
			if err == nil {
				io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
			}
			return err
		},
		"a probe":           func(ctx context.Context, base string) error { _, err := hosts.ProbeWhoami(ctx, base); return err },
		"the fleet's names": func(ctx context.Context, base string) error { fetchInstall(ctx, base); return nil },
	} {
		t.Run(name, func(t *testing.T) {
			srv := countConns(t)
			for range 20 {
				if err := ask(t.Context(), srv.URL); err != nil {
					t.Fatal(err)
				}
			}
			for end := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				open, _, made := srv.counts()
				if open == 0 && made > 0 {
					return
				}
				if time.Now().After(end) {
					t.Fatalf("%d of %d connections are left", open, made)
				}
			}
		})
	}
}
