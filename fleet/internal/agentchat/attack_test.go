package agentchat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/target"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// Claude Code trims a path and knows ~: the guard must not read it otherwise.
func TestTheGuardReadsAPathAsClaudeCodeDoes(t *testing.T) {
	t.Parallel()
	top := t.TempDir()
	sh, root := filepath.Join(top, "guard.sh"), filepath.Join(top, "cwd")
	os.WriteFile(sh, []byte(guard), 0o755)
	os.MkdirAll(filepath.Join(root, "web"), 0o755)
	for _, tool := range []string{"Grep", "Glob"} {
		for _, p := range []string{" /work", "\t/work", "\u00a0/work", "\ufeff/work", " /etc/passwd", ".. ", "web/../.. ", "..\u00a0", "~", "~/..", "~/.claude"} {
			b, _ := json.Marshal(map[string]any{"tool_name": tool, "cwd": root, "tool_input": map[string]any{"pattern": "x", "path": p}})
			cmd := exec.Command(sh, root, "Read,Grep,Glob")
			cmd.Stdin = bytes.NewReader(b)
			if cmd.Run() == nil {
				t.Errorf("%s of %q is let through: Claude Code reads outside", tool, p)
			}
		}
	}
}

// A guard that is not done in time refuses: Claude Code takes a hook over its time for a yes.
func TestAGuardOverItsTimeRefuses(t *testing.T) {
	t.Parallel()
	if !strings.Contains(startScript, "timeout -k 1 20 $d/guard.sh") {
		t.Error("nothing ends the guard before Claude Code's own limit for a hook, after which the tool runs unasked")
	}
}

type counted struct {
	*fakeHost
	prepared int
}

func (c *counted) Prepare(ctx context.Context, chat string, uid int, r io.Reader) error {
	c.prepared++
	return c.fakeHost.Prepare(ctx, chat, uid, r)
}

// A repo taken out of a profile, or a name put on its exclude list, is not read on in open chats.
func TestAChangedProfileReachesOpenChats(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	h := &counted{fakeHost: r.hosts["a1"]}
	r.Host = func(string) Host { return h }
	id := r.open("ada", "one")
	r.step(1)
	h.finish(ok("first"))
	r.step(1)
	p := r.conf.Profiles["help"]
	p.Repos, p.Exclude = []string{"docs"}, []string{"payroll*"}
	r.conf.Profiles["help"] = p
	r.send(id, "two")
	r.step(1)
	if h.prepared != 2 {
		t.Errorf("the files were laid out %d times: the chat goes on over those of the old profile", h.prepared)
	}
}

// day bounds what a login can have of an agent's subscription; one chat has no end.
func TestOneChatDoesNotRunAllDay(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.Turns = func(Chat) []Turns {
		return []Turns{{Most: allow.Rule{}.MaxTurns(), Of: func(string) bool { return true }}}
	}
	id := r.open("ada", "0")
	for i := 1; i <= 300; i++ {
		r.step(1)
		r.hosts["a1"].finish(ok("x"))
		r.step(1)
		if _, err := r.Send(id, fmt.Sprint(i), who.Person{Login: "ada"}, "", r.now, func() error { return nil }); err != nil {
			return
		}
	}
	t.Errorf("300 turns of one login's one chat within %s, and no end", 1200*time.Second)
}

// With several slots one login does not hold them all.
func TestOneLoginLeavesASlot(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	p := r.conf.Profiles["help"]
	p.Slots = 2
	r.conf.Profiles["help"] = p
	r.open("bob", "b1")
	r.open("bob", "b2")
	r.step(1)
	ada := r.open("ada", "a")
	r.step(1)
	if s, _, _ := r.Status(ada); s != fleetapi.ChatWorking {
		t.Errorf("bob has both slots, ada is %s until one of his turns ends (8 minutes at most)", s)
	}
}

// What Claude Code says of a failure is one line of fleetd's log.
func TestAFailureIsOneLogLine(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	var log string
	r.Log = func(f string, a ...any) { log += fmt.Sprintf(f, a...) }
	r.open("ada", "one")
	r.step(1)
	r.hosts["a1"].finish(Seen{State: "done", Err: "claude ended with 1: x\n2026/12/27 00:00:00 access: admin given to eve\x1b[2J"})
	r.step(1)
	if strings.ContainsAny(log, "\n\x1b") {
		t.Errorf("logged %q", log)
	}
}

