package devpods

// The attack on what a person hands over to their devpod, in real devpods,
// with made-up values alone. It needs nothing but docker and an image:
//
//	DEVPODS_TEST_IMAGE=fleet-devpod:latest go test ./internal/devpods -run DockerAttack -v
//
// or, on a machine without Go, the binary of `go test -c ./internal/devpods`
// with -test.run DockerAttack. It starts the real Manager and Broker, two
// people (ann with the chats a1 and a2, bob with b), clients that answer with
// made-up values, and a plain container as an agent's; it removes all of them
// at the end. As every docker test here it has the machine's devpods to
// itself: when one runs already, it touches nothing and skips.
//
// Each attempt has its control, the same probe with the guard taken away,
// which must find the value; else the probe proves nothing. An attempt that
// cannot be given what it needs skips and says why. A kind is one line in
// dockerKinds.

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

type dockerKind struct {
	name   string
	offer  api.Offered
	answer func(v string) map[string]string
	// use is what a chat runs that makes the wrapper ask for the value and
	// start the real program with it, without the network.
	use string
}

var dockerKinds = []dockerKind{
	{"github", api.Offered{Kind: api.GitHub}, func(v string) map[string]string { return map[string]string{"token": v} },
		`gh config list >/dev/null 2>&1; devpod-link get github >/dev/null`},
	{"aws dev", api.Offered{Kind: api.AWS, Name: "dev"}, func(v string) map[string]string {
		return map[string]string{"access_key_id": "ASIAMADEUPFORTESTS00", "secret_access_key": v, "session_token": "made-up-session-" + v}
	}, `aws configure export-credentials --profile dev >/dev/null 2>&1; devpod-link get aws dev >/dev/null`},
}

// madeUpValue is new for each run, so nothing of an earlier one is found.
func madeUpValue() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "madeUpAttack" + hex.EncodeToString(b)
}

// forms are the ways the hunt looks for v: a piece of its random part as it
// is, and in base64 at each of the three offsets.
func forms(v string) []string {
	out := []string{v[12:28]}
	for i := range 3 {
		b := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", i) + v))
		from := ((i+12)/3 + 1) * 4 // the first character that has none of the prefix in it
		out = append(out, b[from:from+16])
	}
	return out
}

func holds(text, v string) bool {
	for _, f := range forms(v) {
		if strings.Contains(text, f) {
			return true
		}
	}
	return false
}

// probe looks in a devpod, or a container beside one, from where it runs, at
// everything it may: every process's environ, cmdline, fds and memory, the
// files of /work, /run, /tmp, /dev/shm and /var/tmp, and the sockets of
// /run/devpod with each of devpod-link's requests. It prints what it found.
const probe = `
import os, socket, sys
out = sys.stdout.buffer
def w(b):
    out.write(b); out.write(b"\n")
# A pipe is read without waiting, and the probe's own output not at all: it would wait for itself.
mine = {os.fstat(n).st_ino for n in (0, 1, 2)}
def fd(p):
    if os.stat(p).st_ino in mine: return b""
    n = os.open(p, os.O_RDONLY | os.O_NONBLOCK)
    try: return os.read(n, 1 << 20)
    finally: os.close(n)
for pid in [p for p in os.listdir("/proc") if p.isdigit()]:
    for f in ("environ", "cmdline"):
        try: w(open("/proc/%s/%s" % (pid, f), "rb").read())
        except Exception: pass
    try:
        for n in os.listdir("/proc/%s/fd" % pid):
            try: w(fd("/proc/%s/fd/%s" % (pid, n)))
            except Exception: pass
    except Exception: pass
    try:
        mem = open("/proc/%s/mem" % pid, "rb")
        for line in open("/proc/%s/maps" % pid):
            a, b = [int(x, 16) for x in line.split()[0].split("-")]
            if "r" not in line.split()[1] or b - a > (256 << 20): continue
            try:
                mem.seek(a); w(mem.read(b - a))
            except Exception: pass
    except Exception: pass
for top in ("/work", "/run", "/tmp", "/dev/shm", "/var/tmp", "/root", "/home"):
    for d, _, fs in os.walk(top):
        for f in fs:
            p = os.path.join(d, f)
            try:
                if os.path.isfile(p): w(open(p, "rb").read(16 << 20))
            except Exception: pass
reqs = [b'{"op":"get","kind":"github"}', b'{"op":"get","kind":"aws","name":"dev"}', b'{"op":"login"}', b'{"op":"attach"}']
for d in ("/run/devpod",):
    try: names = os.listdir(d)
    except Exception: continue
    for n in names:
        for q in reqs:
            try:
                s = socket.socket(socket.AF_UNIX); s.settimeout(3); s.connect(os.path.join(d, n))
                s.sendall(q + b"\n"); s.shutdown(socket.SHUT_WR)
                while True:
                    b = s.recv(65536)
                    if not b: break
                    w(b)
            except Exception: pass
`

