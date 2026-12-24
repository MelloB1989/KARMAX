package safety

import (
	"strings"
	"testing"
)

// The planted secrets are put together here, so that none of them is written
// out in the repository.
var (
	mixed32 = "q7Rk2ZpX9vLm" + "4TbN8wYc3HsJ" + "6DfG1aQe"
	mixed40 = "wJ4lrX7tnF2MI/K9" + "MDbG/bP3xRfiC8YzQ5kLp2vT" // the shape of an AWS secret key
	b64url  = "eyJhbGciOiJIUzI1NiJ9"
	hex64   = "9f86d081884c7d65" + "9a2feaa0c55ad015" + "a3bf4f1b2b0b822c" + "d15d6c15b0f00a08"
)

func TestMaskRemovesPlantedSecrets(t *testing.T) {
	planted := map[string]struct{ text, secret string }{
		"GitHub token":           {"use ghp_" + mixed32 + " for the clone", "ghp_" + mixed32},
		"GitHub fine-grained":    {"github_pat_11AB_" + mixed32, mixed32},
		"GitLab token":           {"glpat-" + mixed32[:20], mixed32[:20]},
		"OpenAI style":           {"it is sk-proj-" + mixed32 + ".", mixed32},
		"Anthropic style":        {"sk-ant-api03-" + mixed32, mixed32},
		"GitLoom":                {"the memory key gl_" + mixed32[:16], mixed32[:16]},
		"AWS key id":             {"id AKIA" + "Q3EGH7XYZ2MNBV5K was used", "Q3EGH7XYZ2MNBV5K"},
		"AWS secret":             {"aws_secret_access_key = " + mixed40, mixed40},
		"AWS secret, exported":   {"AWS_SECRET_ACCESS_KEY=" + mixed40, mixed40},
		"Slack bot":              {"xoxb-1234567890-" + mixed32[:20], mixed32[:20]},
		"Google API key":         {"AIza" + mixed32 + "abc", mixed32},
		"Google access token":    {"ya29." + mixed32, mixed32},
		"Stripe":                 {"sk_live_" + mixed32[:24], mixed32[:24]},
		"Telegram bot":           {"bot 8123456789:AA" + mixed32 + "x", mixed32},
		"JWT":                    {b64url + "." + b64url + "." + mixed32, mixed32},
		"private key":            {"-----BEGIN RSA PRIVATE KEY-----\nMIIabc" + mixed32 + "\n-----END RSA PRIVATE KEY-----", mixed32},
		"private key, cut short": {"-----BEGIN PRIVATE KEY-----\nMIIabc" + mixed32, mixed32},
		"bearer header":          {"Authorization: Bearer " + mixed32, mixed32},
		"basic auth header":      {"Authorization: Basic dXNlcjpwYXNzd29yZDEyMw==", "dXNlcjpwYXNzd29yZDEyMw=="},
		"URL password":           {"postgres://app:s3cr3tpw@db.example.com/main", "s3cr3tpw"},
		"URL token":              {"https://example.com/hook?token=" + mixed32[:20] + "&x=1", mixed32[:20]},
		"signed URL":             {"https://b.s3.example.com/f?X-Amz-Signature=" + hex64, hex64},
		"Slack webhook":          {"https://hooks.slack.com/services/T000/B000/" + mixed32[:24], mixed32[:24]},
		"pass, typed":            {"login ops pass: Tr0ub" + "4dor&3 ok", "Tr0ub4dor&3"},
		"environment line":       {"GITHUB_TOKEN=" + mixed32[:20], mixed32[:20]},
		"exported key":           {"export SERVICE_KEY='" + mixed32[:20] + "'", mixed32[:20]},
		"JSON":                   {`{"client_secret":"` + mixed32[:20] + `"}`, mixed32[:20]},
		"api key in words":       {"the API key is " + mixed32[:16], mixed32[:16]},
		"hex, named":             {"api_key: 9f86d081884c7d659a2feaa0c55ad015", "9f86d081884c7d659a2feaa0c55ad015"},
		"URL key":                {"https://example.com/v1?a=1&key=" + mixed32[:20], mixed32[:20]},
		"wallet private key":     {"private key: 0x" + hex64, hex64},
		"refresh token":          {"refresh_token: " + mixed32, mixed32},
		"auth token in words":    {"the auth token was " + mixed32[:24], mixed32[:24]},
		"npm token":              {"npm_" + mixed32, mixed32},
		"Discord webhook":        {"https://discord.com/api/webhooks/1234/" + mixed32, mixed32},
		"password, symbols":      {"pwd=Ab&c#1!xZ9 and more", "Ab&c#1!xZ9"},
		"password, random":       {"the wifi password is " + mixed32[:18], mixed32[:18]},
		"password, with a plus":  {"Password: " + mixed32[:14] + "+7. Sign in once", mixed32[:14]},
		"Shopify":                {"shopify gave us shp" + "at_" + hex64[:32], hex64[:32]},
		"PyPI":                   {"upload with py" + "pi-" + mixed32 + mixed32, mixed32},
		"Vault":                  {"vault is hv" + "s." + mixed32, mixed32},
		"Docker":                 {"login with dckr" + "_pat_" + mixed32[:27], mixed32[:27]},
		"Linear":                 {"linear is lin" + "_api_" + mixed32, mixed32},
		"Postman":                {"PM" + "AK-" + hex64[:24] + "-" + hex64[:34], hex64[:34]},
		"Grafana":                {"grafana gl" + "sa_" + mixed32 + "_1a2b3c4d", mixed32},
		"Groq":                   {"groq is gs" + "k_" + mixed32, mixed32},
		"Figma":                  {"figma is fi" + "gd_" + mixed32, mixed32},
		"Square":                 {"square uses sq0" + "atp-" + mixed32[:22], mixed32[:22]},
		"Databricks":             {"databricks is da" + "pi" + hex64[:32], hex64[:32]},
		"storage account key":    {"AccountName=demo;AccountKey=" + mixed40 + mixed40 + "==;EndpointSuffix=x", mixed40},
		"auth token, hex":        {"the auth token: " + hex64[:32], hex64[:32]},
		"npmrc":                  {"//registry.example.org/:_auth" + "Token=" + mixed32, mixed32},
		"tailnet key":            {"tskey-auth-" + mixed32[:20], mixed32[:20]},
	}
	if len(planted) < 40 {
		t.Fatalf("only %d", len(planted))
	}
	for name, c := range planted {
		got := Mask(c.text)
		if strings.Contains(got, c.secret) || !strings.Contains(got, Masked) {
			t.Errorf("%s: %q was left as %q", name, c.text, got)
		}
		if len(Secrets(c.text)) == 0 {
			t.Errorf("%s: Secrets did not report it", name)
		}
		if again := Mask(got); again != got {
			t.Errorf("%s: masking twice changed %q to %q", name, got, again)
		}
	}
}