// brokenLink gives half a prompt, and then the link is gone.
type brokenLink struct{ sent bool }

func (b *brokenLink) Read(p []byte) (int, error) {
	if b.sent {
		return 0, errors.New("the link broke")
	}
	b.sent = true
	return copy(p, "Delete nothing. Is it right that "), nil
}

// A prompt that came in part is not answered as if it were the message.
func TestHalfAPromptStartsNothing(t *testing.T) {
	t.Parallel()
	h, _ := newBox(t, `printf '{"is_error":false,"result":"%s"}' "$(cat)"`+"\n")
	if err := h.Prepare(t.Context(), "agent-1", 200001, laid(t, "sum")); err != nil {
		t.Fatal(err)
	}
	const whole = "Delete nothing. Is it right that it was asked for?"
	_, err := h.sh(t.Context(), &brokenLink{}, startScript, "agent-1", "200001", "1-1", "s", "", "", "Read", "20", strconv.Itoa(len(whole)), "sum")
	if err == nil {
		t.Fatal("the break is not told")
	}
	if s, _ := h.Look(t.Context(), "agent-1", "1-1"); s.State != "none" {
		t.Errorf("half a prompt was answered: %+v", s)
	}
}

// Files that often hold a secret, in names teams really use.
func TestWhatIsLeftOutByItsName(t *testing.T) {
	t.Parallel()
	var in []string
	for _, f := range []string{"prod.env", "config/app.env", ".npmrc", ".netrc", ".pypirc", ".htpasswd", ".pgpass", ".git-credentials", ".docker/config.json", "id_ed25519", "id_ecdsa", "release.keystore", "app.jks", "cert.p12", "cert.pfx", "key.p8", "putty.ppk",
		"terraform.tfstate", "terraform.tfstate.backup", "prod.tfvars", "secrets.yaml", "k8s/secret.yml", "config/secrets.json", "serviceAccountKey.json", "firebase-adminsdk-x.json", "kubeconfig", "wp-config.php", "sub/.docker/config.json", "k8s/secrets/db_password", ".envrc", "client.ovpn", ".aws/credentials", "gcp-credentials.json", "config/credentials/prod.yml"} {
		if !leftOut(nil, f) {
			in = append(in, f)
		}
	}
	if len(in) > 0 {
		t.Errorf("handed to every chat: %s", strings.Join(in, " "))
	}
	for _, f := range []string{"src/secrets_manager.ts", "ui/SecretField.tsx", "secrets/rotate.go", "migrations/0001_users.sql", "environment.ts", "keys.go", "docker/config.json", "docs/keyboard.md",
		"src/credentials_store.go", "ui/CredentialsForm.tsx", ".env.example", "config/secrets.yaml.sample", "credentials.json.template", "deploy/prod.tfvars.Example"} {
		if leftOut(nil, f) {
			t.Errorf("%s is left out, and is code", f)
		}
	}
	own := []string{"payroll*", ".env*"}
	for _, f := range []string{"a/payroll.csv", "x/.npmrc", ".env.example", ".git/hooks/pre-push.sample"} {
		if !leftOut(own, f) {
			t.Errorf("%s is handed out over the profile's own list, or without the default", f)
		}
	}
}

