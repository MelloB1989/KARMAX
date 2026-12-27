package agentwatch

import (
	"encoding/json"
	"math/rand"
	"strings"
	"testing"
	"time"
)

// Whatever an agent wrote: no panic, no long time.
func TestReview2BlankBreaksOnNothing(t *testing.T) {
	bits := []string{"token", "password", "key", "SECRET", "API_KEY", "x", "abc123def456ghi", "=", ":", ":=", "=>", "==", "===", "!=", "\"", "'", "`", "\\", "\\\"", "\\\\", "(", ")", "[", "]", "{", "}", "<", ">", "|", "- ", "\n", "\n  ", " ", "\t", ",", ";", "&", "é", "🌙", "\xff", ".env", "<<EOF\n", "EOF", "echo ", "name", "value", "is ", "--", "set ", "[hidden]", "://", "@", "user"}
	r := rand.New(rand.NewSource(7))
	until := time.Now().Add(5 * time.Second)
	for n := 0; time.Now().Before(until); n++ {
		var b strings.Builder
		for i := r.Intn(30); i >= 0; i-- {
			b.WriteString(bits[r.Intn(len(bits))])
		}
		s := b.String()
		func() {
			defer func() {
				if e := recover(); e != nil {
					t.Fatalf("%q: %v", s, e)
				}
			}()
			Blank(s)
			in, _ := json.Marshal(map[string]any{"command": s, "token": s, "a": []string{s, s}})
			out := Input("Bash", string(in), Blank)
			if !json.Valid([]byte(out)) && len(out) < 4000 {
				t.Fatalf("not JSON: %q", out)
			}
		}()
	}
}

func TestReview2BlankIsQuickOnLongTexts(t *testing.T) {
	for _, unit := range []string{"token ", "token=", "password: [", "key(", "\"token\", ", "{", "\\", "token:\n", "'", "a", "value: x, name: ", "https://", "<<EOF\n", ".env ", "secret={", "x@", "pass=\"", "id_rsa", "token: |\n "} {
		s := strings.Repeat(unit, (256<<10)/len(unit))
		at := time.Now()
		Blank(s)
		if d := time.Since(at); d > 20*costLimitSeconds*time.Second {
			t.Errorf("256 KB of %q: %v", unit, d)
		}
	}
}

func TestReview2SecretsInOrdinaryPlaces(t *testing.T) {
	const x = "Zq8rT2mXw9LpK4vN"
	for _, s := range []string{
		"password=" + x, "PASSWORD: " + x, "export DB_PASSWORD='" + x + "'", "{\"password\":\"" + x + "\"}", "{\\\"password\\\":\\\"" + x + "\\\"}",
		"password := \"" + x + "\"", "const apiKey = '" + x + "';", "apiKey: \"" + x + "\",", "clientSecret=" + x + "&a=b", "?token=" + x + "&x=1",
		"--password " + x, "--token=" + x, "curl -u ada:" + x + " https://example.com", "curl -H 'Authorization: Bearer " + x + "'",
		"postgres://ada:" + x + "@db.example.com/x", "https://" + x + "@git.example.com/a.git", "PGPASSWORD=" + x + " psql",
		"password:\n  " + x, "password: |\n  " + x, "- name: DB_PASSWORD\n  value: " + x, "<password>" + x + "</password>",
		"kubectl create secret generic a --from-literal=password=" + x, "os.environ[\"API_TOKEN\"] = \"" + x + "\"", "t.Setenv(\"API_TOKEN\", \"" + x + "\")",
		"The password is " + x, "machine example.com login ada password " + x,
		"SECRET_KEY=\"" + x + "$abc\"", "password = " + x + " # the old one", "passwords: [\"" + x + "\"]", "API-Key: " + x,
	} {
		if out := Blank(s); strings.Contains(out, x) {
			t.Errorf("%q -> %q", s, out)
		}
	}
}

func TestReview2WhatIsNoSecretStays(t *testing.T) {
	for _, s := range []string{
		"The token count is 12000 and the key idea is simple.", "tokens: 1200", "max_tokens=4096", "I renamed the key `author` to `writer`.",
		"Press the key: Enter", "password: string;", "const token = await readToken();", "if (token === undefined) return;", "The secret of a good test is one assertion.",
		"key={item.id}", "primary key: id", "go test ./internal/auth", "Read the tokens file.", "The author: Ada", "token.go:42: unused variable",
		"func Token(ctx context.Context) (string, error) {", "git commit -m 'fix: the token is renewed in time'", "<Text key=\"title\">Hello</Text>",
	} {
		if out := Blank(s); out != s {
			t.Errorf("%q -> %q", s, out)
		}
	}
}

// These four were still shown.
func TestReview2FourFormsAreMissed(t *testing.T) {
	const x = "Zq8rT2mXw9LpK4vN"
	for _, s := range []string{"docker login -u ada -p " + x, "echo " + x + " | docker login -u ada --password-stdin", "redis-cli -a " + x, "| password | " + x + " |"} {
		if out := Blank(s); strings.Contains(out, x) {
			t.Errorf("%q", out)
		}
	}
}
