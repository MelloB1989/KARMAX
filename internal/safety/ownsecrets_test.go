package safety

import (
	"slices"
	"strings"
	"testing"
)

// daemonSecrets are made-up values under the names KARMAX's own secrets have.
var daemonSecrets = map[string]string{
	"KARMAX_API_TOKEN": "made-up-api-token", "KARMAX_FLEET_APPROVALS_TOKEN": "made-up-approvals-token", "KARMAX_VOICE_ANTHROPIC_API_KEY": "made-up-voice-key",
	"KARMAX_VOICE_BEDROCK_API_KEY": "made-up-voice-bedrock", "KARMAX_DB_URL": "postgres://k:made-up-password@db/k",
	"WHATSAPP_WEBHOOK_SECRET": "made-up-wa-hook", "FLEET_WEBHOOK_SECRET": "made-up-fleet-hook",
	"YOUTRACK_WEBHOOK_TOKEN": "made-up-yt-hook", "GITLOOM_API_KEY": "made-up-memory-key", "SARVAM_API_KEY": "made-up-speech-key",
	"GOOGLE_API_KEY": "made-up-google-key", "TYPESAFE_API_KEY": "made-up-decision-key", "KARMA_ANTHROPIC_BEDROCK": "made-up-bedrock",
	"ANTHROPIC_API_KEY": "made-up-anthropic", "ANTHROPIC_AUTH_TOKEN": "made-up-gateway", "OPENAI_API_KEY": "made-up-openai",
	"AZURE_OPENAI_API_KEY": "made-up-azure", "SLACK_BOT_TOKEN": "made-up-slack", "SMTP_PASS": "made-up-mail",
}

func setAll(t *testing.T, env map[string]string) {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}
}

// environments are the two a session can start from.
var environments = map[string]func() []string{"ChildEnv": ChildEnv, "HarnessEnv": HarnessEnv}