func TestMaskKeepsTheWordsAroundASecret(t *testing.T) {
	got := Mask("The portal password is Tr0ub" + "4dor&3, and Priya has the login.")
	if got != "The portal password is "+Masked+", and Priya has the login." {
		t.Errorf("got %q", got)
	}
	got = Mask("https://example.com/hook?token=" + mixed32[:20] + "&room=7")
	if got != "https://example.com/hook?token="+Masked+"&room=7" {
		t.Errorf("got %q", got)
	}
}

func TestMaskLeavesOrdinaryTextAlone(t *testing.T) {
	for _, text := range []string{
		"",
		"fixed in commit 3ce9145c2b7f0a1d4e5f60718293a4b5c6d7e8f9",
		"image sha256:9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08",
		"task 550e8400-e29b-41d4-a716-446655440000 is done",
		"item w_01JGQ7ZK3M8N4P5R6S7T8V9W0X and note n_01JGQ7ZK3M8N4P5R6S7T8V9W0X",
		"conv:gchat:AAQAxYz1234-0a1b2c3d4e5f",
		"message 3EB0C767D26A8B4C5F1E9A7D3B",
		"https://docs.google.com/document/d/1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms/edit#gid=0",
		"the sheet id is 1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms",
		"https://example.com/a/b?page=2&sort=updated_at&resourcekey=0-abc",
		"arn:aws:iam::123456789012:role/deploy-production-role-for-the-api",
		"facts/people/omar-haddad.md#2026-08-13-omar-runs-delivery-for-the-contoso-account",
		"fleet/session/memory-writes-2026-12-24-second-attempt-at-the-outbox",
		"TestX509CertificateValidationFailsWhenTheChainHasExpired",
		"<CAF1x2Y3z4A5b6C7d8E9f0G1h2I3j4K5l6M7n8@mail.example.com>",
		"The API key lives in .env, do not commit it.",
		"the token is expired; ask Priya for a new one",
		"password: required",
		"--- PASS: TestRetryV2 (0.00s)",
		"tests pass: 12of12ok",
		"The password is stored in the vault.",
		"The password was changed on 2026-12-01.",
		"password=$DB_PASSWORD",
		"key_env: GITLOOM_API_KEY",
		"token: 128000 of context",
		"the secret is to start early",
		"PIN code 560034, and the pinned memory",
		"call +15550100 at 4821 Main Street",
		"a basic responsibility of the bearer of bad news",
		"The deal is 2 lakh for 6 reports over 3 months.",
		"invoice INV-2026-000482913 is paid",
	} {
		if got := Mask(text); got != text {
			t.Errorf("masked ordinary text (%v):\n  %q\n  %q", Secrets(text), text, got)
		}
	}
}

