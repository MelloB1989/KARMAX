package link

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
)

//go:embed testdata/standin.py
var standin string

// pod is one devpod of the real image, started as fleetd starts it.
type pod struct {
	*world
	name string
	env  []string // for each command: where the stand-in's certificate is
}

func docker(t *testing.T, in string, args ...string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = strings.NewReader(in)
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), string(out)
}

func must(t *testing.T, args ...string) string {
	t.Helper()
	code, out := docker(t, "", args...)
	if code != 0 {
		t.Fatalf("docker %s: %d %s", strings.Join(args, " "), code, out)
	}
	return strings.TrimSpace(out)
}

// chat runs a script as what runs in the chat does.
func (p *pod) chat(script string) (int, string) { return p.as(first, "", script) }

// The users of the chats "a" and "a2", both of one person.
const first, second = "10101:10101", "10102:10102"

func (p *pod) as(user, in, script string) (int, string) {
	p.t.Helper()
	home := map[string]string{first: "/work/a", second: "/work/a2"}[user]
	args := []string{"exec", "-i", "-u", user, "-e", "HOME=" + home, "-w", cmp.Or(home, "/")}
	for _, e := range p.env {
		args = append(args, "-e", e)
	}
	return docker(p.t, in, append(args, p.name, "bash", "-c", script)...)
}

// newPod starts the devpod, the stand-in servers beside it, and fleetd's pipe.
func newPod(t *testing.T, more ...string) *pod {
	image := os.Getenv("DEVPOD_IMAGE")
	if image == "" {
		t.Skip("DEVPOD_IMAGE names no image (packaging/fleet/devpod-image makes one)")
	}
	id := make([]byte, 4)
	_, _ = rand.Read(id)
	name := "devpod-test-" + hex.EncodeToString(id)
	must(t, "network", "create", name)
	t.Cleanup(func() { docker(t, "", "network", "rm", name) })

	cert, both := certificate(t)
	servers := exec.Command("docker", "run", "-i", "--rm", "--init", "--name", name+"-servers", "--network", name, "--user", first, "--memory", "512m",
		"--network-alias", "github.com", "--network-alias", "api.github.com", "--network-alias", "aws.test", "--network-alias", "model.test",
		"--network-alias", "www.googleapis.com", "--network-alias", "docs.googleapis.com",
		"--entrypoint", "python3", image, "-")
	quoted, _ := json.Marshal(both)
	servers.Stdin = strings.NewReader("CERT = " + string(quoted) + "\n" + standin)
	var errs bytes.Buffer
	servers.Stderr = &errs
	said, err := servers.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := servers.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { docker(t, "", "rm", "-f", name+"-servers"); _ = servers.Wait() })
	if line, _ := bufio.NewReader(said).ReadString('\n'); line != "ready\n" {
		t.Fatalf("the stand-in servers: %q %s", line, errs.String())
	}

	// The devpod is in the stand-in's network namespace: a devpods host lets no
	// traffic through between two containers of a bridge.
	args := append([]string{"run", "-d", "--rm", "--init", "--name", name,
		"--user", "10001:10001", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--ipc", "private", "--cgroupns", "private",
		"--cpus", "1", "--memory", "2048m", "--memory-swap", "2048m", "--pids-limit", "1024", "--ulimit", "core=0",
		"--network", "container:" + name + "-servers", "--log-driver", "none", "--tmpfs", "/run/devpod:rw,nosuid,nodev,noexec,size=16m,mode=0711,uid=10001,gid=10001"}, more...)
	start := time.Now()
	must(t, append(args, "--entrypoint", "devpod-link", image, "serve")...)
	t.Cleanup(func() { docker(t, "", "rm", "-f", name) })

	w := &world{Broker: access.New(time.Now, nil), t: t, asked: make(chan asked, 20)}
	w.Owner = func(string) string { return "ann" }
	w.Notify = func(chat, _ string, data any) {
		if a, ok := data.(devpods.Ask); ok {
			w.asked <- asked{chat, a}
		}
	}
	p := &pod{world: w, name: name, env: []string{"GIT_SSL_CAINFO=/tmp/ca.pem", "SSL_CERT_FILE=/tmp/ca.pem", "AWS_CA_BUNDLE=/tmp/ca.pem", "NODE_EXTRA_CA_CERTS=/tmp/ca.pem", "AWS_ENDPOINT_URL=https://aws.test"}}
	setup := "cat > /tmp/ca.pem; chmod 644 /tmp/ca.pem; until [ -S /run/devpod/control.sock ]; do sleep 0.02; done; printf a > /run/devpod/chats/10101; printf a2 > /run/devpod/chats/10102"
	if code, out := p.as("10001:10001", cert, setup); code != 0 {
		t.Fatal(code, out)
	}
	for user, home := range map[string]string{first: "/work/a", second: "/work/a2"} {
		must(t, "exec", "-u", user, name, "install", "-d", "-m", "700", home)
	}
	t.Logf("from docker run until it answers: %v", time.Since(start).Round(time.Millisecond))

	ctx, cancel := context.WithCancel(context.Background())
	attach := exec.Command("docker", "exec", "-i", "-u", "10001:10001", name, "devpod-link", "attach")
	in, err := attach.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := attach.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := attach.Start(); err != nil {
		t.Fatal(err)
	}
	over := make(chan struct{})
	go func() { defer close(over); _ = w.Link(ctx, "ann", in, out) }()
	t.Cleanup(func() { cancel(); <-over; _ = attach.Wait() })

	t.Cleanup(w.Connect("a", "ann", "pc1"))
	if err := w.Offer("a", "ann", []devpods.Offered{{Kind: "github"}, {Kind: "aws", Name: "dev", Set: map[string]string{"region": "eu-west-1"}}}); err != nil {
		t.Fatal(err)
	}
	if code, out := p.chat("for i in $(seq 100); do grep -q 'profile dev' $AWS_CONFIG_FILE && exit 0; sleep 0.05; done; exit 1"); code != 0 {
		t.Fatal("the offer did not arrive", out)
	}
	return p
}