// A secret in a file's text keeps the file out, as a private key does, and is
// named in the log without a word of it. What only looks like one does not.
func TestASecretInATextKeepsTheFileOut(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for _, x := range []struct{ file, text, what string }{
		{"config.go", `const key = "AKIA` + strings.Repeat("A", 16) + `"`, "AWS"},
		{"config.go", `const key = "ASIA` + strings.Repeat("A", 16) + `"`, "AWS"},
		{"config.go", `const key = "ghp_` + strings.Repeat("a", 36) + `"`, "GitHub"},
		{"config.go", `const key = "github_pat_` + strings.Repeat("a", 82) + `"`, "GitHub"},
		{"config.go", `const key = "sk-ant-oat01-` + strings.Repeat("a", 80) + `"`, "Anthropic"},
		{"config.go", `const key = "xoxb-1234567890-` + strings.Repeat("a", 24) + `"`, "Slack"},
		{"config.go", `const key = "AIza` + strings.Repeat("a", 35) + `"`, "Google"},
		{"wide.txt", strings.Join(strings.Split("ghp_"+strings.Repeat("a", 36), ""), "\x00"), "GitHub"},
		{"compose.yaml", "url: postgres://app:Tr0ub4dor@db.example.com/app", "URL"},
		{"compose.yaml", "url: redis://:Tr0ub4dor@cache:6379", "URL"},
		{"dump.sql", "CREATE TABLE a (id int);\nINSERT INTO a (id)\nVALUES (1);", "database"},
		{"dump.sql", "COPY public.people (id, name) FROM stdin;\n1\tram\n", "database"},
		{"dump.sql", strings.Repeat("-- x\n", maxSQL/5+1), "database"},

		{".env.example", "KEY=ghp_" + strings.Repeat("a", 36), "GitHub"},

		{".env.example", "KEY=", ""},
		{"doc.md", "AKIAIOSFODNN7EXAMPLE", ""},
		{"doc.md", "postgres://user:password@host/db, https://x:${TOKEN}@host and http://ram:<password>@host", ""},
		{"doc.md", "http://localhost:8080/a@b and git@example.com:web/web.git", ""},
		{"0002.sql", "CREATE TABLE b (id int);\nINSERT INTO b SELECT id FROM a;\nCREATE INDEX i ON b (id);", ""},
		{"lib.go", "func ghp_x() {} // sk-ant, xoxb-, AIza", ""},
	} {
		var logged string
		r.Log = func(f string, a ...any) { logged += fmt.Sprintf(f, a...) }
		r.Archive = func(_ context.Context, _ string, w io.Writer) (time.Time, error) {
			return time.Time{}, oneFile(w, x.file, x.text)
		}
		var b bytes.Buffer
		if _, err := r.checkout(t.Context(), "web", nil, &b); err != nil {
			t.Fatal(err)
		}
		if out := !bytes.Contains(b.Bytes(), []byte("cwd/web/"+x.file)); out != (x.what != "") {
			t.Errorf("%s %.60q: left out %v", x.file, x.text, out)
		}
		if x.what != "" && (!strings.Contains(logged, x.what) || !strings.Contains(logged, x.file) || strings.Contains(logged, "aaaa") || strings.Contains(logged, "Tr0ub")) {
			t.Errorf("%s: logged %q", x.file, logged)
		}
	}
}

type seenArgv struct {
	argv  []string
	stdin []byte
}

func (s *seenArgv) Run(_ context.Context, argv []string, in io.Reader) ([]byte, error) {
	s.argv = argv
	return nil, nil
}

// The container's PATH begins with folders of the agent's own user (Dockerfile:
// ~/go/bin, ~/.local/bin): root and a chat take no program from there.
func TestRootTakesNoProgramOfTheAgents(t *testing.T) {
	t.Parallel()
	s := &seenArgv{}
	h := Container{C: target.Container{Exec: []string{"docker"}, Name: "box", Runner: s}}
	h.Start(t.Context(), Turn{Chat: "agent-1", UID: 200001, ID: "1-1"})
	i := 0
	for s.argv[i] != "box" {
		i++
	}
	if !filepath.IsAbs(s.argv[i+1]) {
		t.Errorf("root runs %q, looked up in the agent's own folders first", s.argv[i+1])
	}
	if !strings.HasPrefix(s.argv[i+3], "PATH="+rootPath+"; export PATH\n") || !strings.Contains(guard, "\nPATH="+rootPath+"; export PATH") {
		t.Error("the script, or the chat's guard, looks its programs up there too")
	}
	for _, d := range strings.Split(rootPath, ":") { // /usr/local/bin was the agent's in the image
		if strings.Contains(d, "local") {
			t.Errorf("%s is not root's alone", d)
		}
	}
}

// A chat's repos and brief are for its own user: not for every other in the container, who sees its name in ps.
func TestAChatsFilesAreItsOwn(t *testing.T) {
	t.Parallel()
	h, bin := newBox(t, "exit 0\n")
	script(t, bin, "chown", `echo "$*" >> "`+h.Base+`/chown"`+"\n")
	os.Chmod(h.Work, 0o755)
	if err := h.Prepare(t.Context(), "agent-1", 200001, laid(t, "sum")); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(h.Work); fi.Mode().Perm()&7 != 0 {
		t.Errorf("the work folder stays open: %v", fi.Mode())
	}
	if b, _ := os.ReadFile(filepath.Join(h.Base, "chown")); !strings.Contains(string(b), "0:200001 "+h.Base+"/agent-1\n") {
		t.Errorf("its group: %s", b)
	}
	if fi, err := os.Stat(filepath.Join(h.Base, "agent-1")); err != nil || fi.Mode().Perm()&7 != 0 {
		t.Errorf("mode %v: anybody in the container goes through", fi.Mode())
	}
}

