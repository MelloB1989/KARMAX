package agentwatch

import (
	"encoding/json"
	"strings"
	"testing"
)

const made = "Zx9Qw7Er5Ty3Ui1Op0" // a made-up secret, in no shape that is known

func TestWhatLooksLikeASecretIsBlanked(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"DB_PASSWORD=" + made, "export API_TOKEN='" + made + "'", `password: "` + made + `"`, `{"apiKey": "` + made + `"}`, "secret = " + made,
		"postgres://app:" + made + "@db.example.com:5432/app", "redis://:" + made + "@192.0.2.7:6379", "mongodb+srv://u:" + made + "@c.example.net/x",
		"Server=192.0.2.7;User Id=sa;Password=" + made + ";", "curl -u ram:" + made + " https://example.com", "mysql -h db -uroot -p" + made + " shop",
		"sshpass -p " + made + " ssh pc2", "tool --token " + made, "tool --api-key=" + made, `curl -H "Authorization: Bearer ` + made + `"`,
		"Authorization: Basic " + made, "Cookie: sid=" + made + "; other=1", "X-Api-Key: " + made, "AWS_SECRET_ACCESS_KEY=" + made + "/" + made,
		"-----BEGIN OPENSSH PRIVATE KEY-----\n" + made + "\n" + made + "\n-----END OPENSSH PRIVATE KEY-----", "-----BEGIN RSA PRIVATE KEY-----\n" + made + "\ncut off",
		"ghp_" + made + made, "github_pat_" + made + made, "sk-ant-api03-" + made, "sk-proj-" + made, "xoxb-" + made, "glpat-" + made, "npm_" + made + made,
		"eyJhbGciOiJIUzI1NiJ9.eyJ" + made + "." + made, "a run " + made + made + made + " of its own", "cat > .env <<X\nSHOP_THING=" + made + "\nX",
		"tskey-auth-" + made, "PGPASSWORD=" + made + " psql", "TOKEN:=" + made, "token=" + strings.ToLower(made),
	} {
		if got := Blank(s); strings.Contains(strings.ToLower(got), strings.ToLower(made)) || !strings.Contains(got, blank) {
			t.Errorf("%q is shown as %q", s, got)
		}
		j, _ := json.Marshal(map[string]string{"command": s})
		if got := Input("Bash", string(j), Blank); strings.Contains(strings.ToLower(got), strings.ToLower(made)) || !json.Valid([]byte(got)) {
			t.Errorf("%s as an input is shown as %s", j, got)
		}
		if got := Target("Bash", string(j), Blank); strings.Contains(strings.ToLower(got), strings.ToLower(made)) {
			t.Errorf("%s with words alone is shown as %s", j, got)
		}
	}
}

func TestOtherTextStays(t *testing.T) {
	t.Parallel()
	for _, s := range []string{
		"token := r.Header.Get(name)", "func f(password string) error", "the password is asked for at the start", "token = newToken(x)", "const maxTokens = 5",
		"commit 7ea3bd64c0ffee00c0ffee00c0ffee00c0ffee00", "https://example.com/a/b?x=1", "go test -race ./internal/server", "ssh-agent -t 3h", "TOKEN=$TOKEN run",
		"0a1b2c3d-0a1b-2c3d-4e5f-0a1b2c3d4e5f", "TestAChatThatSleepsInTheStreamAndIsWokenAgainByAWord", "git push -u origin fleet/agent-02/token-page", "PATH=/usr/bin ls",
	} {
		if got := Blank(s); got != s {
			t.Errorf("%q became %q", s, got)
		}
	}
}

func TestATooolsInput(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ tool, in, want string }{
		{"Write", `{"file_path":"/work/shop/.env","content":"PLAIN=` + made + `"}`, `{"file_path":"/work/shop/.env","content":"[secret]"}`},
		{"Edit", `{"file_path": "deploy/server.pem", "old_string": "x", "new_string": "` + made + `"}`, `{"file_path": "deploy/server.pem", "old_string": "[secret]", "new_string": "[secret]"}`},
		{"mcp__x__y", `{"a":{"client_secret":"` + made + `","n":5},"b":["x"]}`, `{"a":{"client_secret":"[secret]","n":5},"b":["x"]}`},
		{"Bash", `{"command":"echo \"hi\" \u003c a"}`, `{"command":"echo \"hi\" \u003c a"}`},
		{"Agent", `{"description":"look at it","prompt":"the ` + made + ` words","subagent_type":"Explore"}`, `{"description":"look at it","subagent_type":"Explore"}`},
		{"Task", `not json`, `{"description":"","subagent_type":""}`},
	} {
		if got := Input(c.tool, c.in, Blank); got != c.want {
			t.Errorf("%s %s\n got %s\nwant %s", c.tool, c.in, got, c.want)
		}
	}
	for in, want := range map[string]string{
		`{"file_path":"/a/b.go","old_string":"x"}`:             `{"file_path":"/a/b.go"}`,
		`{"command":"/usr/bin/psql -c 'select secret words'"}`: `{"command":"psql"}`,
		`{"command":"X=secret-words run"}`:                     `{}`,
		`{"url":"https://example.com/a?key=words"}`:            `{"url":"https://example.com/a"}`,
		`{"pattern":"words"}`:                                  `{}`, `7`: `{}`,
	} {
		if got := Target("X", in, Blank); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

func BenchmarkBlank(b *testing.B) {
	s := strings.Repeat("func (m *Manager) token(ctx context.Context, name string) error { return m.db.Get(ctx, name) } // a line of code\n", 100)
	b.SetBytes(int64(len(s)))
	for b.Loop() {
		Blank(s)
	}
}
