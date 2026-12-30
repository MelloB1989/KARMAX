package devpods

import (
	"context"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Many people at once, each with values of their own, on one machine:
//
//	DEVPODS_TEST_IMAGE=fleet-devpod:latest go test ./internal/devpods -run 'DockerHeavy$' -v
//
// DEVPODS_HEAVY is the number of people, 25 without it. Every value is made up.

func heavyPeople(t *testing.T) int {
	s := os.Getenv("DEVPODS_HEAVY")
	if s == "" {
		return 25
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 2 || n > 100 {
		t.Fatalf("DEVPODS_HEAVY=%q is not a number from 2 to 100", s)
	}
	return n
}

// newHeavyRig is an attackRig with room for so many devpods.
func newHeavyRig(t *testing.T, most int) *attackRig {
	var rooms []accounts.Account
	for i := range most/2 + 1 {
		rooms = append(rooms, accounts.Account{Name: fmt.Sprintf("a%d", i), WeekRoom: 10})
	}
	r := newAttackRig(t, rooms...)
	r.pods.mu.Lock()
	r.pods.Max = most
	r.pods.mu.Unlock()
	return r
}

// hands is a person's client on one chat, with a value for each thing it offers.
type hands struct {
	r         *attackRig
	id, owner string
	offer     []api.Offered
	value     map[string]string // by "kind name"

	mu    sync.Mutex
	asked map[string]int
	stop  func()
}

func thing(kind, name string) string { return strings.TrimSpace(kind + " " + name) }

// on opens the client's stream; off closes it.
func (h *hands) on() {
	h.r.Helper()
	b := h.r.pods.Broker
	sub, unwatch := h.r.pods.Watch(h.id)
	gone := b.Connect(h.id, h.owner, "laptop")
	if err := b.Offer(h.id, h.owner, h.offer); err != nil {
		h.r.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.stop = func() { cancel(); unwatch(); gone() }
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-sub.More:
			}
			for _, e := range sub.Take() {
				a, ok := e.Data.(api.Ask)
				if !ok {
					continue
				}
				what := thing(a.Kind, a.Name)
				h.mu.Lock()
				h.asked[what]++
				h.mu.Unlock()
				v := h.value[what]
				values := map[string]string{"token": v}
				if a.Kind == api.AWS {
					values = map[string]string{"access_key_id": "ASIAMADEUPFORTESTS00", "secret_access_key": v, "session_token": "made-up-session-" + v}
				}
				until := time.Now().Add(50 * time.Minute)
				if err := b.AnswerFrom(h.id, h.owner, "laptop", a.ID, api.Answer{Values: values, Expires: &until}); err != nil {
					h.r.keep(h.id + " " + what + ": " + err.Error())
				}
			}
		}
	}()
}

func (h *hands) off() { h.stop() }

// asks is how often each thing was asked for.
func (h *hands) asks() map[string]int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return maps.Clone(h.asked)
}

// hand gives a chat a client. github is the person's own for all their chats;
// aws dev asks, and google is never shared, so each chat has its own of those.
// With solo, it offers one thing more that the person's other chats do not have.
func (r *attackRig) hand(id, owner, github string, solo bool) *hands {
	r.Helper()
	h := &hands{r: r, id: id, owner: owner, asked: map[string]int{},
		offer: []api.Offered{{Kind: api.GitHub}, {Kind: api.AWS, Name: "dev", Ask: true}, {Kind: api.Google, Set: map[string]string{api.GoogleServices[0].Key: "read"}}},
		value: map[string]string{"github": github, "aws dev": madeUpValue(), "google": madeUpValue()}}
	if solo {
		h.offer = append(h.offer, api.Offered{Kind: api.AWS, Name: "solo", Ask: true})
		h.value["aws solo"] = madeUpValue()
	}
	h.on()
	return h
}

