package runtime

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/reflex"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// A session, and a command a model has the shell run, cannot sign a message.
func TestSessionsHoldNoSigningSecret(t *testing.T) {
	secrets := map[string]string{"WHATSAPP_WEBHOOK_SECRET": "wa-signs", "TYPESAFE_API_KEY": "jev-pays", "FORM_HMAC": "route-signs", "OTHER_JEV": "jev-too", "GCHAT_INBOUND": "bridge-posts"}
	for k, v := range secrets {
		t.Setenv(k, v)
	}
	t.Setenv("SOME_SERVICE_KEY", "its-value")
	t.Setenv("ANTHROPIC_API_KEY", "the-gateway")
	core, logs := observer.New(zap.InfoLevel)
	withholdSecrets(&config.KarmaxConfig{Reflex: reflex.Config{APIKey: "jev-too"},
		Comms:    config.CommsConfig{Channels: []config.ChannelConfig{{Settings: map[string]string{"inbound_token": "bridge-posts"}}}},
		Webhooks: config.WebhooksConfig{Routes: []config.WebhookRouteConfig{{Secret: "route-signs"}}}}, "wa-signs", zap.New(core))

	env := harnessEnviron()
	res, err := (&builtin.ShellTool{}).Execute(t.Context(), map[string]any{"command": "env; echo $MINE", "env": map[string]any{"MINE": "given"}})
	if err != nil {
		t.Fatal(err)
	}
	shell := fmt.Sprint(res.Output)
	for name, v := range secrets {
		if strings.Contains(strings.Join(env, "\n"), v) || strings.Contains(shell, v) {
			t.Errorf("%s reaches a session or its shell", name)
		}
	}
	if !strings.Contains(shell, "given") || !strings.Contains(shell, "PATH=") || slices.Contains(env, "SOME_SERVICE_KEY=its-value") || slices.Contains(env, "ANTHROPIC_API_KEY=the-gateway") {
		t.Error("the rest of the environment is not what it was")
	}
	line := ""
	for _, l := range logs.All() {
		line += fmt.Sprint(l.Message, l.ContextMap())
	}
	if !strings.Contains(line, "SOME_SERVICE_KEY") || !strings.Contains(line, "TYPESAFE_API_KEY") || strings.Contains(line, "its-value") || strings.Contains(line, "jev-pays") {
		t.Errorf("logged %q", line)
	}
}