// leaked names the secrets whose value is in env, whatever it is called there.
func leaked(env []string, secrets map[string]string) (names []string) {
	all := strings.Join(env, "\n")
	for name, v := range secrets {
		if strings.Contains(all, v) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func TestASessionInheritsNoSecret(t *testing.T) {
	setAll(t, daemonSecrets)
	unheardOf := map[string]string{"AWS_ACCESS_KEY_ID": "made-up-aws-id", "AWS_SECRET_ACCESS_KEY": "made-up-aws-key",
		"SOME_NEW_SERVICE": "made-up-new-one", "STRIPE_LIVE": "made-up-payments"}
	setAll(t, unheardOf)
	for name, env := range environments {
		if got := leaked(env(), daemonSecrets); len(got) > 0 {
			t.Errorf("%s hands on %q", name, got)
		}
		if got := leaked(env(), unheardOf); len(got) > 0 {
			t.Errorf("%s hands on %q, which nobody listed", name, got)
		}
	}
}

func TestASessionKeepsWhatItsToolsNeed(t *testing.T) {
	need := map[string]string{
		"PATH": "/usr/bin", "HOME": "/home/someone", "LANG": "en_US.UTF-8",
		"CLAUDE_CONFIG_DIR": "/home/someone/.claude-b", "CLAUDE_CODE_OAUTH_TOKEN": "made-up-login",
		"XDG_RUNTIME_DIR": "/run/user/1000", "DBUS_SESSION_BUS_ADDRESS": "unix:path=/run/user/1000/bus", // systemd-run --user
		"SSH_AUTH_SOCK": "/run/agent", "AWS_REGION": "eu-west-1", "AWS_PROFILE": "work", "FLEET_NAME": "desk",
		"GOOGLE_WORKSPACE_CLI_CONFIG_DIR": "/home/someone/.config/gws", "GOOGLE_WORKSPACE_CLI_KEYRING_BACKEND": "file",
		"KARMAX_WACLI_API_URL": "http://127.0.0.1:1", "ANTHROPIC_MODEL": "opus",
	}
	setAll(t, need)
	env := ChildEnv()
	for k, v := range need {
		if !slices.Contains(env, k+"="+v) {
			t.Errorf("a session lost %s", k)
		}
	}
}

func TestThePassthroughIsNotForKARMAXsOwnSecrets(t *testing.T) {
	setAll(t, daemonSecrets)
	t.Setenv("KARMAX_MAIL_PASSWORD", "s3cr3t") // too short to be known by its value
	names := []string{"SOME_TOOL_KEY", "MY_COPY", " AWS_ACCESS_KEY_ID ", "KARMAX_MAIL_PASSWORD"}
	for name := range daemonSecrets {
		names = append(names, name)
	}
	t.Setenv("KARMAX_HARNESS_ENV_PASSTHROUGH", strings.Join(names, ","))
	t.Setenv("SOME_TOOL_KEY", "made-up-tool-key")
	t.Setenv("AWS_ACCESS_KEY_ID", "made-up-aws-id")
	t.Setenv("MY_COPY", daemonSecrets["KARMAX_API_TOKEN"]) // the same secret under another name
	for name, env := range environments {
		if got := leaked(env(), daemonSecrets); len(got) > 0 {
			t.Errorf("%s hands on %q", name, got)
		}
		if slices.Contains(env(), "KARMAX_MAIL_PASSWORD=s3cr3t") {
			t.Errorf("%s hands on a short secret", name)
		}
		for _, want := range []string{"SOME_TOOL_KEY=made-up-tool-key", "AWS_ACCESS_KEY_ID=made-up-aws-id"} {
			if !slices.Contains(env(), want) {
				t.Errorf("%s lost %s, which the operator named", name, want)
			}
		}
	}
}

// Claude Code signs in through Bedrock with the AWS keys, so a session has
// them then and only then.
func TestACloudLoginReachesTheSessionOnlyWhenItIsOn(t *testing.T) {
	keys := map[string]string{"AWS_ACCESS_KEY_ID": "made-up-aws-id", "AWS_SECRET_ACCESS_KEY": "made-up-aws-key",
		"AWS_SESSION_TOKEN": "made-up-aws-session", "AWS_BEARER_TOKEN_BEDROCK": "made-up-bearer"}
	setAll(t, keys)
	setAll(t, daemonSecrets)
	for _, off := range []string{"", "0", "false"} {
		t.Setenv("CLAUDE_CODE_USE_BEDROCK", off)
		if got := leaked(ChildEnv(), keys); len(got) > 0 {
			t.Errorf("switch %q: a session holds %q", off, got)
		}
	}
	t.Setenv("CLAUDE_CODE_USE_BEDROCK", "1")
	env := ChildEnv()
	if got := leaked(env, keys); len(got) != len(keys) || !slices.Contains(env, "CLAUDE_CODE_USE_BEDROCK=1") {
		t.Errorf("Bedrock is on and a session holds only %q", got)
	}
	if got := leaked(env, daemonSecrets); len(got) > 0 {
		t.Errorf("Bedrock is on and a session holds %q", got)
	}
	// One key for both is still the login's.
	t.Setenv("KARMAX_VOICE_BEDROCK_API_KEY", keys["AWS_BEARER_TOKEN_BEDROCK"])
	if !slices.Contains(ChildEnv(), "AWS_BEARER_TOKEN_BEDROCK="+keys["AWS_BEARER_TOKEN_BEDROCK"]) {
		t.Error("the login lost its key because KARMAX uses the same one")
	}
}

func TestWithheldEnvNamesAndNeverQuotes(t *testing.T) {
	setAll(t, daemonSecrets)
	t.Setenv("PATH", "/usr/bin")
	got := WithheldEnv()
	for name := range daemonSecrets {
		if !slices.Contains(got, name) {
			t.Errorf("%s is withheld and not named", name)
		}
	}
	if slices.Contains(got, "PATH") {
		t.Error("PATH is handed on and named as withheld")
	}
	if l := leaked(got, daemonSecrets); len(l) > 0 {
		t.Errorf("the values of %q are in the list", l)
	}
}