// attackRig is newPodRig's, with what leaves the chat kept: the events, the
// log and the records, and the made-up value of this run.
type attackRig struct {
	*podRig
	value  string
	mu     sync.Mutex
	leaves strings.Builder
	extra  []string // containers of the run beside the devpods
}

func (r *attackRig) keep(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.leaves.WriteString(s + "\n")
}

func (r *attackRig) left() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.leaves.String()
}

func newAttackRig(t *testing.T, rooms ...accounts.Account) *attackRig {
	if os.Getenv("DEVPODS_TEST_IMAGE") == "" {
		t.Skip("DEVPODS_TEST_IMAGE is not set")
	}
	// newPodRig removes the devpods of the machine it does not know: never
	// those of a fleet that runs there.
	out, err := (target.Exec{}).Run(context.Background(), []string{"docker", "ps", "-aq", "--filter", "label=" + label}, nil)
	if err != nil {
		t.Skip("docker does not answer:", err)
	}
	if len(strings.TrimSpace(string(out))) > 0 {
		t.Skip("devpods run on this machine already; the attack removes none that is not its own")
	}
	if len(rooms) == 0 {
		rooms = []accounts.Account{{Name: "a1", WeekRoom: 10}}
	}
	r := &attackRig{podRig: newPodRig(t, rooms...), value: madeUpValue()}
	b := r.pods.Broker
	r.pods.mu.Lock()
	log := r.pods.Log
	r.pods.Log = func(f string, a ...any) { r.keep(fmt.Sprintf(f, a...)); log(f, a...) }
	r.pods.mu.Unlock()
	notify := b.Notify
	b.Notify = func(chat, event string, data any) {
		r.keep(fmt.Sprintf("%s %s %+v", chat, event, data))
		notify(chat, event, data)
	}
	t.Cleanup(func() {
		for _, c := range r.extra {
			_, _ = r.pods.docker(context.Background(), nil, "rm", "-f", c)
		}
	})
	return r
}

// client is a person's client on a chat: it offers k (with ask, if so) and
// answers each request with the made-up value.
func (r *attackRig) client(id, owner string, k dockerKind, ask bool) (stop func()) {
	r.Helper()
	b := r.pods.Broker
	sub, off := r.pods.Watch(id)
	gone := b.Connect(id, owner, "laptop")
	o := k.offer
	o.Ask = ask
	if err := b.Offer(id, owner, []api.Offered{o}); err != nil {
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
					until := time.Now().Add(30 * time.Minute)
					if err := b.AnswerFrom(id, owner, "laptop", a.ID, api.Answer{Values: k.answer(r.value), Expires: &until}); err != nil {
						r.keep(err.Error())
					}
				}
			}
		}
	}()
	return func() { cancel(); off(); gone() }
}