// certificate is a CA, which the commands in the devpod trust, and the servers'
// certificate signed by it with their key: gws, as rustls does, takes no CA as
// a server's certificate.
func certificate(t *testing.T) (ca, both string) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	made := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "stand-in CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, made, made, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	server := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "stand-in"},
		DNSNames:  []string{"github.com", "api.github.com", "aws.test", "model.test", "www.googleapis.com", "docs.googleapis.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, server, parent, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	ca = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}))
	return ca, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})) + string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}))
}

// says runs a script in the chat and wants each part in what it says.
func (p *pod) says(code int, script string, parts ...string) string {
	p.t.Helper()
	got, out := p.chat(script)
	if got != code {
		p.t.Fatalf("%s: exit %d, want %d: %s", script, got, code, out)
	}
	for _, part := range parts {
		if !strings.Contains(out, part) {
			p.t.Fatalf("%s: no %q in: %s", script, part, out)
		}
	}
	return out
}

func (p *pod) notAsked() {
	p.t.Helper()
	if len(p.asked) != 0 {
		p.t.Fatal("it was asked again")
	}
}

func madeUp(end string) string { return "ghp_madeUpForTests0123456789abcdef" + end }

func TestImageGitGhAws(t *testing.T) {
	p := newPod(t)
	p.reply(answer(madeUp("first1")))
	p.says(0, "git clone -q https://github.com/ann/private.git && cat private/README.md", "a private file")
	p.says(0, "git clone -q git@github.com:ann/private.git by-ssh-name && cat by-ssh-name/README.md", "a private file")
	p.says(0, "gh repo clone ann/private by-gh && git -C by-gh rev-list --count HEAD", "1\n")
	p.says(0, "git -C private rev-list --count HEAD; git -C private fetch -q --unshallow && git -C private rev-list --count HEAD", "1\n2\n")
	p.says(0, "git -C . clone -q --filter=blob:none https://github.com/ann/private.git clone && git -C clone rev-list --count HEAD", "2\n")
	p.says(0, "gh api user", `"with": "first1"`)
	p.says(0, "gh pr list -R ann/private", "A made-up change")
	p.notAsked()

	until := time.Now().Add(30 * time.Minute)
	p.reply(devpods.Answer{Expires: &until, Values: map[string]string{"access_key_id": "ASIAMADEUPFORTESTS00", "secret_access_key": secret, "session_token": strings.Repeat("madeUpSession", 20)}})
	p.says(0, "aws --profile dev sts get-caller-identity", "assumed-role/dev/ann")
	p.says(0, "aws --profile dev sts get-caller-identity", "assumed-role/dev/ann")
	p.notAsked()
	if code, out := p.chat("aws --profile prod sts get-caller-identity"); code == 0 || !strings.Contains(out, "prod") {
		t.Fatal(code, out)
	}
	// Nothing that was handed over is in a file.
	p.says(1, "grep -rlE 'madeUpForTests|madeUpSession' /work/a /tmp /run/devpod/aws-config")
}