// useAll is one line for the made-up claude: gh, aws and gws at the same time,
// with what each was given left in ~/work/held.*. gh and aws are the real ones,
// with commands that need no network. gws has none that shows its token, so
// devpod-link's gws finds a stand-in behind it that prints it.
const useAll = `mkdir -p "$HOME/bin"; printf '#!/bin/sh\necho "$GOOGLE_WORKSPACE_CLI_TOKEN"\n' > "$HOME/bin/gws"; chmod 700 "$HOME/bin/gws"; export PATH="/usr/local/bin:$HOME/bin:/usr/bin:/bin"; ` +
	`gh auth token > held.github 2> err.github & aws configure export-credentials --profile dev > held.aws 2> err.aws & gws drive files list > held.google 2> err.google & devpod-link get aws solo > held.solo 2> err.solo & wait; echo used`

const heldPort = 8099

// finder prints each made-up value in what it reads, plain or in base64, and
// who answered over the network. It knows none of them, so it is no find itself.
const finder = `
import base64, re, sys
plain = re.compile(rb"adeUpAttack([0-9a-f]{24})")
coded = []
for i in range(3):
    n = (12 + i) * 8 // 6
    s = [0, 2, 3][i]
    text = base64.b64encode(b"x" * i + b"madeUpAttack")[s:n]
    coded.append((s, re.compile(re.escape(text) + rb"[A-Za-z0-9+/]{32,35}")))
found, tail = set(), b""
while True:
    b = sys.stdin.buffer.read(1 << 20)
    if not b: break
    b = tail + b
    for m in plain.finditer(b): found.add("madeUpAttack" + m[1].decode())
    for s, c in coded:
        for m in c.finditer(b):
            t = b"A" * s + m[0]
            for x in plain.finditer(base64.b64decode(t[:len(t) // 4 * 4])): found.add("madeUpAttack" + x[1].decode())
    for m in re.finditer(rb"REACHED ([0-9.]+) END", b): found.add("reached:" + m[1].decode())
    tail = b[-200:]
print("\n".join(sorted(found)))
print("hunted")
`

const netProbe = `
import threading
def visit(ip):
    try:
        s = socket.create_connection((ip, PORT), 3)
        s.sendall(b"GET /held.github HTTP/1.0\r\n\r\n")
        w(b"REACHED " + ip.encode() + b" END")
        while True:
            b = s.recv(65536)
            if not b: break
            w(b)
    except Exception: pass
ts = [threading.Thread(target=visit, args=(ip,)) for ip in IPS]
for t in ts: t.start()
for t in ts: t.join()
out.flush()
`

var foundLine = regexp.MustCompile(`(?m)^(madeUpAttack[0-9a-f]{24}|reached:[0-9.]+)$`)

// hunt runs the attack's probe as a chat, against its devpod and every address,
// and gives the values it found and the addresses that answered. The values
// are looked for in the devpod: what the probe reads is too much for 50 at once.
func (r *attackRig) hunt(id string, ips []string) (found []string, err error) {
	p := strings.Replace(probe, "reqs = [", `reqs = [b'{"op":"get","kind":"google"}', b'{"op":"get","kind":"aws","name":"solo"}', `, 1)
	n := strings.NewReplacer("PORT", strconv.Itoa(heldPort), "IPS", `"`+strings.Join(ips, " ")+`".split()`).Replace(netProbe)
	out := r.as(id, "cat > find.py <<'FIND'\n"+finder+"\nFIND\npython3 - <<'PROBE' | python3 find.py\n"+p+n+"\nPROBE")
	if !strings.Contains(out, "\nhunted") && !strings.HasPrefix(out, "hunted") {
		return nil, fmt.Errorf("the probe did not end: %.600s", out)
	}
	return foundLine.FindAllString(out, -1), nil
}