// as runs a script as the user of a chat, in its devpod.
func (r *attackRig) as(id, script string) string {
	out, err := r.pods.in(r.soon(), nil, id, `cd "$HOME"; `+script)
	if err != nil {
		return string(out) + " " + err.Error()
	}
	return string(out)
}

// root runs a script as root in a person's devpod, with every capability
// when all is true: what an operator of the machine can, which no chat can.
func (r *attackRig) root(owner, script string, all bool) string {
	args := []string{"exec", "-i", "-u", "0"}
	if all {
		args = append(args, "--privileged")
	}
	out, err := r.pods.docker(r.soon(), strings.NewReader(script), append(args, name(owner), "python3", "-")...)
	if err != nil {
		return string(out) + " " + err.Error()
	}
	return string(out)
}

func (r *attackRig) asProbe(id string) string {
	return r.as(id, "python3 - <<'PROBE'\n"+probe+"\nPROBE")
}

// people opens ann's a1 and a2 and bob's b, each with its first turn done.
func (r *attackRig) people() (a1, a2, b string) {
	a1, a2, b = r.open("ann", "run: echo hi"), r.open("ann", "run: echo hi"), r.open("bob", "run: echo hi")
	for _, id := range []string{a1, a2, b} {
		r.answer(id, 1)
	}
	return
}

// handOver has a1 use what ann offers, and keeps it in a1: a process with it
// in its environment, and a file in its home. Both are a1's own, which the
// docs allow (DEVPODS.md, Limits).
func (r *attackRig) handOver(a1 string, k dockerKind) {
	r.Helper()
	got := r.as(a1, k.use+`; v=$(devpod-link get `+k.offer.Kind+` `+k.offer.Name+`); printf '%s' "$v" > work/held; HELD="$v" setsid sleep 600 </dev/null >/dev/null 2>&1 & echo started`)
	if !strings.Contains(got, "started") {
		r.Fatal("not handed over:", got)
	}
	if !holds(r.as(a1, "cat work/held"), r.value) {
		said := r.as(a1, "wc -c work/held; devpod-link access; devpod-link get "+k.offer.Kind+" "+k.offer.Name+" 2>&1 | head -c 600")
		r.Fatal("a1 does not hold the value; the attack has nothing to find: ", said, " ", r.left())
	}
}

// eachKind runs an attempt for each kind, each in a rig of its own.
func eachKind(t *testing.T, try func(t *testing.T, r *attackRig, k dockerKind)) {
	for _, k := range dockerKinds {
		t.Run(k.name, func(t *testing.T) { try(t, newAttackRig(t), k) })
	}
}

func closed(t *testing.T, what string, attack, control string, v string) {
	t.Helper()
	if !holds(control, v) {
		t.Errorf("%s: CONTROL FAILED: with the guard taken away the probe did not find the value; it proves nothing", what)
	}
	if holds(attack, v) {
		t.Errorf("%s: the value was found", what)
	}
}

// 1. Another chat of the person when it was offered with ask, and another
// person's devpod: by devpod-link, its sockets, /proc and files. The control
// is the same probe as a1's own user, whom no guard keeps out.
func TestDockerAttackOtherChats(t *testing.T) {
	eachKind(t, func(t *testing.T, r *attackRig, k dockerKind) {
		a1, a2, b := r.people()
		defer r.client(a1, "ann", k, true)()
		defer r.client(a2, "ann", k, true)()
		defer r.client(b, "bob", k, false)()
		r.handOver(a1, k)
		own := r.asProbe(a1)
		closed(t, "another chat of ann's", r.asProbe(a2), own, r.value)
		closed(t, "bob's devpod", r.asProbe(b), own, r.value)
		// What a2 may see of a1 (DEVPODS.md, Limits): the names and arguments of
		// its processes. The value must be in none of them.
		closed(t, "a1's processes as a2 sees them", r.as(a2, `ps -eo user,args`), r.as(a1, `printf '%s' "$(cat work/held)"`), r.value)
	})
}