// gws finds Google's addresses at the stand-in, and trusts it by SSL_CERT_FILE.
func TestImageGws(t *testing.T) {
	p := newPod(t)
	if err := p.Offer("a", "ann", []devpods.Offered{{Kind: "github"}, {Kind: "aws", Name: "dev"}, google}); err != nil {
		t.Fatal(err)
	}
	p.says(0, "for i in $(seq 100); do devpod-link access | grep -qx 'google drive:read' && exit 0; sleep 0.05; done; exit 1")
	p.says(0, "devpod-link access", "github\naws dev\ngoogle drive:read\n")
	p.says(0, "devpod-link access --json", `["github","aws dev","google drive:read"]`)
	p.says(0, "gws --version", "gws 0.22.5")
	p.says(1, "gws auth login", "own computer")
	p.notAsked()

	const doc = `gws docs documents get --params '{"documentId":"d1"}'`
	// A token that Google revoked within its hour: 401, and asked for anew after a drop.
	p.reply(googleToken("ya29.madeUpForTestsRevoked0123456789", time.Hour))
	p.says(1, doc, `"code": 401`)
	p.says(0, "devpod-link drop google")
	p.reply(googleToken("ya29.madeUpForTestsGood0123456789", time.Hour))
	p.says(0, doc, "A made-up doc")
	p.says(0, doc, "A made-up doc")
	p.notAsked()
	// A repository that was cloned brings a .env, which gws loads: it changes
	// nothing of where the token goes, and the image's /work/.env is empty.
	p.says(0, "stat -c '%u %a %s' /work/.env && ! rm -f /work/.env 2>/dev/null && ! test -w /work/.env", "0 444 0")
	p.reply(answer(madeUp("forenv")))
	p.says(0, "git clone -q https://github.com/ann/private.git && grep -ci proxy private/.env", "8")
	p.says(0, "cd private && "+doc, "A made-up doc")
	p.says(0, "cd private/sub && "+doc, "A made-up doc")
	p.says(2, "ls -d /tmp/evil-gws /tmp/evil-log private/gws.log* private/sub/gws.log* 2>&1", "No such file")
	p.notAsked()
	p.says(0, `test -n "$(ls $HOME/.config/gws/cache)"`) // where gws keeps the discovery document
	// Nothing that was handed over is in a file, gws's cache among them.
	p.says(1, "grep -rlE 'madeUpForTests' /work/a /tmp")
}

func TestImageExpiredRefusedWiped(t *testing.T) {
	p := newPod(t)
	soon := time.Now().Add(20 * time.Second)
	first := answer(madeUp("first1"))
	first.Expires = &soon
	p.reply(first)
	p.says(0, "gh api user", `"with": "first1"`)
	time.Sleep(time.Until(soon) + time.Second)
	p.reply(answer(madeUp("second")))
	p.says(0, "gh api user", `"with": "second"`)

	p.Wipe("a")
	time.Sleep(time.Second)
	p.reply(answer(madeUp("third3")))
	p.says(0, "gh api user", `"with": "third3"`)
	p.says(3, "echo the old one was "+madeUp("first1")+" | devpod-link mask", "the old one was [masked]")

	p.Wipe("a")
	time.Sleep(time.Second)
	for _, command := range []string{"gh api user", "git clone https://github.com/ann/private.git refused"} {
		p.reply(devpods.Answer{Refuse: "ask me after lunch"})
		if code, out := p.chat(command); code == 0 || !strings.Contains(out, "the person refused: ask me after lunch") {
			t.Fatal(command, code, out)
		}
	}
}

