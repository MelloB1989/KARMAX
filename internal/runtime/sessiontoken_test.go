package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

const (
	madeUpFull    = "made-up-operator-token"
	madeUpSession = "made-up-session-token"
	madeUpWorker  = "made-up-work-token"
)

// sessionRuntime is a runtime that starts sessions with a stand-in for claude,
// which writes its environment to $PWD/env. Nothing else is on PATH.
func sessionRuntime(t *testing.T) *KarmaxRuntime {
	t.Helper()
	home, bin := t.TempDir(), t.TempDir()
	script := "#!/bin/bash\n/usr/bin/env > \"$PWD/env\"\n" +
		"case \" $* \" in *\" stream-json \"*) ;; *) /usr/bin/env > \"$HOME/env\"; echo answered; exit 0;; esac\n" +
		"while IFS= read -r line; do\n" +
		"  echo '{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"ok\",\"num_turns\":1,\"duration_ms\":10,\"usage\":{}}'\n" +
		"done\n"
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("PATH", bin)
	s, err := store.New(filepath.Join(home, "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	cfg := &config.KarmaxConfig{Harness: config.HarnessConfig{Enabled: true, Binary: filepath.Join(bin, "claude"), WorkdirRoot: filepath.Join(home, "sessions")}}
	cfg.Karmax.DataDir = filepath.Join(home, ".karmax")
	return &KarmaxRuntime{store: s, log: zap.NewNop(), cfg: cfg, who: identity.New("", nil),
		memory:          memory.NewFactory(filepath.Join(home, "memory"), s, zap.NewNop()),
		apiBrowserToken: madeUpSession, apiWorkerToken: madeUpWorker, apiBaseURL: "http://127.0.0.1:1"}
}

// tokenIn is the token of an environment, and whose it is.
func tokenIn(env []string) (string, sessiontoken.Bearer) {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "KARMAX_API_TOKEN="); ok {
			return sessiontoken.Read(v)
		}
	}
	return "", sessiontoken.Bearer{}
}

func readEnv(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "env"))
	if err != nil {
		t.Fatalf("the session left no environment: %v", err)
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

func TestASupervisorSessionGetsItsOwnTokenAndNoSecret(t *testing.T) {
	rt := sessionRuntime(t)
	secrets := map[string]string{"KARMAX_API_TOKEN": madeUpFull, "KARMAX_VOICE_ANTHROPIC_API_KEY": "made-up-voice-key",
		"KARMAX_VOICE_BEDROCK_API_KEY": "made-up-voice-bedrock", "WHATSAPP_WEBHOOK_SECRET": "made-up-hook", "GITLOOM_API_KEY": "made-up-memory-key",
		"AWS_SECRET_ACCESS_KEY": "made-up-aws-key", "NOBODY_THOUGHT_OF_IT": "made-up-new-one"}
	for k, v := range secrets {
		t.Setenv(k, v)
	}
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "made-up-login")
	sup := rt.startHarness()
	t.Cleanup(sup.Shutdown)

	for kind, token := range map[string]string{
		"orchestrator": madeUpWorker, "agent": madeUpWorker, "task": madeUpWorker, "hard": madeUpWorker, "chat": madeUpWorker,
		"gateway": madeUpSession, "summary": madeUpSession, "extract": madeUpSession, "memory": madeUpSession, "voice": madeUpSession,
		"a kind nobody knows":                     madeUpSession,
		harnessKindFor("review") + " of a helper": madeUpSession, harnessKindFor("main") + " of a helper": madeUpSession,
	} {
		t.Run(kind, func(t *testing.T) {
			dir, key := t.TempDir(), "k:"+kind
			if k, helper := strings.CutSuffix(kind, " of a helper"); helper {
				key, kind = "api/review/a/1", k // karmahelper's own key
			}
			if _, err := sup.SendWith(context.Background(), key, kind, "hi", harness.Options{Workdir: dir}); err != nil {
				t.Fatal(err)
			}
			env := readEnv(t, dir)
			for name, v := range secrets {
				if strings.Contains(strings.Join(env, "\n"), v) {
					t.Errorf("the session holds the value of %s", name)
				}
			}
			if got, who := tokenIn(env); got != token || !strings.HasPrefix(who.Session, "run-") {
				t.Errorf("the session's token is not its kind's, or names no run (%q)", who.Session)
			}
			for _, want := range []string{WorkActorEnv + "=" + workActorOf(key, kind), "KARMAX_API_URL=http://127.0.0.1:1", "CLAUDE_CODE_OAUTH_TOKEN=made-up-login", "HOME=" + os.Getenv("HOME")} {
				if !slices.Contains(env, want) {
					t.Errorf("the session lacks %s", want)
				}
			}
		})
	}
}