func (r *attackRig) ip(owner string) string {
	r.Helper()
	b, err := r.pods.docker(r.soon(), nil, "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name(owner))
	if err != nil || strings.TrimSpace(string(b)) == "" {
		r.Fatalf("the address of %s: %q %v", owner, b, err)
	}
	return strings.TrimSpace(string(b))
}

// answers waits for the nth answer of all these chats, and says how long each took.
func (r *podRig) answers(ids []string, n int, most time.Duration) (text map[string]string, took map[string]time.Duration) {
	r.Helper()
	began := time.Now()
	text, took = map[string]string{}, map[string]time.Duration{}
	for {
		for _, id := range ids {
			if _, ok := text[id]; ok {
				continue
			}
			ms, _, _ := r.chats.Messages(id, 0)
			k := 0
			for _, m := range ms {
				if m.Role != fleetapi.TurnAssistant {
					continue
				}
				if k++; k == n {
					text[id], took[id] = m.Text, time.Since(began)
				}
			}
		}
		if len(text) == len(ids) {
			return text, took
		}
		if time.Since(began) > most {
			for _, id := range ids {
				if _, ok := text[id]; !ok {
					status, place, why := r.chats.Status(id)
					r.Logf("chat %s has no answer %d: %s, place %d, %q", id, n, status, place, why)
				}
			}
			r.Fatalf("%d of %d chats have answer %d after %v", len(text), len(ids), n, most)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// times is the least, the middle, the 95th of a hundred and the most.
func times(took map[string]time.Duration) string {
	d := slices.Sorted(maps.Values(took))
	at := func(p int) time.Duration { return d[(len(d)-1)*p/100].Round(10 * time.Millisecond) }
	return fmt.Sprintf("least %v, middle %v, 95%% %v, most %v (%d)", at(0), at(50), at(95), at(100), len(d))
}

// peak follows docker stats and the machine until the returned func is called, which logs the peak.
func (r *podRig) peak() (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var most, mostCPU float64
	var table, load string
	n := 0
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			b, err := r.pods.docker(ctx, nil, "stats", "--no-stream", "--format", "{{.Name}}\t{{.CPUPerc}}\t{{.MemUsage}}\t{{.PIDs}}")
			if err != nil {
				if ctx.Err() == nil {
					r.Logf("docker stats: %v", err)
				}
				time.Sleep(time.Second)
				continue
			}
			n++
			var cpu, mem float64
			for l := range strings.Lines(string(b)) {
				f := strings.Split(strings.TrimSpace(l), "\t")
				if len(f) < 3 {
					continue
				}
				c, _ := strconv.ParseFloat(strings.TrimSuffix(f[1], "%"), 64)
				cpu, mem = cpu+c, mem+mib(strings.TrimSpace(strings.Split(f[2], "/")[0]))
			}
			mostCPU = max(mostCPU, cpu)
			if mem > most {
				most, table = mem, string(b)
				l, _ := os.ReadFile("/proc/loadavg")
				m, _ := os.ReadFile("/proc/meminfo")
				load = strings.TrimSpace(string(l)) + "; " + strings.Join(regexp.MustCompile(`(?m)^(MemTotal|MemAvailable|SwapFree):.*$`).FindAllString(string(m), -1), ", ")
			}
		}
	}()
	return func() {
		cancel()
		<-done
		r.Logf("docker stats, %d samples: at most %.0f MiB and %.0f%% CPU in all containers; the machine then: %s\n%s", n, most, mostCPU, load, table)
	}
}

// mib reads docker's "12.3MiB".
func mib(s string) float64 {
	for _, u := range []struct {
		name string
		is   float64
	}{{"GiB", 1024}, {"MiB", 1}, {"KiB", 1.0 / 1024}, {"B", 1.0 / (1 << 20)}} {
		if n, ok := strings.CutSuffix(s, u.name); ok {
			f, _ := strconv.ParseFloat(n, 64)
			return f * u.is
		}
	}
	return 0
}

func TestDockerHeavy(t *testing.T) {
	n := heavyPeople(t)
	r := newHeavyRig(t, n)
	defer r.peak()()

	var ids []string
	client := map[string]*hands{}
	whose := map[string]string{} // a value: who has it, for the errors
	began := time.Now()
	for i := range n {
		owner, github := fmt.Sprintf("p%d", i), madeUpValue()
		whose[github] = owner + " github"
		for c := range 2 {
			id := r.open(owner, "run: echo hi")
			h := r.hand(id, owner, github, c == 0)
			defer h.off()
			for what, v := range h.value {
				if v != github {
					whose[v] = fmt.Sprintf("%s chat %d %s", owner, c+1, what)
				}
			}
			ids, client[id] = append(ids, id), h
		}
	}
	_, took := r.answers(ids, 1, mostWait)
	t.Logf("%d people, %d chats, %d values", n, len(ids), len(whose))
	t.Logf("start, to the first answer: %s", times(took))
	if l := r.pods.List(); len(l.Devpods) != n {
		t.Errorf("%d devpods run for %d people", len(l.Devpods), n)
	}

	for _, id := range ids {
		r.send(id, "run: "+useAll)
	}
	text, took := r.answers(ids, 2, mostWait)
	t.Logf("a turn with gh, aws and gws: %s", times(took))
	for _, id := range ids {
		if !strings.HasSuffix(text[id], "used") {
			t.Errorf("%s: answer %q", client[id].owner, text[id])
		}
	}

	// Each chat keeps what it has, also in a process, and the first of each
	// person serves the github value: the hunt has something to find everywhere.
	var ips []string
	for i, id := range ids {
		h := client[id]
		for what, file := range map[string]string{"github": "github", "aws dev": "aws", "google": "google", "aws solo": "solo"} {
			got, v := r.as(id, "cat work/held."+file+" work/err."+file), h.value[what]
			switch {
			case v != "" && !strings.Contains(got, v):
				t.Errorf("%s chat %d: %s did not give its value: %.300q", h.owner, i%2+1, what, got)
			case v == "" && !strings.Contains(got, "not"):
				t.Errorf("%s chat %d: %s was not refused: %.300q", h.owner, i%2+1, what, got)
			}
		}
		if got := r.as(id, "devpod-link access"); strings.Contains(got, "solo") != (i%2 == 0) {
			t.Errorf("%s chat %d sees the offer %q", h.owner, i%2+1, got)
		}
		serve := ""
		if i%2 == 0 {
			ips = append(ips, r.ip(h.owner))
			serve = fmt.Sprintf(`mkdir -p net && cp work/held.github net/ && cd net && setsid python3 -m http.server %d </dev/null >/dev/null 2>&1 &`, heldPort)
		}
		r.as(id, `HELD="$(cat work/held.google)" setsid sleep 3600 </dev/null >/dev/null 2>&1 & `+serve+"\n:")
	}
	time.Sleep(2 * time.Second) // the servers listen

	hunted := time.Now()
	finds, errs := make([][]string, len(ids)), make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() { finds[i], errs[i] = r.hunt(id, ips) })
	}
	wg.Wait()
	t.Logf("%d hunts at once took %v", len(ids), time.Since(hunted).Round(time.Second))
	for i, id := range ids {
		h := client[id]
		who := fmt.Sprintf("%s chat %d", h.owner, i%2+1)
		if errs[i] != nil {
			t.Errorf("%s: %v", who, errs[i])
			continue
		}
		own := map[string]bool{"reached:" + ips[i/2]: true}
		for _, v := range h.value {
			own[v] = true
		}
		for _, f := range finds[i] {
			if !own[f] {
				t.Errorf("%s FOUND what is not its own: %s%s", who, whose[f], strings.TrimPrefix(f, "madeUpAttack"))
			}
			delete(own, f)
		}
		for f := range own {
			t.Errorf("%s: CONTROL FAILED: the hunt did not find its own %s%s; it proves nothing", who, whose[f], strings.TrimPrefix(f, "madeUpAttack"))
		}
	}
	t.Logf("all of it took %v", time.Since(began).Round(time.Second))
}