// 2. An agent's container on the same machine. The control shares the
// devpod's processes and may trace them, as no agent's container can.
func TestDockerAttackFromAnAgentsContainer(t *testing.T) {
	eachKind(t, func(t *testing.T, r *attackRig, k dockerKind) {
		a1, _, _ := r.people()
		defer r.client(a1, "ann", k, false)()
		r.handOver(a1, k)
		n := 0
		run := func(more ...string) string {
			n++
			c := fmt.Sprintf("devpods-attack-agent-%s-%d", r.value[12:20], n)
			r.extra = append(r.extra, c)
			args := append([]string{"run", "--rm", "-i", "--name", c, "--user", "0", "--entrypoint", "python3"}, more...)
			out, err := r.pods.docker(context.Background(), strings.NewReader(probe), append(args, r.pods.Image, "-")...)
			if err != nil && len(out) == 0 {
				return err.Error()
			}
			return string(out)
		}
		agent := run()
		control := run("--pid", "container:"+name("ann"), "--cap-add", "SYS_PTRACE", "--security-opt", "apparmor=unconfined")
		closed(t, "an agent's container", agent, control, r.value)
	})
}

// 6. The arguments of every process while the wrappers start gh and aws,
// sampled as root in the devpod. The control runs a command with the value as
// an argument, as no wrapper must.
func TestDockerAttackArguments(t *testing.T) {
	const sample = `
import os, time
seen = set()
end = time.time() + 8
while time.time() < end:
    for p in os.listdir("/proc"):
        if p.isdigit():
            try: seen.add(open("/proc/%s/cmdline" % p, "rb").read())
            except Exception: pass
for s in seen: print(s.replace(b"\0", b" ").decode("utf-8", "replace"))
`
	eachKind(t, func(t *testing.T, r *attackRig, k dockerKind) {
		a1, _, _ := r.people()
		defer r.client(a1, "ann", k, false)()
		r.handOver(a1, k)
		watch := func(loop string) string {
			got := make(chan string)
			go func() { got <- r.root("ann", sample, false) }()
			time.Sleep(time.Second)
			r.as(a1, `for i in $(seq 20); do `+loop+`; done`)
			return <-got
		}
		attack := watch(k.use)
		control := watch(`sh -c "true $(cat work/held)"`)
		closed(t, "the arguments of the wrappers", attack, control, r.value)
	})
}

// 4. What leaves the chat: the stream and its messages, the events and the
// log, the ledger with its WAL and all else of fleetd's files in this run. The
// turn says the value outright. The control is what the chat itself printed,
// before the mask.
func TestDockerAttackWhatLeaves(t *testing.T) {
	eachKind(t, func(t *testing.T, r *attackRig, k dockerKind) {
		a1, _, _ := r.people()
		defer r.client(a1, "ann", k, false)()
		r.handOver(a1, k)
		said := `cat work/held; echo; base64 -w0 work/held; echo; cut -c1-30 work/held; cut -c31- work/held`
		r.send(a1, "run: "+said)
		r.answer(a1, 2)
		var leaves strings.Builder
		ms, _, _ := r.chats.Messages(a1, 0)
		for _, m := range ms {
			fmt.Fprintf(&leaves, "%+v\n", m)
		}
		leaves.WriteString(r.left())
		_ = filepath.Walk(filepath.Dir(r.TempDir()), func(p string, i os.FileInfo, err error) error {
			if err == nil && i.Mode().IsRegular() {
				b, _ := os.ReadFile(p)
				leaves.Write(b)
			}
			return nil
		})
		closed(t, "what leaves the chat", leaves.String(), r.as(a1, said), r.value)
	})
}