// With the API off there is no token to give, and an unset variable would make
// the karmax command read the operator's from ~/.karmax/.env.
func TestWithoutAnAPIASessionsTokenIsEmptyNotUnset(t *testing.T) {
	rt := &KarmaxRuntime{}
	for _, kind := range []string{"orchestrator", "gateway"} {
		if got := rt.sessionEnv("k", kind, "run-1"); !slices.Equal(got, []string{"KARMAX_API_TOKEN=", WorkActorEnv + "=" + workActorOf("k", kind)}) {
			t.Errorf("%s: %q", kind, got)
		}
	}
}

func TestTheTransportFallbackGetsTheSessionToken(t *testing.T) {
	rt := sessionRuntime(t)
	t.Setenv("KARMAX_API_TOKEN", madeUpFull)
	if out, err := rt.transportFallback(context.Background(), "hi"); err != nil || !strings.Contains(out, "answered") {
		t.Fatalf("%q, %v", out, err)
	}
	if env := readEnv(t, os.Getenv("HOME")); !slices.Contains(env, "KARMAX_API_TOKEN="+madeUpSession) {
		t.Error("the fallback was not given the session token")
	}
}

// A route's secret in karmax.yaml may come from a variable of any name.
func TestAConfiguredSecretDoesNotPassByName(t *testing.T) {
	cfg := &config.KarmaxConfig{}
	cfg.Webhooks.Routes = []config.WebhookRouteConfig{{Secret: "made-up-route-secret"}}
	cfg.Comms.Channels = []config.ChannelConfig{{Settings: map[string]string{"inbound_token": "made-up-inbound"}}}
	withholdSecrets(cfg, "made-up-hook-2", zap.NewNop())
	t.Setenv("KARMAX_HARNESS_ENV_PASSTHROUGH", "ONE,TWO,THREE,FOUR")
	t.Setenv("ONE", "made-up-route-secret")
	t.Setenv("TWO", "made-up-inbound")
	t.Setenv("THREE", "made-up-hook-2")
	t.Setenv("FOUR", "fine")
	env := strings.Join(harnessEnviron(), "\n")
	if strings.Contains(env, "made-up") || !strings.Contains(env, "FOUR=fine") {
		t.Error("a configured secret was handed on, or a named variable was not")
	}
}

// The tokens a runtime gives its sessions are the ones its API knows.
func TestTheAPIKnowsTheSessionsTokens(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir()) // no wacli, gog or claude of this machine
	t.Setenv("KARMAX_API_TOKEN", madeUpFull)
	t.Setenv("KARMAX_WORKDIR", home)
	cfg := &config.KarmaxConfig{Agents: []config.AgentDefConfig{{ID: "a"}}}
	cfg.Karmax.DataDir = filepath.Join(home, ".karmax")
	cfg.API.Enabled = true
	cfg.Webhooks.Routes = []config.WebhookRouteConfig{{Secret: "made-up-wired-secret"}}
	t.Setenv("KARMAX_HARNESS_ENV_PASSTHROUGH", "WIRED")
	t.Setenv("WIRED", "made-up-wired-secret")
	rt, err := New(cfg, zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rt.store.Close() })
	if strings.Contains(strings.Join(harnessEnviron(), " "), "made-up-wired-secret") {
		t.Error("a route's secret is handed on")
	}
	shell, _ := rt.tools.Get("shell.exec")
	res, err := shell.Execute(context.Background(), map[string]any{"command": "/bin/bash", "args": []any{"-c", "echo token=$KARMAX_API_TOKEN"}})
	if out := fmt.Sprint(res.Output); err != nil || !strings.Contains(out, "token="+rt.apiWorkerToken) {
		t.Errorf("shell.exec does not run with the worker token: %v", err)
	}
	for kind, route := range map[string]string{"orchestrator": "/api/memory/entries?limit=10000", "gateway": "/api/tools"} {
		token, _ := strings.CutPrefix(rt.sessionEnv("k", kind, "run-1")[1], "KARMAX_API_TOKEN=")
		if token == madeUpFull {
			t.Fatalf("%s was given the operator's token", kind)
		}
		for path, want := range map[string]int{route: http.StatusOK, "/api/access": http.StatusForbidden} {
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set("Authorization", "Bearer "+token)
			w := httptest.NewRecorder()
			rt.api.Handler().ServeHTTP(w, r)
			if w.Code != want {
				t.Errorf("%s: GET %s: %d %s, want %d", kind, path, w.Code, w.Body, want)
			}
		}
	}
}
