package agentwatch

import (
	"encoding/json"
	"strings"
	"syscall"
	"testing"
	"time"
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

// Every way in which a name that sounds secret is given a value.
func TestNoFormOfASecretIsShown(t *testing.T) {
	t.Parallel()
	low := strings.ToLower(made)
	for _, s := range []string{
		`{"a":"{\\\"token\\\":\\\"` + made + `\\\"}"}`, `client.login(password='` + made + `')`, `{'password' => '` + made + `'}`, "password:\n  - " + made + "\n  - x\n",
		"password: |\n  " + made + "\n  " + made + "\nother: 1", "secret:\n  value: " + made, "- name: API_TOKEN\n  value: " + made, `{"name":"API_TOKEN","value":"` + made + `"}`,
		`{"value":"` + made + `","name":"API_TOKEN"}`, `{"name":"API_TOKEN","type":"plain","value":"` + made + `"}`, `["--token", "` + made + `"]`, `args: [--token, ` + made + `]`,
		`setenv("API_TOKEN", "` + made + `")`, "tokens: [" + made + ", " + made + "]", `{"tokens":["a","` + made + `"]}`, `{"password":{"value":"` + made + `","n":["` + made + `"]}}`,
		`secrets := map[string]string{"db": "` + made + `"}`, `keys := []string{"` + made + `"}; tokens := []string{"` + made + `"}`, "<password>" + made + "</password>", `<add key="ApiToken" value="` + made + `"/>`,
		"machine example.com login ram password " + made, "the password is " + made, "PASS='a'" + made + "'b'", "DBPASS=" + made, "smtpPass = " + made, "sshKey: " + made, "PASSWORD=ab(" + made + "x", "_auth=" + made,
		"jwt=" + made, "OTP_SEED=" + made, "STRIPEKEY=" + made, "x-auth: " + made, `token[0] = "` + made + `"`, `token == "` + made + `"`, "password := \"" + made, "https://" + made + ":x-oauth-basic@example.com/x", "MY_CREDS: " + made,
		"kubectl --kubeconfig ~/.kube/config x; THING=" + made, "cat > server.key <<EOF\n" + low + "\nEOF", "echo " + made + " > .env.local", `echo "` + made + `" | tee deploy.pem`, "secret = getSecret(\"" + made + "\")",
		"export API_TOKEN=\\\"" + made + "\\\"", "password=" + low, "password: hunter" + made, `$env:API_TOKEN = '` + made + `'`, "aws configure set aws_secret_access_key " + made, "{\n  \"password\"\n  : \"" + made + "\"}",
	} {
		if got := Blank(s); strings.Contains(strings.ToLower(got), low) {
			t.Errorf("%q is shown as %q", s, got)
		}
	}
	for _, in := range []string{
		`{"value":"M","name":"API_TOKEN"}`, `{"env":[{"key":"DB_PASS","type":"x","value":["M"]}]}`, `{"password":{"a":[{"b":"M"}]}}`, `{"args":["mysql","-p","M"]}`, `{"args":["curl","-u","ram:M"]}`,
		`{"env":[["API_TOKEN","M"]]}`, `{"where":"/w/.kube/config","body":"M"}`, `{"path":"kubeconfig","edits":[{"new":"M"}]}`, `{"p":"/w/a.key","x":{"y":["M"]}}`, `{"target":"C:\\\\w\\\\credentials.csv","t":"M"}`,
		`{"uri":"file:///w/.env.local","text":"M"}`, `{"path":"~/.aws/credentials","text":"M"}`, `{"apiKey":"M"}`, `{"json":"{\"password\":\"M\"}"}`,
	} {
		if got := Input("X", strings.ReplaceAll(in, "M", made), Blank); strings.Contains(got, made) || !json.Valid([]byte(got)) {
			t.Errorf("%s is shown as %s", in, got)
		}
	}
	if got := Input("X", `{"password":12345678,"max_tokens":5,"on":true,"path":"a.go"}`, Blank); got != `{"password":"[secret]","max_tokens":5,"on":true,"path":"a.go"}` {
		t.Error(got)
	}
}

// Whatever the text, nothing breaks off or runs long.
func FuzzBlank(f *testing.F) {
	for _, s := range []string{`{"password":{"value":["x"]}}`, "token[0]=\\\"x", "password:\n - x\n - ", "secret: |\n  a\n", "PASS='a'b\"c", `["--token",`, "cat > .env <<X\nA=b\nX", "a://b:c@d"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		Blank(s)
		Target("X", s, Blank)
		if got := Input("X", s, Blank); json.Valid([]byte(s)) && !json.Valid([]byte(got)) {
			t.Errorf("%q becomes %q", s, got)
		}
	})
}

// busy is the processor time this process has had: a busy machine does not count in it.
func busy(t *testing.T) time.Duration {
	t.Helper()
	var u syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &u); err != nil {
		t.Fatal(err)
	}
	return time.Duration(u.Utime.Nano() + u.Stime.Nano())
}

// Whoever writes what an agent reads must not be able to keep fleetd busy with it.
func TestHardTextsAreQuick(t *testing.T) {
	const size = 32 << 10
	for _, x := range []string{"token:{", "token=[", "token=(", "password:\n", "password:\n- ", "token: |\n ", "token='", `token=\"`, "\\", "token\\", "[", "{", "a.env ", "secret/", "<<X\n", "cat > .env <<X\n",
		"value=a key=", "value=a key=token ", "name=token ", "name: token\n", "<token>", "token,", "--token ", `"token",`, "token[", "token.", "aA1", "a://b:c", "set token ", "-----BEGIN PRIVATE KEY-----", "x-", "-u ", "key=", "keys: x[", "pass", "echo a ", "echo a |", "echo a | x --password-stdin ", "x --password-stdin <<X\n", "cat <<X | chpasswd\n", "redis-cli -a ", "docker login -p \"", "\"a ", "'a ", "\\\"a ", "bash -c \"",
		"|", "| password |", "password | ", "|\n", "| password | x |\n", "|---|\n", "password\n---\n", "password,", "a,password\n", "a  password\n", "  ", "\t", "a;"} {
		s := strings.Repeat(x, size/len(x))
		at := busy(t)
		Blank(s)
		took := busy(t) - at
		at = busy(t)
		j, _ := json.Marshal(map[string]any{"a": s, "b": []string{s}})
		Input("X", string(j), Blank)
		if in := busy(t) - at; took > costLimitSeconds*time.Second || in > costLimitSeconds*time.Second {
			t.Errorf("%q: %v, as an input %v", x, took, in)
		}
	}
	for _, x := range [][2]string{{"[", "]"}, {`{"a":`, "}"}, {`{"password":`, "}"}, {`[{"name":"x","b":`, "}]"}} {
		for _, n := range []int{100, 5000} {
			at := busy(t)
			Input("X", strings.Repeat(x[0], n)+"1"+strings.Repeat(x[1], n), Blank)
			if took := busy(t) - at; took > costLimitSeconds*time.Second {
				t.Errorf("%d of %s: %v", n, x[0], took)
			}
		}
	}
}
