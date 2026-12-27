package agentwatch

import (
	"encoding/json"
	"strings"
	"testing"
)

// Each case fails while a made-up secret of that form is shown.
func TestReviewSecretsThatPass(t *testing.T) {
	for name, s := range map[string]string{
		"JSON in a double-quoted shell string": `curl -d "{\"user\":\"ram\",\"password\":\"` + made + `\"}" https://example.com/login`,
		"escaped quotes around a value":        `printf "API_TOKEN=\"` + made + `\"" > x`,
		"DB_PASS":                              "export DB_PASS=" + made,
		"smtp_pass":                            "smtp_pass: " + made,
		"STRIPE_KEY":                           "export STRIPE_KEY=" + made,
		"MASTER_KEY in hex":                    "MASTER_KEY=" + strings.Repeat("0f3a9c", 11),
		"a map's entry":                        `os.environ["API_TOKEN"] = "` + made + `"`,
		"base64 with a slash":                  "client-key-data: Ab3dEf/hIj4lMn+pQr5tUv/xYz6bCd+fGh7jKl/nOp8rSt+vWx9zAb==",
		"a URL with a token as its user":       "git clone https://" + made + "@git.example.com/x.git",
		".envrc":                               "cat > .envrc <<X\nexport SHOP_THING=" + made + "\nX",
	} {
		t.Run(name, func(t *testing.T) {
			if got := Blank(s); !strings.Contains(got, blank) || strings.Contains(got, made) {
				t.Errorf("shown as %s", got)
			}
		})
	}
	for name, in := range map[string]any{
		"name and value":  map[string]any{"name": "API_TOKEN", "value": made},
		"arguments":       map[string]any{"args": []string{"--token", made}},
		"a list":          map[string]any{"tokens": []string{made}},
		"below its name":  map[string]any{"password": map[string]string{"value": made}},
		"a file by path":  map[string]any{"path": "/w/.env", "content": "SHOP_THING=" + made},
		"an .envrc whole": map[string]any{"file_path": "/w/.envrc", "content": "export SHOP_THING=" + made},
	} {
		t.Run("input: "+name, func(t *testing.T) {
			j, _ := json.Marshal(in)
			if got := Input("X", string(j), Blank); strings.Contains(got, made) {
				t.Errorf("shown as %s", got)
			}
		})
	}
}
