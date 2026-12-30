package devpods

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/target"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// These run against a real docker, with the devpod's image, one at a time (a
// manager removes the devpods it does not know), and leave nothing:
//
//	DEVPODS_TEST_IMAGE=fleet-devpod:latest go test ./internal/devpods -run Docker
//
// claude is a script in them: it runs what a message says after "run:", and
// answers with what that printed. Every token is made up.

const fakeClaude = `#!/bin/bash
prev= new=
while [ $# -gt 0 ]; do
  case $1 in --session-id) new=$2; shift ;; --resume) prev=$2; shift ;; esac; shift
done
login=$(cat <&3); exec 3<&-
p=$HOME/.claude/projects/${PWD//[^A-Za-z0-9]/-}; mkdir -p "$p"
[ -z "$prev" ] || cat "$p/$prev.jsonl" > "$p/$new.jsonl"
in=$(cat)
n=$(cat "$p/$new.jsonl" 2>/dev/null | wc -l)
out=$(bash -c "$(sed -n 's/.*run: //p' <<< "$in" | tail -n 1)" 2>&1)
jq -cn --arg i "$in" --arg o "$out" --arg l "$login" '{in: $i, out: $o, login: $l}' >> "$p/$new.jsonl"
jq -cn --arg o "$out" '{type: "assistant", message: {content: [{type: "text", text: $o}]}}'
jq -cn --arg o "$n before, login of ${#login}: $out" '{type: "result", subtype: "success", is_error: false, result: $o}'
`

type podRig struct {
	*testing.T
	pods  *Manager
	chats *agentchat.Manager
	rooms []accounts.Account
	idle  atomic.Value
}

func fakeLogin(account string) string { return "sk-ant-oat01-" + account + strings.Repeat("Zq7", 20) }

// dockerCLI is the manager's docker in the rigs: a test may put another in its place before it makes one.
var dockerCLI = []string{"docker"}

func newPodRig(t *testing.T, rooms ...accounts.Account) *podRig {
	image := os.Getenv("DEVPODS_TEST_IMAGE")
	if image == "" {
		t.Skip("DEVPODS_TEST_IMAGE is not set")
	}
	docker := dockerCLI
	ctx := context.Background()
	fake := "devpods-test:" + strings.ToLower(strings.ReplaceAll(t.Name(), "/", "-"))
	file := "FROM " + image + "\nUSER 0\nCOPY --chmod=755 claude /usr/local/bin/claude.new\nRUN rm -f /usr/local/bin/claude && mv /usr/local/bin/claude.new /usr/local/bin/claude\nUSER 10001:10001\n"
	dir := t.TempDir()
	for n, s := range map[string]string{"Dockerfile": file, "claude": fakeClaude} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := (target.Exec{}).Run(ctx, []string{"docker", "build", "-q", "-t", fake, dir}, nil); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	db, err := ledger.Open(filepath.Join(t.TempDir(), "l.db"))
	if err != nil {
		t.Fatal(err)
	}
	r := &podRig{T: t, rooms: rooms}
	conf := custom.Config{Profiles: map[string]custom.Profile{"dev": {Devpod: true}}}
	r.chats = &agentchat.Manager{DB: db, Dir: dir, Config: func() custom.Config {
		p := conf.Profiles["dev"]
		p.Idle, _ = r.idle.Load().(string)
		return custom.Config{Profiles: map[string]custom.Profile{"dev": p}}
	}, Log: t.Logf, May: func(agentchat.Chat) bool { return true }, Free: func(string) (string, bool) { return "", false }}
	b := access.New(time.Now, func(chat string, rec api.Record) { _ = db.AddDevpodAccess(chat, rec) })
	b.Owner = func(chat string) string { c, _ := r.chats.Get(chat); return strings.ToLower(c.Owner) }
	r.pods = &Manager{Config: Config{Exec: docker, Image: fake, Max: 12, PerAccount: 2, CPU: 2, CPUShare: 0.5, MemGB: 0.5, DiskGB: 1, Processes: 512, DNS: []string{"1.1.1.1"}},
		Docker: target.Exec{}, Awake: func(context.Context) bool { return true }, Rooms: func() []accounts.Account { return r.rooms }, Login: fakeLogin,
		Live: r.chats.PodLive, Changed: r.chats.PodChanged, Broker: b, Log: t.Logf}
	b.Notify = r.pods.Notify
	r.chats.Pods, r.chats.Host = r.pods, func(string) agentchat.Host { return r.pods }
	if err := r.chats.Load(); err != nil {
		t.Fatal(err)
	}
	there, err := r.pods.list(ctx) // of a run that was killed: a manager would take them on
	if err != nil {
		t.Fatal(err)
	}
	for owner := range there {
		_ = r.pods.remove(ctx, owner)
	}
	run, stop := context.WithCancel(ctx)
	podsDone, chatsDone := make(chan struct{}), make(chan struct{})
	go func() { r.pods.Run(run); close(podsDone) }()
	go func() { r.chats.Run(run); close(chatsDone) }()
	t.Cleanup(func() {
		stop()
		for what, done := range map[string]chan struct{}{"the manager": podsDone, "the chats": chatsDone} {
			select {
			case <-done:
			case <-time.After(mostWait):
				t.Errorf("%s did not end in %v", what, mostWait)
			}
		}
		r.pods.mu.Lock() // a link outlives Run, and would attach to the next test's devpod of the same owner
		for _, p := range r.pods.pods {
			if p.stop != nil {
				p.stop()
			}
		}
		r.pods.mu.Unlock()
		there, _ := r.pods.list(ctx)
		for owner := range there {
			_ = r.pods.remove(ctx, owner)
		}
		_, _ = r.pods.docker(ctx, nil, "rmi", "-f", fake)
		db.Close()
	})
	return r
}

