package fleetd

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
	"github.com/MelloB1989/karmax/fleet/internal/server"
)

func TestAConsoleTokenValueMayNotBeTheFullOrRelayOne(t *testing.T) {
	cfg, err := config.Parse([]byte("home: /h\nhosts: {k: {exec: [docker]}}\norchestrator: {host: k, token_env: O}\n" +
		"console: {host: k, fleetd_url: 'http://f:1', token_env: CONSOLE_TOKEN}\nagents: {agent-01: {host: k, token_env: T}}"))
	if err != nil {
		t.Fatal(err)
	}
	for name, tk := range map[string]server.Tokens{
		"full":  {Full: "s3cret", Relay: "r", Console: "s3cret"},
		"relay": {Full: "f", Relay: "s3cret", Console: "s3cret"},
	} {
		err := checkTokens(tk, cfg)
		if err == nil || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: err = %v (want a refusal that does not echo the value)", name, err)
		}
	}
	if err := checkTokens(server.Tokens{Full: "f", Relay: "r", Console: "c"}, cfg); err != nil {
		t.Errorf("distinct tokens refused: %v", err)
	}
	// No console token set (or an unset relay token) is not a collision.
	if err := checkTokens(server.Tokens{Full: "f"}, cfg); err != nil {
		t.Errorf("unset tokens refused: %v", err)
	}
}

// fleetd keeps only the operator's token's sha256: a hash that is not one, or is another token's, is refused.
func TestTheOperatorTokenIsKeptAsItsHash(t *testing.T) {
	cfg, err := config.Parse([]byte("home: /h\nhosts: {k: {exec: [docker]}}\norchestrator: {host: k, token_env: O}\nagents: {agent-01: {host: k, token_env: T}}"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		tk   server.Tokens
		ok   bool
	}{
		{"its own", server.Tokens{Full: "f", Relay: "r", OperatorSHA256: server.TokenSHA256("op")}, true},
		{"unset", server.Tokens{Full: "f"}, true},
		{"the full token's", server.Tokens{Full: "f", OperatorSHA256: server.TokenSHA256("f")}, false},
		{"the relay token's", server.Tokens{Full: "f", Relay: "r", OperatorSHA256: server.TokenSHA256("r")}, false},
		{"the token itself", server.Tokens{Full: "f", OperatorSHA256: "op"}, false},
		{"short", server.Tokens{Full: "f", OperatorSHA256: server.TokenSHA256("op")[:40]}, false},
	} {
		if err := checkTokens(c.tk, cfg); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

// The quota read is a switch of its own: the gateway's leaves it alone.
func TestTheQuotaReadHasItsOwnSwitch(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		_, _ = io.WriteString(w, `{"ok":true,"output":{"rate_limits":{"five_hour":{"used":"42%"}}}}`)
	}))
	defer srv.Close()
	off := false
	for _, x := range []struct {
		c    config.Karmax
		asks int32
	}{{config.Karmax{}, 1}, {config.Karmax{Gateway: &off}, 1}, {config.Karmax{Quota: &off}, 0}} {
		asked.Store(0)
		q := harnessQuota(context.Background(), x.c, outbound.Karmax{APIURL: srv.URL})
		if asked.Load() != x.asks || (q != nil) != (x.asks == 1) {
			t.Errorf("gateway %v, quota %v: asked %d times, got %+v", x.c.GatewayOn(), x.c.QuotaOn(), asked.Load(), q)
		}
	}
}

func TestNamedOperatorsAreHeldAgainstTheAdmins(t *testing.T) {
	file := filepath.Join(t.TempDir(), "fleet.db")
	db, err := ledger.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() // a running fleetd has it open
	for login, role := range map[string]fleetapi.Role{"ada@example.com": fleetapi.RoleAdmin, "bob@example.com": fleetapi.RoleGuest} {
		if err := db.Tag(fleetapi.Device{StableID: login, Name: login, Login: login, Role: role, TaggedAt: time.Now(), TaggedBy: "operator"}); err != nil {
			t.Fatal(err)
		}
	}
	l, err := ledger.ReadDevices(file)
	if err != nil || len(l) != 2 {
		t.Fatalf("%v %v", l, err)
	}
	cfg := &config.Config{Requests: config.Requests{Operators: []string{"ada@example.com", "bob@example.com"}}}
	if says, err := namedOperators(cfg, l); err != nil || !strings.HasSuffix(says, ": bob@example.com") {
		t.Errorf("%q %v", says, err)
	}
	cfg.Requests.Operators = []string{"bob@example.com"}
	if _, err := namedOperators(cfg, l); err == nil {
		t.Error("nobody is left, and it says nothing")
	}
}