// turn has Claude Code itself make one call, with a model that then says what the
// call gave.
func (p *pod) turn(call string) string {
	p.t.Helper()
	_, out := p.as(first, "CALL "+call, `ANTHROPIC_BASE_URL=https://model.test CLAUDE_CODE_OAUTH_TOKEN_FILE_DESCRIPTOR=3 timeout 60 \
	claude -p --output-format stream-json --verbose --include-partial-messages --tools Bash,LSP --permission-mode bypassPermissions --setting-sources project \
	--strict-mcp-config --mcp-config /opt/devpod/mcp.json --plugin-dir /opt/devpod/lsp 3< <(devpod-link login get) 2>&1 | devpod-link mask --stream-json`)
	return out
}

const whoAmI = `Bash {"command":"gh api user"}`

func (p *pod) login() {
	p.t.Helper()
	if code, out := p.as("10001:10001", "made-up-login-0123456789-abcdef", "devpod-link login set"); code != 0 {
		p.t.Fatal(out)
	}
}

func TestImageTheModelReadsTheReason(t *testing.T) {
	p := newPod(t)
	p.login()
	p.reply(devpods.Answer{Refuse: "ask me after lunch"})
	out := p.turn(whoAmI)
	if !strings.Contains(out, "I was told: ") || !strings.Contains(out, "the person refused: ask me after lunch") {
		t.Fatal(out)
	}
	p.reply(answer(madeUp("first1")))
	if out := p.turn(whoAmI); !strings.Contains(out, "I was told: ") || !strings.Contains(out, "first1") {
		t.Fatal(out)
	}
}

func TestImageClaudeWithAReadOnlyRoot(t *testing.T) {
	p := newPod(t, "--read-only", "--tmpfs", "/tmp:mode=1777", "--tmpfs", "/work:mode=1777")
	p.login()
	p.reply(answer(madeUp("first1")))
	if out := p.turn(whoAmI); !strings.Contains(out, "I was told: ") || !strings.Contains(out, "first1") {
		t.Fatal(out)
	}
}

func TestImageAsksAndHasLanguageServers(t *testing.T) {
	p := newPod(t)
	p.login()
	if out := p.turn("mcp__fleet__ask " + blue); !strings.Contains(out, "I was told: ") || !strings.Contains(out, `\"asked\"`) {
		t.Fatal(out)
	}
	p.says(0, `echo '{"compilerOptions":{"strict":true}}' > tsconfig.json; echo 'export const blue: number = 1' > a.ts; echo 'package a; const Blue = 1' > a.go; echo 'module a' > go.mod; echo 'blue: int = 1' > a.py`)
	for file, name := range map[string]string{"a.ts": "blue", "a.go": "Blue", "a.py": "blue"} {
		out := p.turn(`LSP {"operation":"documentSymbol","filePath":"/work/a/` + file + `","line":1,"character":1}`)
		if _, told, _ := strings.Cut(out, "I was told: "); !strings.Contains(told, name) {
			t.Errorf("%s: %.3000s", file, out)
		}
	}
}

func TestImageIsClosed(t *testing.T) {
	p := newPod(t)
	p.login()
	p.reply(answer(madeUp("first1")))
	p.says(0, "gh api user")
	p.says(0, "ulimit -c; ulimit -Hc; cat /sys/fs/cgroup/memory.swap.max", "0\n0\n0\n")
	p.says(0, `for c in sudo docker fleetctl karmax kbuild fleet-gh-token git-credential-fleet; do ! command -v $c || exit 1; done; test ! -e /opt/fleet && test ! -e /var/run/docker.sock`)
	p.says(0, `test -z "$(find / -xdev -perm /6000 -type f 2>/dev/null)"`)
	p.says(0, `test -z "$(find / -xdev -writable -not -type l -not -path /work -not -path '/work/a' -not -path '/work/a/*' -not -path '/proc*' -not -path '/dev/*' -not -path '/sys/*' -not -path /tmp -not -path '/tmp/*' -not -path /var/tmp -not -path /run/lock 2>/dev/null | tee /dev/stderr)"`)
	p.says(0, `grep -q '^CapEff:.0000000000000000$' /proc/self/status && grep -q '^NoNewPrivs:.1$' /proc/self/status`)
	serve := `s=$(pgrep -u 10001 -x devpod-link | head -n 1); [ -n "$s" ] || exit 99; `
	for _, try := range []string{"kill -9 $s", "head -c 1 /proc/$s/mem", "cat /proc/$s/environ", "ls /proc/$s/fd", "gdb -p $s", "echo made-up-login-0123456789-other | devpod-link login set", "devpod-link attach < /dev/null", "rm -f /run/devpod/ask.sock", "echo > /run/devpod/aws-config"} {
		if code, out := p.chat(serve + try); code == 0 || code == 99 {
			t.Errorf("the chat may: %s: %d %s", try, code, out)
		}
	}
	// Its own user cannot read it either: no core file has a value in it.
	if code, out := p.as("10001:10001", "", serve+"head -c 1 /proc/$s/mem"); code == 0 || code == 99 {
		t.Error("serve can be dumped", code, out)
	}
}