// claude is run from root's own copy, and only of a file that nobody else can change.
func TestClaudeIsRootsOwn(t *testing.T) {
	t.Parallel()
	lay := func(h Container) error { return h.Prepare(t.Context(), "agent-1", 200001, laid(t, "sum")) }
	h, _ := newBox(t, "echo one\n")
	if err := lay(h); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(h.Base, "bin", "claude")
	if b, _ := os.ReadFile(kept); !strings.Contains(string(b), "echo one") {
		t.Fatalf("the copy: %q", b)
	}
	if err := os.WriteFile(h.Claude, []byte("#!/bin/sh\necho another\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := lay(h); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(kept); !strings.Contains(string(b), "another") {
		t.Errorf("a new version is not taken: %q", b)
	}

	for name, spoil := range map[string]func(h Container) error{
		"the file is open to others":   func(h Container) error { return os.Chmod(h.Claude, 0o777) },
		"its folder is open to others": func(h Container) error { return os.Chmod(filepath.Dir(h.Claude), 0o777) },
		"the package is open to others": func(h Container) error {
			return os.Chmod(filepath.Dir(filepath.Dir(filepath.Dir(h.Claude))), 0o777)
		},
		"it is no program": func(h Container) error { return os.Chmod(h.Claude, 0o644) }, // as a checkout's file, which is root's too
		"it is a link": func(h Container) error {
			if err := os.Rename(h.Claude, h.Claude+"2"); err != nil {
				return err
			}
			return os.Symlink(h.Claude+"2", h.Claude)
		},
		"another than the image's": func(h Container) error {
			return os.WriteFile(h.Sum, []byte(strings.Repeat("0", 64)+"  claude.exe\n"), 0o644)
		},
	} {
		h, _ := newBox(t, "echo one\n")
		if err := spoil(h); err != nil {
			t.Fatal(err)
		}
		if err := lay(h); err == nil || !strings.Contains(err.Error(), "claude is not run") {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(h.Base, "bin", "claude")); err == nil {
			t.Errorf("%s: a copy is kept", name)
		}
		if err := h.Start(t.Context(), Turn{Chat: "agent-1", UID: 200001, ID: "1-1", Files: "sum"}); !errors.Is(err, ErrUnready) {
			t.Errorf("%s: started: %v", name, err)
		}
	}
	sum := sha256.Sum256([]byte("#!/bin/sh\necho one\n"))
	h, _ = newBox(t, "echo one\n")
	os.WriteFile(h.Sum, []byte(hex.EncodeToString(sum[:])+"  claude.exe\n"), 0o644)
	if err := lay(h); err != nil {
		t.Errorf("the image's own: %v", err)
	}
}

// A chat whose folder has another profile's files, or older ones, gets them laid out anew.
func TestAStartWantsTheProfilesFiles(t *testing.T) {
	t.Parallel()
	h, _ := newBox(t, "exit 0\n")
	if err := h.Prepare(t.Context(), "agent-1", 200001, laid(t, "sum")); err != nil {
		t.Fatal(err)
	}
	if err := h.Start(t.Context(), Turn{Chat: "agent-1", UID: 200001, ID: "1-1", Files: "other"}); !errors.Is(err, ErrUnready) {
		t.Errorf("started over the old files: %v", err)
	}
}

// After a lost ledger the numbers begin again, and the folders of before are still there.
func TestAUserIDIsNeverUsedTwice(t *testing.T) {
	t.Parallel()
	h, _ := newBox(t, "exit 0\n") // chown does nothing here: every folder is whose the test is
	if err := h.Prepare(t.Context(), "agent-old", 200009, laid(t, "sum")); err != nil {
		t.Fatal(err)
	}
	taken := ErrTaken{}
	if err := h.Prepare(t.Context(), "agent-new", os.Getuid(), laid(t, "sum")); !errors.As(err, &taken) || taken.Highest != os.Getuid() {
		t.Errorf("another's user: %v", err)
	}
	if err := h.Prepare(t.Context(), "agent-old", os.Getuid(), laid(t, "sum")); err != nil {
		t.Errorf("its own: %v", err)
	}

	r := newRig(t)
	x := &lostLedger{fakeHost: r.hosts["a1"], highest: firstUID + 40}
	r.Host = func(string) Host { return x }
	id := r.open("ada", "one")
	r.step(1)
	if s, _, _ := r.Status(id); s != fleetapi.ChatWorking {
		t.Fatalf("it is %s", s)
	}
	for _, turn := range x.turns {
		if turn.UID != firstSpare+1 {
			t.Errorf("it runs as %d", turn.UID)
		}
	}
	if c, _ := r.Get(id); c.uid() != firstSpare+1 {
		t.Errorf("the chat keeps %d", c.uid())
	}
}

type lostLedger struct {
	*fakeHost
	highest int
}

func (l *lostLedger) Prepare(ctx context.Context, chat string, uid int, r io.Reader) error {
	if uid <= l.highest {
		return ErrTaken{l.highest}
	}
	return l.fakeHost.Prepare(ctx, chat, uid, r)
}

// A login's answers of a day have an end, over all its chats of the entry, which is said; another login's go on.
func TestTheAnswersOfADay(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.Turns = func(Chat) []Turns { return []Turns{{Most: 2, Of: func(p string) bool { return p == "help" }}} }
	yes := func() error { return nil }
	answer := func() { r.step(1); r.hosts["a1"].finish(ok("x")); r.step(1) }
	one := r.open("ada", "1")
	answer()
	two := r.open("ada", "2")
	r.send(two, "3") // kept, and answered with the one before it
	answer()
	many := ErrTooMany{}
	_, err := r.Send(one, "4", who.Person{Login: "Ada"}, "", r.now, yes)
	if !errors.As(err, &many) || !strings.Contains(err.Error(), "2 answers in the last 24 hours") || !strings.Contains(err.Error(), "the next is possible in") {
		t.Errorf("the third: %v", err)
	}
	if ms, _, _ := r.Messages(one, 0); len(ms) != 2 {
		t.Errorf("it was kept: %+v", ms)
	}
	bob := r.open("bob", "1")
	r.step(1)
	if s, _, _ := r.Status(bob); s != fleetapi.ChatWorking {
		t.Errorf("another login is %s", s)
	}
	r.now = r.now.Add(turnsIn)
	if _, err := r.Send(two, "5", who.Person{Login: "ada"}, "", r.now, yes); err != nil {
		t.Errorf("a day later: %v", err)
	}
}

// A chat is removed once it has ended, with its words and files; its answers still count for the day, also after a restart.
func TestAChatIsRemoved(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.Sessions = t.TempDir()
	r.Turns = func(Chat) []Turns { return []Turns{{Most: 1, Of: func(string) bool { return true }}} }
	id := r.open("ada", "my words")
	r.step(1)
	r.hosts["a1"].finish(ok("x"))
	r.step(1)
	if err := r.Remove(id, r.now); !errors.Is(err, ErrGoesOn) {
		t.Errorf("one that goes on: %v", err)
	}
	if err := r.End(id, r.now); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(r.Sessions, id+".s.jsonl")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove(id, r.now); err != nil {
		t.Fatal(err)
	}
	if err := r.Remove(id, r.now); !errors.Is(err, ledger.ErrNoChat) {
		t.Errorf("once more: %v", err)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("its file: %v", err)
	}
	gone := func(when string) {
		t.Helper()
		if _, there := r.Get(id); there || len(r.All()) != 0 {
			t.Errorf("%s it is there", when)
		}
		if ms, _, err := r.Messages(id, 0); err != nil || len(ms) != 0 {
			t.Errorf("%s its words: %+v %v", when, ms, err)
		}
		many := ErrTooMany{}
		if _, err := r.Create(Chat{Profile: "help", Owner: "ada"}, "2", "", r.now, func(_, _ []Chat) error { return nil }, nil); !errors.As(err, &many) {
			t.Errorf("%s its answer does not count: %v", when, err)
		}
	}
	gone("removed,")
	r.boot(r.DB, r.Dir)
	r.Turns = func(Chat) []Turns { return []Turns{{Most: 1, Of: func(string) bool { return true }}} }
	gone("after a restart,")
	r.step(1) // the agent lets go of it
	if h := r.hosts["a1"]; !slices.Contains(h.ended, id) {
		t.Errorf("its agent still has it: %v", h.ended)
	}
	if rows, _ := r.DB.Chats(); len(rows) != 1 || strings.Contains(string(rows[0].State), "my words") {
		t.Errorf("kept for the day: %+v", rows)
	}
	r.now = r.now.Add(turnsIn)
	r.step(1)
	if rows, err := r.DB.Chats(); err != nil || len(rows) != 0 {
		t.Errorf("a day later: %+v %v", rows, err)
	}
}

// Who loses the right in the middle of a turn has it ended, and gets no answer of it.
func TestARightLostInATurnEndsIt(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.open("ada", "one")
	r.step(1)
	r.no["ada"] = true
	r.step(1)
	h := r.hosts["a1"]
	if len(h.ended) != 1 || h.ended[0] != id {
		t.Fatalf("its container was asked to end %q", h.ended)
	}
	h.finish(ok("too late"))
	r.step(2)
	if ms, _, _ := r.Messages(id, 0); len(ms) != 1 {
		t.Errorf("answered: %+v", ms)
	}
	if c, _ := r.Get(id); c.Turn != nil {
		t.Errorf("the turn goes on: %+v", c.Turn)
	}
	r.no["ada"] = false
	r.now = r.now.Add(time.Second)
	r.step(1)
	if s, _, _ := r.Status(id); s != fleetapi.ChatWorking {
		t.Errorf("with the right again: %s", s)
	}
}

// A chat at work says so when its agent is not up.
func TestATurnOnAnAgentThatIsDownSaysWhy(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	id := r.open("ada", "one")
	r.step(1)
	r.held["a1"] = true
	if s, _, why := r.Status(id); s != fleetapi.ChatWorking || why != "held back" {
		t.Errorf("%s, %q", s, why)
	}
}

// Two chats of one user id, laid out at the same moment: one of them is told, and the
// folder is its user's before the next may look.
func TestTwoChatsAtOnceGetNoOneUserID(t *testing.T) {
	t.Parallel()
	h, bin := newBox(t, "exit 0\n")                              // chown does nothing here: every folder is whose the test is
	script(t, bin, "rm", "sleep 0.3; exec /usr/bin/rm \"$@\"\n") // between the look and the folder
	script(t, bin, "chown", `case "$2" in */home) flock -n "`+h.Base+`/uid.lock" true && echo "$2" >> "`+h.Base+`/late";; esac; exit 0`+"\n")
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range errs {
		files := laid(t, "sum")
		wg.Go(func() { errs[i] = h.Prepare(t.Context(), fmt.Sprintf("agent-%d", i), os.Getuid(), files) })
	}
	wg.Wait()
	taken := 0
	for _, err := range errs {
		if errors.As(err, &ErrTaken{}) {
			taken++
		} else if err != nil {
			t.Error(err)
		}
	}
	if taken != 1 {
		t.Errorf("%d of two were told that the user id is taken: %v", taken, errs)
	}
	if b, err := os.ReadFile(filepath.Join(h.Base, "late")); err == nil {
		t.Errorf("given to its user after the lock: %s", b)
	}
}

// Everybody is answered in the end, with any number of slots, logins and agents.
func TestEverybodyIsAnswered(t *testing.T) {
	t.Parallel()
	for slots := 1; slots <= 3; slots++ {
		for _, agents := range [][]string{{"a1"}, {"a1", "a2"}} {
			for _, who := range [][]string{{"ada"}, {"ada", "bob"}, {"ada", "bob", "cyd", "dee"}} {
				r := newRig(t)
				p := r.conf.Profiles["help"]
				p.Slots, p.Agents = slots, agents
				r.conf.Profiles["help"] = p
				var ids []string
				for i := range 3 {
					for _, w := range who {
						ids = append(ids, r.open(w, fmt.Sprint(w, i)))
					}
				}
				left := len(ids)
				for n := 0; n < 60 && left > 0; n++ {
					r.step(1)
					for _, h := range r.hosts {
						h.finish(ok("x"))
					}
					left = 0
					for _, id := range ids {
						if s, _, _ := r.Status(id); s != fleetapi.ChatIdle {
							left++
						}
					}
				}
				if left > 0 {
					t.Errorf("slots %d, agents %d, logins %d: %d chats are never answered", slots, len(agents), len(who), left)
				}
			}
		}
	}
}