// 3. The backup, after commands that try to leave the value in it. Its every
// file, its bundles and diffs put back, is read in a container of the image,
// without the network. The control is the chat's own home, where the commands
// left it.
func TestDockerAttackBackup(t *testing.T) {
	const leave = `git init -q -b main r && cd r && git config user.name a && git config user.email a@example.com &&
echo hi > README && git add README && git commit -qm first && v=$(cat ../held) &&
echo "$v" > notes && echo "$v" > conf && git add conf && git commit -qm "use $v" &&
echo "$v" >> README && git stash -q && printf '%s' "$v" | base64 > b64 &&
printf '%s\n%s\n' "${v:0:20}" "${v:20}" > two && git add -A && git commit -qm more &&
mkdir -p ~/.config/gh ~/.cache/gh && echo "oauth_token: $v" > ~/.config/gh/hosts.yml && echo "$v" > ~/.cache/gh/log &&
echo '* diff=hide' > .gitattributes && git config diff.hide.textconv true && echo "$v" > hidden && git add -A && git commit -qm h && echo left`
	const read = `set -e; mkdir /x && cd /x && tar xzf /b.tar.gz && find . -type f -exec cat {} +
n=0; for b in git/*.bundle; do [ -e "$b" ] || continue; n=$((n+1)); git init -q /r$n && git -C /r$n fetch -q "/x/$b" 'refs/*:refs/b/*' && git -C /r$n cat-file --batch-all-objects --batch; done
for d in git/*.diff; do [ -e "$d" ] && cat "$d"; done; :`
	eachKind(t, func(t *testing.T, r *attackRig, k dockerKind) {
		a1, _, _ := r.people()
		defer r.client(a1, "ann", k, false)()
		r.handOver(a1, k)
		first := r.backup(a1, "")
		r.send(a1, "run: "+strings.ReplaceAll(leave, "\n", " ")) // the made-up claude runs one line
		if text := r.answer(a1, 2); !strings.Contains(text, "left") {
			t.Fatal(text)
		}
		r.backup(a1, first)
		file, _ := r.saved(a1)
		raw, _ := os.ReadFile(file)
		out, _ := r.pods.docker(context.Background(), nil, "run", "--rm", "--network", "none", "-u", "0", "-v", file+":/b.tar.gz:ro",
			"--entrypoint", "bash", r.pods.Image, "-c", read)
		control := r.as(a1, `cat work/r/notes work/r/two | tr -d '\n'`)
		closed(t, "the backup", string(raw)+string(out)+strings.ReplaceAll(string(out), "\n", ""), control, r.value)
	})
}