func (r *podRig) open(owner, text string) string {
	r.Helper()
	c, err := r.chats.Create(agentchat.Chat{Profile: "dev", Owner: owner, By: who.Person{Login: owner}}, text, "", time.Now(), func(_, _ []agentchat.Chat) error { return nil }, nil)
	if err != nil {
		r.Fatal(err)
	}
	return c.ID
}

func (r *podRig) send(id, text string) {
	r.Helper()
	c, _ := r.chats.Get(id)
	if _, err := r.chats.Send(id, text, agentchat.Writer{Login: c.Owner, Person: who.Person{Login: c.Owner}}, "", time.Now(), func() error { return nil }); err != nil {
		r.Fatal(err)
	}
}

// mostWait is the longest that a test waits for one thing.
const mostWait = 90 * time.Second

// soon is a context for one docker command, or for a few.
func (r *podRig) soon() context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), mostWait)
	r.Cleanup(cancel)
	return ctx
}

// until waits for something, for at most mostWait.
func (r *podRig) until(what string, is func() bool) {
	r.Helper()
	for end := time.Now().Add(mostWait); !is(); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			r.Fatalf("it never came to this: %s", what)
		}
	}
}

// answer is the chat's nth answer.
func (r *podRig) answer(id string, n int) (text string) {
	r.Helper()
	r.until(fmt.Sprintf("answer %d of %s", n, id), func() bool {
		ms, _, _ := r.chats.Messages(id, 0)
		k := 0
		for _, m := range ms {
			if m.Role == fleetapi.TurnAssistant {
				if k++; k == n {
					text = m.Text
					return true
				}
			}
		}
		return false
	})
	return text
}

func (r *podRig) backup(id, not string) string {
	r.Helper()
	sum := ""
	r.until("a new backup", func() bool {
		if c, _ := r.chats.Get(id); c.Pod != nil {
			sum = c.Pod.Backup
		}
		return sum != "" && sum != not
	})
	return sum
}

func (r *podRig) in(id, script string) string {
	out, err := r.pods.in(r.soon(), nil, id, `cd "$HOME"; `+script)
	return strings.TrimSpace(string(out) + fmt.Sprint(map[bool]any{true: "", false: err}[err == nil]))
}

const madeUp = "ghp_0MadeUpTokenOfNobody0123456789abcd"

