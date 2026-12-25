package runtime

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/webhook"
	"go.uber.org/zap"
)

// The paths under same_body_once in karmax.yaml reach the webhook server, for
// a route a loop adds as well, and every other route keeps both events.
func TestSameBodyOnceIsReadFromTheConfig(t *testing.T) {
	if !alone(t) {
		return
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir()) // no wacli, gog or claude of this machine
	t.Setenv("KARMAX_WORKDIR", home)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	path := filepath.Join(home, "karmax.yaml")
	if err := os.WriteFile(path, fmt.Appendf(nil, `
karmax: {data_dir: %q}
agents: [{id: a}]
webhooks:
  enabled: true
  host: 127.0.0.1
  port: %d
  routes: [{path: /once}, {path: /each}]
  same_body_once: [/once, /of-a-loop]
`, filepath.Join(home, ".karmax"), port), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	rt, err := New(cfg, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rt.store.Close() })
	if err := rt.webhooks.AddRoute(webhook.WebhookRoute{Path: "/of-a-loop", Method: "*"}); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	go rt.webhooks.Start(ctx)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	for deadline := time.Now().Add(20 * time.Second); ; {
		c, err := net.Dial("tcp", addr)
		if err == nil {
			c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, p := range []string{"/once", "/once", "/of-a-loop", "/of-a-loop", "/each", "/each"} {
		res, err := http.Post("http://"+addr+p, "application/json", strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: %d", p, res.StatusCode)
		}
	}
	got, err := rt.store.LogEventsAfter(store.DefaultWorkspace, 0, []string{string(bus.EventWebhookFired)}, 10)
	if err != nil || len(got) != 4 {
		t.Errorf("%d events, %v, want 1 of /once, 1 of /of-a-loop, 2 of /each", len(got), err)
	}
}