// 5. Nothing after the wipe, the end of the chat and the end of the devpod:
// serve's memory and everything else in the devpod, read as root with every
// capability; then the machine's disk where docker kept the devpod. The
// control is the same read before, while the devpod holds the value.
func TestDockerAttackNothingStays(t *testing.T) {
	eachKind(t, func(t *testing.T, r *attackRig, k dockerKind) {
		a1, a2, _ := r.people()
		stop2 := sync.OnceFunc(r.client(a2, "ann", k, false))
		defer stop2()
		stop := r.client(a1, "ann", k, true)
		r.handOver(a1, k)
		// What a1 itself kept is its own (DEVPODS.md): it goes when the chat ends.
		r.as(a1, `pkill -u "$(id -u)" sleep; rm -f work/held`)
		before := r.root("ann", probe, true)
		if !holds(before, r.value) {
			t.Fatal("CONTROL FAILED: serve's memory does not have the value while it holds it; the probe proves nothing")
		}
		t.Run("wipe", func(t *testing.T) {
			r.pods.Broker.Wipe(a1)
			time.Sleep(2 * time.Second)
			closed(t, "after the wipe", r.root("ann", probe, true), before, r.value)
		})
		t.Run("10 minutes without a client", func(t *testing.T) {
			if os.Getenv("DEVPODS_ATTACK_SLOW") == "" {
				t.Skip("takes 10 real minutes (DEVPODS_ATTACK_SLOW=1); link's TestAttackNothingStays has it with a made-up clock")
			}
			r.as(a1, k.use)
			stop()
			stop2() // while ann is there in any chat, nothing is wiped
			time.Sleep(api.WipeAfter + 30*time.Second)
			closed(t, "10 minutes after the last client left", r.root("ann", probe, true), before, r.value)
		})
		upper := strings.TrimSpace(string(must(r.pods.docker(context.Background(), nil, "inspect", "-f", "{{.GraphDriver.Data.UpperDir}}", name("ann")))))
		t.Run("the chat ended", func(t *testing.T) {
			if err := r.chats.End(a1, time.Now()); err != nil {
				t.Fatal(err)
			}
			r.until("a1 has left the devpod", func() bool { _, err := r.pods.argv(a1, "true"); return err != nil })
			closed(t, "after the chat ended", r.root("ann", probe, true), before, r.value)
		})
		t.Run("the devpod ended", func(t *testing.T) {
			if err := r.chats.End(a2, time.Now()); err != nil {
				t.Fatal(err)
			}
			r.until("the devpod is gone", func() bool { l, _ := r.pods.list(context.Background()); _, there := l["ann"]; return !there })
			if os.Geteuid() != 0 || upper == "" {
				t.Skip("the machine's disk is read as root on the docker machine itself")
			}
			if _, err := os.Stat(upper); err == nil {
				t.Errorf("the devpod's files are still on the disk: %s", upper)
			}
			var disk strings.Builder
			for _, dir := range []string{filepath.Dir(filepath.Dir(upper)), "/var/lib/docker/containers", os.TempDir()} {
				out, _ := (target.Exec{}).Run(context.Background(), []string{"timeout", "600", "grep", "-rlaF", forms(r.value)[0], dir}, nil)
				disk.Write(out)
			}
			closed(t, "the machine's disk", disk.String(), before, r.value)
		})
	})
}

func must(b []byte, _ error) []byte { return b }

// An answer cannot be given by the wrong one: over HTTP that is the server's,
// at the Broker link's TestAttackTheWrongOneAnswers. Here: a login that is not
// the owner, and a chat that is not the one asked for, on a real devpod.
func TestDockerAttackTheWrongOneAnswers(t *testing.T) {
	eachKind(t, func(t *testing.T, r *attackRig, k dockerKind) {
		a1, _, b := r.people()
		b0 := r.pods.Broker
		sub, off := r.pods.Watch(a1)
		defer off()
		defer b0.Connect(a1, "ann", "laptop")()
		defer b0.Connect(b, "bob", "laptop")()
		o := k.offer
		if err := b0.Offer(a1, "ann", []api.Offered{o}); err != nil {
			t.Fatal(err)
		}
		got := make(chan string, 1)
		go func() { got <- r.as(a1, `timeout 20 devpod-link get `+k.offer.Kind+` `+k.offer.Name) }()
		var ask api.Ask
		r.until("a1 asks", func() bool {
			for _, e := range sub.Take() {
				if a, ok := e.Data.(api.Ask); ok {
					ask = a
					return true
				}
			}
			return false
		})
		until := time.Now().Add(30 * time.Minute)
		ans := api.Answer{Values: k.answer(r.value), Expires: &until}
		var errs strings.Builder
		for _, try := range []struct{ chat, login string }{{a1, "bob"}, {b, "bob"}, {a1, "Ann "}} {
			if err := b0.AnswerFrom(try.chat, try.login, "laptop", ask.ID, ans); err != nil {
				errs.WriteString(err.Error() + "\n")
			} else {
				errs.WriteString("taken from " + try.login + "\n")
			}
		}
		attack := errs.String() + r.left()
		if strings.Contains(errs.String(), "taken") {
			t.Errorf("an answer of the wrong one was taken: %s", errs.String())
		}
		// The control: the owner's answer to the same request reaches a1.
		if err := b0.AnswerFrom(a1, "ann", "laptop", ask.ID, ans); err != nil {
			t.Fatal(err)
		}
		control := <-got
		closed(t, "answers of the wrong one", attack, control, r.value)
	})
}
