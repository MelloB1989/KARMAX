package fleetd

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/config"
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