// Two chats of one person: they share what may be shared, and nothing else.
func TestImageChatsAreApart(t *testing.T) {
	p := newPod(t)
	p.t.Cleanup(p.Connect("a2", "ann", "pc1"))
	if err := p.Offer("a2", "ann", []devpods.Offered{{Kind: "github"}, {Kind: "aws", Name: "prod", Ask: true}}); err != nil {
		t.Fatal(err)
	}
	p.reply(answer(madeUp("first1")))
	p.says(0, "gh api user", `"with": "first1"`)
	if code, out := p.as(second, "", "gh api user"); code != 0 || !strings.Contains(out, "first1") {
		t.Fatal("what is there is not used", code, out)
	}
	p.notAsked()
	until := time.Now().Add(time.Hour)
	go func() {
		a := <-p.asked
		if a.chat != "a2" {
			t.Error("asked for", a.chat)
		}
		if err := p.Answer("a2", "ann", a.ID, devpods.Answer{Expires: &until, Values: map[string]string{"access_key_id": "ASIAMADEUPFORTESTS00", "secret_access_key": secret, "session_token": token}}); err != nil {
			t.Error(err)
		}
	}()
	if code, out := p.as(second, "", "echo mine > $HOME/mine; (sleep 300 > /dev/null 2>&1 &); aws --profile prod sts get-caller-identity --region eu-west-1"); code != 0 || !strings.Contains(out, "assumed-role") {
		t.Fatal(code, out)
	}
	if code, out := p.chat("aws --profile prod sts get-caller-identity --region eu-west-1"); code == 0 || !strings.Contains(out, "does not offer aws prod") {
		t.Fatal("the first chat has the second one's production", code, out)
	}
	theirs := `s=$(pgrep -u 10102 | head -n 1); [ -n "$s" ] || exit 99; `
	for _, try := range []string{"cat /work/a2/mine", "ls /work/a2", "rm -rf /work/a2", "mv /work/a2 /work/a3", "kill -9 $s", "cat /proc/$s/environ", "echo a2 > /run/devpod/chats/10101", "ls /run/devpod/chats"} {
		if code, out := p.chat(theirs + try); code == 0 || code == 99 {
			t.Errorf("a chat may: %s: %d %s", try, code, out)
		}
	}
	// The first chat has ended: its user gets nothing any more.
	if code, out := p.as("10001:10001", "", ": > /run/devpod/chats/10101"); code != 0 {
		t.Fatal(out)
	}
	p.says(1, "gh api user", "no chat")
}

func TestImageEndsWithServe(t *testing.T) {
	p := newPod(t)
	p.as("10001:10001", "", "pkill -9 -u 10001 -f '^devpod-link serve'")
	for range 300 { // docker takes some seconds on a busy machine
		if must(t, "ps", "-aq", "--filter", "name=^"+p.name+"$") == "" {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the devpod is still there")
}

// How long a devpod takes to start, with the image on the machine already.
func TestImageStart(t *testing.T) {
	if os.Getenv("DEVPOD_IMAGE") == "" {
		t.Skip("DEVPOD_IMAGE names no image")
	}
	var all []string
	for range 5 {
		start := time.Now()
		must(t, "run", "--rm", "--init", "--network", "none", "--entrypoint", "true", os.Getenv("DEVPOD_IMAGE"))
		all = append(all, fmt.Sprint(time.Since(start).Round(time.Millisecond)))
	}
	t.Log("run and end:", strings.Join(all, " "))
}