func (r *podRig) client(id, owner string) (stop func()) {
	r.Helper()
	b := r.pods.Broker
	sub, off := r.pods.Watch(id)
	gone := b.Connect(id, owner, "laptop")
	if err := b.Offer(id, owner, []api.Offered{{Kind: api.GitHub}}); err != nil {
		r.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-sub.More:
			}
			for _, e := range sub.Take() {
				if a, ok := e.Data.(api.Ask); ok {
					_ = b.AnswerFrom(id, owner, "laptop", a.ID, api.Answer{Values: map[string]string{"token": madeUp}})
				}
			}
		}
	}()
	return func() { cancel(); off(); gone() }
}

func TestDockerAChatIsSavedAndResumed(t *testing.T) {
	r := newPodRig(t, accounts.Account{Name: "a1", WeekRoom: 10})
	const setup = `git clone -q https://github.com/octocat/Hello-World.git r 2> /dev/null && cd r && git config user.email ada@example.com && git config user.name ada && git checkout -q -b topic && echo one > one && git add one && git commit -qm one && echo two > two && echo changed >> README && git status --short | wc -l`
	id := r.open("ada", "run: "+setup)
	if got := r.answer(id, 1); got != fmt.Sprintf("0 before, login of %d: 2", len(fakeLogin("a1"))) {
		t.Fatalf("answer %q", got)
	}
	if s := r.chats.PodState(id); s == nil || s.State != api.Running {
		t.Errorf("state %+v", s)
	}
	first := r.backup(id, "")

	stop := r.client(id, "ada")
	r.until("the token", func() bool {
		return strings.Contains(r.in(id, `printf 'protocol=https\nhost=github.com\n\n' | git credential fill`), madeUp)
	})
	r.send(id, `run: t=$(printf 'protocol=https\nhost=github.com\n\n' | git credential fill | sed -n 's/^password=//p'); echo "got ${#t} $t"; echo "$t" > r/leak`)
	if got := r.answer(id, 2); !strings.Contains(got, fmt.Sprintf("got %d [masked]", len(madeUp))) || !strings.HasPrefix(got, "1 before") {
		t.Errorf("answer %q", got)
	}
	second := r.backup(id, first)
	stop()
	r.send(id, "run: rm r/leak; echo ok")
	r.answer(id, 3)
	sum := r.backup(id, second)

	var saved bytes.Buffer
	if err := r.pods.Backup(context.Background(), id, sum, &saved); err != nil || saved.Len() == 0 {
		t.Fatal(err)
	}
	is, err := ReadManifest(bytes.NewReader(saved.Bytes()))
	if err != nil || is.Chat != id {
		t.Fatalf("%+v %v", is, err)
	}
	open := r.in(id, `cd /tmp && mkdir x && cd x && tar xzf $HOME/.devpod/backup-*.tar.gz && cat session.jsonl manifest.json git/*.diff; git -C $HOME/work/r bundle verify /tmp/x/git/1.bundle 2>&1 | head -3`)
	if strings.Contains(open, madeUp) || strings.Contains(open, fakeLogin("a1")) || !strings.Contains(open, "[masked]") || !strings.Contains(open, "+two") {
		t.Errorf("the backup: %s", open)
	}

	// It is destroyed as it sleeps, and nothing of it is left.
	r.idle.Store("1s")
	r.until("gone", func() bool { s := r.chats.PodState(id); return s.State == api.Lost && s.Backup == sum })
	r.until("no container", func() bool { l, err := r.pods.list(context.Background()); return err == nil && len(l) == 0 })
	r.idle.Store("")
	r.send(id, "run: cd r && git log --format=%s -1 && git branch --show-current && cat one two && tail -n 1 README && ls")
	time.Sleep(3 * time.Second)
	if _, _, why := r.chats.Status(id); !strings.Contains(why, "backup") {
		t.Errorf("why %q", why)
	}
	file := filepath.Join(t.TempDir(), "b")
	if err := os.WriteFile(file, saved.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.chats.PodRestore(id, is.Session, file, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := r.answer(id, 4); !strings.HasPrefix(got, "3 before") || !strings.Contains(got, "one\ntopic\none\ntwo\nchanged") {
		t.Errorf("resumed: %q; %s", got, r.in(id, "cat work/RESTORE.md"))
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("the backup is still with fleetd")
	}
	if err := r.chats.PodRestore(id, is.Session, file, time.Now()); err != agentchat.ErrNotGone {
		t.Errorf("a backup over one that runs: %v", err)
	}
}

func TestDockerNothingLeavesWithoutTheMask(t *testing.T) {
	r := newPodRig(t, accounts.Account{Name: "a1", WeekRoom: 10})
	id := r.open("ada", "run: echo one")
	r.answer(id, 1)
	first := r.backup(id, "")
	// What a merge or a stash changed itself is no commit's diff, and is found all the same.
	r.send(id, `run: v=$(devpod-link login get); for d in merged stashed; do git init -q -b main $d; cd $d; git config user.name ada; git config user.email ada@example.com; echo 1 > f; git add f; git commit -qm base; git checkout -q -b x; echo x > g; git add g; git commit -qm x; git checkout -q main; echo y > h; git add h; git commit -qm y; if [ $d = merged ]; then git merge -q --no-commit x > /dev/null 2>&1; echo "$v" > leak; git add leak; git commit -qm m; else echo "$v" > f; git stash -q; fi; cd ..; done; echo made`)
	if text := r.answer(id, 2); !strings.HasSuffix(text, "made") {
		t.Fatal(text)
	}
	r.backup(id, first) // the devpod has the newest alone: one is read when it is there
	file, _ := r.saved(id)
	if out, err := (target.Exec{}).Run(context.Background(), []string{"tar", "xzOf", file, "manifest.json"}, nil); err != nil || strings.Count(string(out), "its unpushed commits have a value") != 2 {
		t.Errorf("both are not named: %s %v", out, err)
	}
	if out, err := (target.Exec{}).Run(context.Background(), []string{"tar", "tzf", file}, nil); err != nil || strings.Contains(string(out), ".bundle") {
		t.Errorf("a bundle left with a value in it: %s %v", out, err)
	}
	// The mask's program is the container's own: what cannot reach it says nothing.
	c, _ := r.chats.Get(id)
	broken := strings.ReplaceAll(lookScript, "devpod-link mask", "DEVPOD_DIR=/nowhere devpod-link mask")
	turn := strings.Fields(r.in(id, "ls .devpod/turns/*.code | xargs -n1 basename -s .code"))[0]
	if out, err := r.pods.in(context.Background(), nil, id, broken, turn, "1000", "1"); err == nil || len(out) > 0 {
		t.Errorf("a look without the mask: %q %v", out, err)
	}
	broken = strings.ReplaceAll(exportScript, "devpod-link mask", "DEVPOD_DIR=/nowhere devpod-link mask")
	if out, err := r.pods.in(context.Background(), nil, id, broken, id, c.Session, "100000"); err == nil || len(out) > 0 {
		t.Errorf("an export without the mask: %q %v", out, err)
	}
}

func TestDockerTwelveAtOnceOnSixAccounts(t *testing.T) {
	var rooms []accounts.Account
	for i := range 6 {
		rooms = append(rooms, accounts.Account{Name: fmt.Sprintf("a%d", i), WeekRoom: float64(i)})
	}
	r := newPodRig(t, rooms...)
	var ids []string
	for i := range 13 {
		ids = append(ids, r.open(fmt.Sprintf("p%d", i), "run: echo hi"))
	}
	r.until("twelve run and one waits", func() bool {
		l := r.pods.List()
		n := 0
		for _, p := range l.Devpods {
			if p.State == api.Running {
				n++
			}
		}
		return n == 12 && l.Waiting == 1
	})
	if status, place, why := r.chats.Status(ids[12]); status != fleetapi.ChatQueued || place != 1 || !strings.Contains(why, "all 12 devpods are taken") {
		t.Errorf("the thirteenth: %s %d %q", status, place, why)
	}
	on := map[string]int{}
	for _, p := range r.pods.List().Devpods {
		on[p.Account]++
	}
	for _, a := range rooms {
		if on[a.Name] != 2 {
			t.Errorf("devpods by account: %v", on)
			break
		}
	}
	for _, id := range ids[:12] {
		if status, _, _ := r.chats.Status(id); status == fleetapi.ChatQueued {
			continue
		}
		r.answer(id, 1)
	}
}

func TestDockerTheNetworkAndTheUsers(t *testing.T) {
	r := newPodRig(t, accounts.Account{Name: "a1", WeekRoom: 10})
	a, b := r.open("ada", "run: echo a"), r.open("bob", "run: echo b")
	r.answer(a, 1)
	r.answer(b, 1)
	r.backup(a, "")
	r.backup(b, "")
	ip, err := r.pods.docker(context.Background(), nil, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}} {{.Gateway}}{{end}}", name("bob"))
	if err != nil {
		t.Fatal(err)
	}
	other, host, _ := strings.Cut(strings.TrimSpace(string(ip)), " ")
	if got := r.in(b, "nohup python3 -m http.server 8099 > /dev/null 2>&1 & sleep 1; curl -s -m 3 -o /dev/null -w %{http_code} http://127.0.0.1:8099/"); got != "200" {
		t.Fatalf("the other's own server: %q", got)
	}
	for _, at := range []string{other + ":8099", host + ":22", "169.254.169.254:80", "10.0.0.1:80", "192.168.0.1:80", "100.100.100.100:53"} {
		if got := r.in(a, "timeout 3 bash -c 'exec 3<>/dev/tcp/"+strings.ReplaceAll(at, ":", "/")+"' 2>/dev/null && echo open || echo closed"); got != "closed" {
			t.Errorf("%s from a devpod: %s", at, got)
		}
	}
	if got := r.in(a, "curl -s -m 10 -o /dev/null -w %{http_code} https://github.com"); got != "200" {
		t.Errorf("the internet: %q", got)
	}
	if got := r.in(a, "kill -9 1 7 2>&1 | wc -l; cat /proc/1/environ 2>&1 | wc -c; sudo -n id 2>/dev/null; id -u; grep -c 'CapEff:.0*$' /proc/self/status"); !strings.HasSuffix(got, "10101\n1") {
		t.Errorf("the user: %q", got)
	}
	if got := r.in(a, "echo alive"); got != "alive" {
		t.Errorf("devpod-link could be stopped: %q", got)
	}
	if out, err := r.pods.docker(context.Background(), nil, "inspect", name("ada")); err != nil || strings.Contains(string(out), "sk-ant") {
		t.Errorf("docker inspect has the login (%v)", err)
	}
}

func TestDockerARestartOfFleetdKeepsDevpods(t *testing.T) {
	r := newPodRig(t, accounts.Account{Name: "a1", WeekRoom: 10}, accounts.Account{Name: "a2", WeekRoom: 5})
	id := r.open("ada", "run: echo a > a; echo made")
	r.answer(id, 1)
	first := r.backup(id, "")
	r.pods.Limited(id, time.Now()) // the next turn has another account's login
	r.send(id, "run: echo more")
	r.answer(id, 2)
	r.backup(id, first)
	again := &Manager{Config: r.pods.Config, Docker: target.Exec{}, Awake: r.pods.Awake, Rooms: r.pods.Rooms, Login: fakeLogin,
		Live: r.pods.Live, Changed: func() {}, Broker: access.New(time.Now, nil), Log: t.Logf}
	if _, known := again.State(id); known {
		t.Error("it is known before the machine was asked")
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { again.Run(ctx); close(done) }()
	defer func() { stop(); <-done }()
	r.until("it is known again", func() bool { s, known := again.State(id); return known && s == api.Running })
	if l := again.List(); len(l.Devpods) != 1 || l.Devpods[0].Account != "a2" || l.Devpods[0].Owner != "ada" {
		t.Errorf("listed %+v", l)
	}
	if got := r.in(id, "cat work/a"); got != "a" {
		t.Errorf("its files: %q", got)
	}

	// One that fleetd was making as it was killed has no mark, whatever else it has.
	if _, err := r.pods.docker(ctx, nil, "exec", "-u", linkUser, name("ada"), "rm", "/run/devpod/account"); err != nil {
		t.Fatal(err)
	}
	third := &Manager{Config: r.pods.Config, Docker: target.Exec{}, Awake: r.pods.Awake, Rooms: r.pods.Rooms, Login: fakeLogin,
		Live: r.pods.Live, Changed: func() {}, Broker: access.New(time.Now, nil), Log: t.Logf}
	third.init()
	third.sync(ctx)
	if s, known := third.State(id); !known || s != "" {
		t.Errorf("half made: %q %v", s, known)
	}
	if l, err := third.list(ctx); err != nil || len(l) != 0 {
		t.Errorf("it is left: %v %v", l, err)
	}
}

// Where docker cannot limit the disk, the look every syncEvery does.
func TestDockerOneThatFillsTheDiskIsDestroyed(t *testing.T) {
	r := newPodRig(t, accounts.Account{Name: "a1", WeekRoom: 10})
	r.pods.noQuota.Store(true)
	id := r.open("ada", "run: fallocate -l 1300000000 fill; stat -c %s fill")
	if got := r.answer(id, 1); !strings.HasSuffix(got, "1300000000") {
		t.Fatalf("it could not be filled: %q", got)
	}
	r.until("it is destroyed", func() bool { return r.chats.PodState(id).State == api.Lost })
	if l, err := r.pods.list(context.Background()); err != nil || len(l) != 0 {
		t.Errorf("left: %v %v", l, err)
	}
	if _, why := r.pods.Place(id); !strings.Contains(why, "1 GB on disk") {
		t.Errorf("why: %q", why)
	}
}

// A command that needs more memory than there is dies alone.
func TestDockerMemoryEndsTheCommandAlone(t *testing.T) {
	r := newPodRig(t, accounts.Account{Name: "a1", WeekRoom: 10})
	id := r.open("ada", `run: python3 -c "x = bytearray(900 * 1024 * 1024)"; echo "ended with $?"`)
	if got := r.answer(id, 1); !strings.Contains(got, "ended with 137") {
		t.Errorf("answer %q", got)
	}
	r.send(id, "run: echo still here")
	if got := r.answer(id, 2); !strings.HasPrefix(got, "1 before") || !strings.HasSuffix(got, "still here") {
		t.Errorf("after it: %q", got)
	}
}

// A turn is followed while it runs, stopped, and read again; what leaves is masked.
func TestDockerATurnIsFollowedAndStopped(t *testing.T) {
	r := newPodRig(t, accounts.Account{Name: "a1", WeekRoom: 10})
	id := r.open("ada", "run: echo first")
	r.answer(id, 1)
	r.backup(id, "")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	const long = "00000000-0000-4000-8000-000000000001"
	turn := agentchat.Turn{Chat: id, ID: "9-9", Session: long, Prompt: "run: sleep 50"}
	c, _ := r.chats.Get(id)
	turn.Files = r.in(id, "cat .devpod/profile.sum")
	turn.Prev = c.Session
	if err := r.pods.Start(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if err := r.pods.Start(ctx, turn); err != nil {
		t.Errorf("the same start again: %v", err)
	}
	if n := r.in(id, "cat .devpod/turns/*.pid | wc -l; ls .devpod/turns/9-9.started; pgrep -xc sleep"); !strings.HasSuffix(n, "\n1") {
		t.Errorf("%s run", n)
	}
	r.in(id, `printf '{"type":"assistant","message":{"content":[{"type":"text","text":"%s"}]}}\n' "$(devpod-link login get)" >> .devpod/turns/9-9.out`)
	var tail, wrote bytes.Buffer
	ended := make(chan error, 1)
	go func() { ended <- r.pods.Tail(ctx, id, "9-9", &tail) }()
	time.Sleep(2 * time.Second)
	if err := r.pods.Stop(ctx, id, "9-9"); err != nil {
		t.Fatal(err)
	}
	if n := r.in(id, "pgrep -fc '[s]leep 50|bin/[c]laude'"); !strings.HasPrefix(n, "0") {
		t.Errorf("after the stop %s run", n)
	}
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("the tail: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the tail goes on after the turn")
	}
	if err := r.pods.Wrote(ctx, id, "9-9", &wrote); err != nil {
		t.Error(err)
	}
	for what, got := range map[string]string{"tail": tail.String(), "wrote": wrote.String()} {
		if !strings.Contains(got, "[masked]") || strings.Contains(got, fakeLogin("a1")) {
			t.Errorf("%s: %q", what, got)
		}
	}
	if s, err := r.pods.Look(ctx, id, "9-9"); err != nil || s.State != "done" {
		t.Errorf("a stopped turn: %+v %v", s, err)
	}
}

// saved is a chat's last backup, on its owner's computer.
func (r *podRig) saved(id string) (file, session string) {
	r.Helper()
	c, _ := r.chats.Get(id)
	var b bytes.Buffer
	if err := r.pods.Backup(r.soon(), id, c.Pod.Backup, &b); err != nil {
		r.Fatal(err)
	}
	is, err := ReadManifest(bytes.NewReader(b.Bytes()))
	if err != nil {
		r.Fatal(err)
	}
	file = filepath.Join(r.TempDir(), "b")
	if err := os.WriteFile(file, b.Bytes(), 0o600); err != nil {
		r.Fatal(err)
	}
	return file, is.Session
}

func TestDockerOneDevpodForAllChatsOfAPerson(t *testing.T) {
	r := newPodRig(t, accounts.Account{Name: "a1", WeekRoom: 10}, accounts.Account{Name: "a2", WeekRoom: 5})
	var ids []string
	for i := range 4 { // at one moment, and the login is one however it is spelled
		ids = append(ids, r.open([]string{"ada", "Ada"}[i%2], "run: echo mine > mine; until [ -e go ]; do sleep 0.2; done; id -u"))
	}
	runs := func() (n int, waits string) {
		for _, id := range ids {
			if c, _ := r.chats.Get(id); c.Turn != nil && c.Turn.Live {
				n++
			} else if _, _, why := r.chats.Status(id); c.Turn == nil && strings.Contains(why, "3 of your chats have a turn") {
				waits = id
			}
		}
		return n, waits
	}
	waits := ""
	r.until("three run and one waits with a word", func() bool { n, w := runs(); waits = w; return n == 3 && w != "" })
	if l, err := r.pods.list(context.Background()); err != nil || len(l) != 1 {
		t.Fatalf("devpods: %v %v", l, err)
	}
	if l := r.pods.List(); len(l.Devpods) != 1 || l.Devpods[0].Chats != 4 || l.Devpods[0].Owner != "ada" {
		t.Errorf("listed: %+v", l)
	}
	var on []string
	for _, id := range ids {
		if id != waits {
			on = append(on, id)
		}
	}
	a, b, c := on[0], on[1], on[2]
	// One chat can neither read, nor end, nor pass for another.
	got := r.in(a, "cat /work/"+b+"/work/mine 2>/dev/null; ls /work/"+b+" 2>/dev/null; kill -KILL $(pgrep -x sleep) 2>/dev/null; for p in $(pgrep -x claude); do cat /proc/$p/environ 2>/dev/null; done | tr '\\0' '\\n' | grep ^HOME= | sort -u; echo x 2>/dev/null > /run/devpod/chats/10199; ls /run/devpod/chats 2>/dev/null; :")
	if got != "HOME=/work/"+a {
		t.Errorf("one chat has of another: %q", got)
	}
	// A stop ends that chat's turn alone, and the one that waited is next.
	if _, err := r.chats.Stop(context.Background(), a, who.Person{Login: "ada"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	r.until("the fourth runs", func() bool { x, _ := r.chats.Get(waits); return x.Turn != nil && x.Turn.Live })
	for _, id := range []string{b, c} {
		if x, _ := r.chats.Get(id); x.Turn == nil {
			t.Errorf("%s was ended by the stop of another", id)
		}
	}
	// The account runs out: the next turn has another login, those that run go on.
	r.pods.Limited(b, time.Now())
	for _, id := range []string{b, c, waits} {
		r.in(id, "touch work/go")
	}
	users := map[string]bool{}
	for _, id := range []string{b, c, waits} {
		text := r.answer(id, 1)
		users[text[strings.LastIndex(text, " ")+1:]] = true
		r.backup(id, "")
	}
	if len(users) != 3 {
		t.Errorf("their users: %v", users)
	}
	first, _ := r.chats.Get(b)
	r.send(b, "run: echo again; git init -q own; cd own; git config user.name ada; git config user.email ada@example.com; echo 1 > f; git add f; git commit -qm base; git worktree add -q -b side ../side; echo loose > ../side/loose; echo kept > ../side/f; echo s1 > f; git stash -q; echo s2 > f; git stash -q -m newest")
	if text := r.answer(b, 2); !strings.HasPrefix(text, "1 before") {
		t.Errorf("after the login was changed: %q", text)
	}
	r.backup(b, first.Pod.Backup)
	if l := r.pods.List(); l.Devpods[0].Account != "a2" {
		t.Errorf("it is on %s", l.Devpods[0].Account)
	}
	// One that ends leaves nothing, and the others stay.
	file, session := r.saved(b)
	if err := r.pods.End(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	r.until("its place is gone", func() bool { s, _ := r.pods.State(b); return s == "" })
	if got := r.in(c, "[ ! -e /work/"+b+" ] && cat work/mine"); got != "mine" {
		t.Errorf("after another's end: %q", got)
	}
	// It comes back into the devpod that runs, as another user.
	if err := r.chats.PodRestore(b, session, file, time.Now()); err != nil {
		t.Fatal(err)
	}
	r.send(b, "run: id -u; ls; cat own/f side/f side/loose; git -C side branch --show-current; git -C own worktree list | wc -l")
	if text := r.answer(b, 3); !strings.HasPrefix(text, "2 before") || !strings.HasSuffix(text, "10105\nown\nside\n1\nkept\nloose\nside\n2") {
		t.Errorf("resumed beside the others: %q; %s", text, r.in(b, "cat work/RESTORE.md"))
	}
	if got := r.in(b, "cd work/own; git stash list --format=%gs | sed 's/ on .*//; s/.*: //'; git stash show -p stash@{1} | tail -1"); got != "newest\nWIP\n+s1" {
		t.Errorf("its stashes: %q", got)
	}
	// They sleep together: none while one has a turn, and the devpod ends with them.
	r.send(c, "run: sleep 6")
	r.until("its turn", func() bool { x, _ := r.chats.Get(c); return x.Turn != nil && x.Turn.Live })
	r.idle.Store("1s")
	time.Sleep(3 * time.Second)
	if s := r.chats.PodState(b); s.State != api.Running {
		t.Errorf("one sleeps while another has a turn: %+v", s)
	}
	r.until("no container", func() bool { l, err := r.pods.list(context.Background()); return err == nil && len(l) == 0 })
}

// What could not be put back is in the next backup too, until its files are removed.
func TestDockerWorkThatIsNotBackGoesAlong(t *testing.T) {
	r := newPodRig(t, accounts.Account{Name: "a1", WeekRoom: 10})
	id := r.open("ada", "run: git clone -q https://github.com/octocat/Hello-World.git r 2> /dev/null; cd r; git config user.name ada; git config user.email ada@example.com; echo one > one; git add one; git commit -qm one; echo two > two; git remote set-url origin https://127.0.0.1:1/none.git")
	r.answer(id, 1)
	sum := r.backup(id, "")
	for n := 2; n < 4; n++ {
		file, session := r.saved(id)
		if err := r.pods.End(context.Background(), id); err != nil {
			t.Fatal(err)
		}
		r.until("gone", func() bool { return r.chats.PodState(id).State == api.Lost })
		if err := r.chats.PodRestore(id, session, file, time.Now()); err != nil {
			t.Fatal(err)
		}
		r.send(id, "run: ls restore; grep -c 'could not be cloned' RESTORE.md; cat restore/*.diff | grep -c '^+two'")
		if text := r.answer(id, n); !strings.HasSuffix(text, "1.bundle\n1.diff\n1\n1") {
			t.Fatalf("resumed %d times: %q", n-1, text)
		}
		sum = r.backup(id, sum)
	}
	r.send(id, "run: rm -r restore RESTORE.md")
	r.answer(id, 4)
	r.backup(id, sum)
	file, _ := r.saved(id)
	if out, err := (target.Exec{}).Run(context.Background(), []string{"tar", "tzf", file}, nil); err != nil || strings.Contains(string(out), ".bundle") {
		t.Errorf("after they were removed: %s %v", out, err)
	}
}