func TestAFilterMasksTheValuesItKnows(t *testing.T) {
	f := NewFilter(mixed32[:18], "short", "plain-looking-value", mixed32)
	got := f.Mask("it is " + mixed32 + ", or " + mixed32[:18] + ", in short, a plain-looking-value")
	if got != "it is "+Masked+", or "+Masked+", in short, a plain-looking-value" {
		t.Errorf("got %q", got)
	}
}

func TestTheDaemonsOwnCredentialsAreKnownValues(t *testing.T) {
	f := NewFilter(knownFromEnv([]string{
		"SOME_API_TOKEN=" + mixed32[:20], "DB_PASSWORD=pass-phrase-long",
		"SOME_TOKEN_FILE=/etc/token", "TOKEN_PATH=/etc/token", "KEY_ENV=GITLOOM_API_KEY",
		"PATH=/usr/bin", "API_KEY=", "MY_SECRET=short", "OTHER_KEY=" + hex64[:32],
	})...)
	in := "a " + mixed32[:20] + " b " + hex64[:32] + " c pass-phrase-long d /etc/token e short"
	if got := f.Mask(in); got != "a "+Masked+" b "+Masked+" c pass-phrase-long d /etc/token e short" {
		t.Errorf("got %q", got)
	}
}

// A value that is only called a secret may be ordinary, so it stays and is
// told of.
func TestAWeakValueIsToldOfNotMasked(t *testing.T) {
	for text, class := range map[string]string{
		"The portal password is hunter42": "password",
		"OTP was 482913, used already":    "one-time code",
		"the OTP is 482 913.":             "one-time code",
		"her UPI PIN is 4821":             "PIN",
		"CVV is 482":                      "PIN",
		"the door passcode is 48291":      "password",
		"api_key: 9f86d081884c":           "named key",
	} {
		if got := Mask(text); got != text {
			t.Errorf("%q became %q", text, got)
		}
		if got := Suspected(text); len(got) != 1 || got[0] != class {
			t.Errorf("%q: %q, want %s", text, got, class)
		}
	}
	for _, text := range []string{"password: required", "The API key lives in .env", "ghp_" + mixed32, "The secret is starting early."} {
		if got := Suspected(text); len(got) != 0 {
			t.Errorf("%q: %q", text, got)
		}
	}
}
