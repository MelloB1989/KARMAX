package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

const adaPath = "Ada@example.com" // a login is found however it is spelled

const podGroups = `groups:
  developers:
    logins: [ada@example.com]
    allow: [{api: agents.chat, profiles: [dev], open: 5, day: 50, turns: 50}]
  readers:
    domain: example.org
    allow: [{api: agents.chat, profiles: [dev], sessions: all}]
profiles:
  dev: {devpod: true}
`

// podDocker is docker as the manager uses it: each turn is answered at once.
type podDocker struct {
	mu     sync.Mutex
	backup []byte
	given  []string // what was laid out from a backup
	wrote  string   // what a turn wrote, as stream-json
}

func (d *podDocker) Run(_ context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	all := strings.Join(argv, " ")
	switch {
	case strings.Contains(all, "network inspect -f"):
		return []byte("devpods0 false\n"), nil
	case strings.Contains(all, "what the turn said could not be masked"):
		return []byte("done 0\n" + `{"type":"result","subtype":"success","is_error":false,"result":"hi"}`), nil
	case strings.Contains(all, "Makes the chat's backup"):
		sum := sha256.Sum256(d.backup)
		return fmt.Appendf(nil, "%s %d\n", hex.EncodeToString(sum[:]), len(d.backup)), nil
	case strings.Contains(all, "Lays out a backup"):
		b, _ := io.ReadAll(stdin)
		d.given = append(d.given, string(b))
	}
	return nil, nil
}

func (d *podDocker) Stream(ctx context.Context, argv []string, _ io.Reader, out io.Writer) (target.Result, error) {
	if strings.Contains(strings.Join(argv, " "), "exec cat") {
		d.mu.Lock()
		defer d.mu.Unlock()
		_, err := out.Write(d.backup)
		return target.Result{}, err
	}
	if strings.Contains(strings.Join(argv, " "), `mask --stream-json < "$1.out"`) {
		d.mu.Lock()
		defer d.mu.Unlock()
		_, err := io.WriteString(out, d.wrote)
		return target.Result{}, err
	}
	<-ctx.Done()
	return target.Result{}, ctx.Err()
}

type podOps struct {
	chatOps
	pods *devpods.Manager
	db   *ledger.DB
	dir  string
}

func (o podOps) Devpods() *devpods.Manager                      { return o.pods }
func (o podOps) DevpodRecord(chat string) ([]api.Record, error) { return o.db.DevpodAccess(chat, 200) }
func (o podOps) DevpodSpool() (*os.File, error)                 { return os.CreateTemp(o.dir, "backup-*") }
func (o podOps) DevpodList() (api.List, error)                  { return o.pods.List(), nil }
func (o podOps) EndDevpod(ctx context.Context, owner, by string) error {
	if chats, err := o.pods.Destroy(ctx, owner); err != nil || len(chats) > 0 {
		return err
	}
	return daemon.ErrNoDevpod
}

func podBackup(chat, session string) []byte {
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	w := tar.NewWriter(z)
	b := fmt.Sprintf(`{"v":1,"chat":%q,"session":%q,"git":[],"left_out":[]}`, chat, session)
	_ = w.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o600, Size: int64(len(b))})
	_, _ = io.WriteString(w, b)
	w.Close()
	z.Close()
	return out.Bytes()
}

func newPodRig(t *testing.T) (*memberRig, *agentchat.Manager, podOps, *podDocker) {
	return newPodRigWith(t, podGroups, nil)
}

func newPodRigWith(t *testing.T, groups string, set func(*devpods.Manager)) (*memberRig, *agentchat.Manager, podOps, *podDocker) {
	m := newMemberRig(t, groups)
	db, err := ledger.Open(filepath.Join(t.TempDir(), "l.db"))
	if err != nil {
		t.Fatal(err)
	}
	man := &agentchat.Manager{DB: db, Config: m.g.Config, Log: t.Logf, Free: func(string) (string, bool) { return "", false },
		May: func(c agentchat.Chat) bool { return m.g.MayChat(c, func(string) bool { return true }) }}
	b := access.New(time.Now, func(chat string, r api.Record) { _ = db.AddDevpodAccess(chat, r) })
	d := &podDocker{backup: []byte("a backup")}
	pods := &devpods.Manager{Config: devpods.Config{Exec: []string{"docker"}, Image: "i", Max: 2, PerAccount: 2, CPU: 1, CPUShare: 1, MemGB: 1, Processes: 64},
		Docker: d, Awake: func(context.Context) bool { return true }, Rooms: func() []accounts.Account { return []accounts.Account{{Name: "a1", WeekRoom: 5}} },
		Login: func(string) string { return "login" }, Live: man.PodLive, Changed: man.PodChanged, Broker: b, Log: t.Logf}
	if set != nil { // before it runs
		set(pods)
	}
	b.Notify, b.Owner = pods.Notify, func(chat string) string { c, _ := man.Get(chat); return strings.ToLower(c.Owner) }
	man.Pods, man.Host = pods, func(string) agentchat.Host { return pods }
	if err := man.Load(); err != nil {
		t.Fatal(err)
	}
	ops := podOps{chatOps{m.f, man}, pods, db, t.TempDir()}
	m.api = Handler(WithAccess(ops, m.g), Tokens{Full: "full", Relay: "relay"}, nil)
	m.h = rigListener(m)
	ctx, stop := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { pods.Run(ctx) })
	wg.Go(func() { man.Run(ctx) })
	t.Cleanup(func() { stop(); wg.Wait(); db.Close() })
	return m, man, ops, d
}

func (m *memberRig) pod(id, state string) (s fleetapi.ChatSession) {
	m.t.Helper()
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		s = fleetapi.ChatSession{}
		_ = json.Unmarshal(m.do(adaIP, "GET", chats+"/"+id, "").Body.Bytes(), &s)
		if s.Devpod != nil && s.Devpod.State == state {
			return s
		}
		if time.Now().After(end) {
			m.t.Fatalf("devpod %+v, want %s", s, state)
		}
	}
}

// next is the next event of one of these names.
func (s *sse) podEvent(names ...string) sseEvent {
	s.t.Helper()
	for end := time.After(20 * time.Second); ; {
		select {
		case e, ok := <-s.got:
			if !ok {
				s.t.Fatalf("the stream ended before %v", names)
			}
			if slices.Contains(names, e.name) {
				return e
			}
		case <-end:
			s.t.Fatalf("no event %v", names)
		}
	}
}

func TestADevpodsAccessIsItsOwnersAlone(t *testing.T) {
	t.Parallel()
	m, _, ops, _ := newPodRig(t)
	id := m.chat(adaIP, `{"profile":"dev","text":"hello"}`).ID
	m.pod(id, api.Running)
	one := chats + "/" + id
	const offer = `{"access":[{"kind":"github"},{"kind":"aws","name":"prod","ask":true}]}`
	if rec := m.do(adaIP, "PUT", one+"/access", offer); rec.Code != 409 {
		t.Errorf("an offer without a stream: %d %s", rec.Code, rec.Body)
	}
	s := streamOf(t, m.h, adaIP, one+"/stream?access=1", "")
	if e := s.podEvent("backup"); !strings.Contains(e.data, `"sum":"`) {
		t.Errorf("backup %+v", e)
	}
	if rec := m.do(adaIP, "PUT", one+"/access", offer); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"client":true`) {
		t.Errorf("an offer: %d %s", rec.Code, rec.Body)
	}
	// Nobody else: bob sees every chat of the profile, op is an admin.
	for _, ip := range []string{bobIP, opIP, ramIP, sharedIP, outIP} {
		for _, ask := range []string{"PUT /access", "DELETE /access", "POST /access/x", "GET /backup", "PUT /backup"} {
			method, path, _ := strings.Cut(ask, " ")
			if rec := m.do(ip, method, one+path, offer); rec.Code != 403 && rec.Code != 404 {
				t.Errorf("%s %s: %d %s", ip, ask, rec.Code, rec.Body)
			}
		}
	}
	m.codes(opIP, map[string]int{"GET " + one + "/access": 200, "GET /v1/devpods": 200})
	m.codes(bobIP, map[string]int{"GET " + one + "/access": 404, "GET /v1/devpods": 403})
	m.codes(adaIP, map[string]int{"GET /v1/devpods": 403, "DELETE /v1/devpods/" + adaPath: 403})
	admin := streamOf(t, m.h, opIP, one+"/stream?access=1", "")

	type got struct {
		values map[string]string
		err    error
	}
	asked := make(chan got, 1)
	go func() {
		v, _, err := ops.pods.Broker.Ask(context.Background(), id, api.GitHub, "")
		asked <- got{v, err}
	}()
	var ask api.Ask
	if json.Unmarshal([]byte(s.podEvent("access").data), &ask); ask.Kind != api.GitHub || ask.ID == "" {
		t.Fatalf("asked %+v", ask)
	}
	const value = "made-up-token-0123456789"
	body := `{"values":{"token":"` + value + `"}}`
	if rec := m.do(opIP, "POST", one+"/access/"+ask.ID, body); rec.Code != 404 {
		t.Errorf("an admin's answer: %d", rec.Code)
	}
	if rec := m.do(adaIP, "POST", one+"/access/"+ask.ID, `{"values":{"token":"`+value); rec.Code != 400 || strings.Contains(rec.Body.String(), "made-up") {
		t.Errorf("a broken answer: %d %s", rec.Code, rec.Body)
	}
	if rec := m.do(adaIP, "POST", one+"/access/"+ask.ID, body); rec.Code != 200 {
		t.Errorf("the answer: %d %s", rec.Code, rec.Body)
	}
	if g := <-asked; g.err != nil || g.values["token"] != value {
		t.Errorf("the devpod got %+v", g)
	}
	if e := s.podEvent("access_over"); !strings.Contains(e.data, `"answered"`) {
		t.Errorf("over %+v", e)
	}
	if rec := m.do(adaIP, "POST", one+"/access/"+ask.ID, body); rec.Code != 409 {
		t.Errorf("a second answer: %d", rec.Code)
	}
	rec := m.do(opIP, "GET", one+"/access", "")
	if !strings.Contains(rec.Body.String(), `"how":"answered"`) || strings.Contains(rec.Body.String(), "made-up") {
		t.Errorf("the record: %s", rec.Body)
	}
	if n := strings.Count(rec.Body.String(), `"how":"answered"`); n != 1 {
		t.Errorf("its own entry is there %d times: %s", n, rec.Body)
	}
	// Another chat of ada's says what it may use of it; what only the first was given it does not.
	go func() {
		v, _, err := ops.pods.Broker.Ask(context.Background(), id, api.AWS, "prod")
		asked <- got{v, err}
	}()
	if json.Unmarshal([]byte(s.podEvent("access").data), &ask); ask.Name != "prod" {
		t.Fatalf("asked %+v", ask)
	}
	until := time.Now().Add(30 * time.Minute).UTC().Format(time.RFC3339)
	if rec := m.do(adaIP, "POST", one+"/access/"+ask.ID, `{"values":{"access_key_id":"made-up-id-0123456789","secret_access_key":"made-up-key-0123456789","session_token":"made-up-session-0123456789"},"expires":"`+until+`"}`); rec.Code != 200 {
		t.Fatalf("prod: %d %s", rec.Code, rec.Body)
	}
	if g := <-asked; g.err != nil {
		t.Fatal(g.err)
	}
	second := m.chat(adaIP, `{"profile":"dev","text":"hello"}`).ID
	m.pod(second, api.Running)
	streamOf(t, m.h, adaIP, chats+"/"+second+"/stream?access=1", "").podEvent("backup") // as a client does first
	rec = m.do(adaIP, "GET", chats+"/"+second+"/access", "")
	if b := rec.Body.String(); strings.Count(b, `"how":"answered"`) != 1 || !strings.Contains(b, `"kind":"github"`) || strings.Contains(b, "prod") || strings.Contains(b, "made-up") {
		t.Errorf("the record of another chat: %d %s", rec.Code, b)
	}
	for {
		select {
		case e := <-admin.got:
			if e.name == "access" || e.name == "access_over" || e.name == "backup" {
				t.Errorf("an admin's stream has %+v", e)
			}
			continue
		default:
		}
		break
	}
}

// A closed profile takes no new chats, of admins neither, and those that are there go on.
func TestAClosedProfileTakesNoNewChats(t *testing.T) {
	m, man, _, _ := newPodRig(t)
	mine := m.chat(adaIP, `{"profile":"dev","text":"hello"}`).ID
	m.pod(mine, api.Running)
	m.write(strings.Replace(podGroups, "{devpod: true}", "{devpod: true, closed: true}", 1))
	if !man.Config().Profiles["dev"].Closed {
		t.Fatal("the file was not taken")
	}
	for _, ip := range []string{adaIP, opIP} {
		if b := m.do(ip, "GET", "/v1/chat/profiles", "").Body.String(); strings.Contains(b, `"dev"`) {
			t.Errorf("%s is offered the profile: %s", ip, b)
		}
		if rec := m.do(ip, "POST", chats, `{"profile":"dev","text":"hello","new":true}`); rec.Code != 403 {
			t.Errorf("%s begins one: %d %s", ip, rec.Code, rec.Body)
		}
	}
	m.codes(adaIP, map[string]int{"GET " + chats + "/" + mine + "/messages": 200, "GET " + chats + "/" + mine + "/access": 200})
	if c, _ := man.Get(mine); !man.May(c) || !c.Ended.IsZero() {
		t.Errorf("the chat that was there: %+v", c)
	}
	if rec := m.do(adaIP, "POST", chats+"/"+mine+"/messages", `{"text":"go on"}`); rec.Code >= 300 {
		t.Errorf("it does not go on: %d %s", rec.Code, rec.Body)
	}
	m.write(podGroups)
	if b := m.do(adaIP, "GET", "/v1/chat/profiles", "").Body.String(); !strings.Contains(b, `"dev"`) {
		t.Errorf("it is not offered again: %s", b)
	}
}

// A profile's people are the only ones who list it, start with it or reach its chats, admins too.
func TestAProfileIsForItsPeopleAlone(t *testing.T) {
	m, man, _, _ := newPodRig(t)
	mine := m.chat(adaIP, `{"profile":"dev","text":"hello"}`).ID
	admins := m.chat(opIP, `{"profile":"dev","text":"hello"}`).ID
	m.pod(mine, api.Running)
	m.codes(opIP, map[string]int{"GET " + chats + "/" + mine + "/messages": 200, "GET " + chats + "/" + mine + "/access": 200})
	only := func(login string) {
		t.Helper()
		m.write(strings.Replace(podGroups, "{devpod: true}", "{devpod: true, people: ["+login+"]}", 1))
		if p := man.Config().Profiles["dev"]; len(p.People) != 1 || p.People[0] != login {
			t.Fatalf("the file was not taken: %+v", p)
		}
	}
	shut := func(ip, id string) {
		t.Helper()
		if b := m.do(ip, "GET", "/v1/chat/profiles", "").Body.String(); strings.Contains(b, `"dev"`) {
			t.Errorf("%s has the profile: %s", ip, b)
		}
		if b := m.do(ip, "GET", chats, "").Body.String(); strings.Contains(b, id) {
			t.Errorf("%s has the chat in the list: %s", ip, b)
		}
		if rec := m.do(ip, "POST", chats, `{"profile":"dev","text":"hello"}`); rec.Code != 403 {
			t.Errorf("%s starts one: %d %s", ip, rec.Code, rec.Body)
		}
		one := chats + "/" + id
		for _, ask := range []string{"GET " + one, "PATCH " + one, "DELETE " + one, "GET " + one + "/messages", "POST " + one + "/messages", "GET " + one + "/stream",
			"POST " + one + "/stop", "GET " + one + "/access", "PUT " + one + "/access", "DELETE " + one + "/access", "POST " + one + "/access/a0", "GET " + one + "/backup", "PUT " + one + "/backup",
			"POST " + one + "/answer", "POST " + one + "/settings", "POST " + one + "/read", "GET " + one + "/tools/t1", "DELETE " + one + "/messages/1", "POST " + one + "/messages/1/out"} {
			method, path, _ := strings.Cut(ask, " ")
			if rec := m.do(ip, method, path, `{"text":"x"}`); rec.Code != 404 && rec.Code != 405 {
				t.Errorf("%s %s: %d %s", ip, ask, rec.Code, rec.Body)
			}
		}
	}
	only("ada@example.com")
	shut(opIP, mine)
	shut(opIP, admins)
	shut(bobIP, mine) // whose group has sessions: all
	m.codes(adaIP, map[string]int{"GET " + chats + "/" + mine + "/messages": 200, "GET " + chats + "/" + mine + "/access": 200})
	if b := m.do(adaIP, "GET", "/v1/chat/profiles", "").Body.String(); !strings.Contains(b, `"dev"`) {
		t.Errorf("ada has not the profile: %s", b)
	}
	for id, may := range map[string]bool{mine: true, admins: false} { // no turn for one who is not named any more
		if c, _ := man.Get(id); man.May(c) != may {
			t.Errorf("a turn of %s: %v", c.Owner, !may)
		}
	}
	only("somebody@example.com")
	shut(adaIP, mine)
	// Without the profile, or without a file that can be read, nobody knows whom it named.
	for _, what := range []string{"the profile is gone", "the file cannot be read"} {
		if m.write("groups: {}\n"); what != "the profile is gone" {
			if err := errors.Join(os.Remove(m.file), os.Mkdir(m.file, 0o700)); err != nil {
				t.Fatal(err)
			}
		}
		if n := len(man.Config().Profiles); n != 0 {
			t.Fatalf("%s: %d profiles", what, n)
		}
		for _, ask := range []string{"", "/messages", "/stream", "/access", "/backup"} {
			if rec := m.do(opIP, "GET", chats+"/"+mine+ask, ""); rec.Code != 404 {
				t.Errorf("%s: an admin has %q of another's chat: %d %s", what, ask, rec.Code, rec.Body)
			}
		}
		if b := m.do(opIP, "GET", chats, "").Body.String(); strings.Contains(b, mine) || !strings.Contains(b, admins) {
			t.Errorf("%s: an admin's list: %s", what, b)
		}
		if rec := m.do(opIP, "GET", chats+"/"+admins, ""); rec.Code != 200 {
			t.Errorf("%s: an admin's own chat: %d %s", what, rec.Code, rec.Body)
		}
	}
}

func TestADevpodIsGoneAndComesBack(t *testing.T) {
	t.Parallel()
	m, man, ops, d := newPodRig(t)
	id := m.chat(adaIP, `{"profile":"dev","text":"hello"}`).ID
	one := chats + "/" + id
	var sum string
	for end := time.Now().Add(20 * time.Second); sum == ""; time.Sleep(20 * time.Millisecond) {
		if c, _ := man.Get(id); c.Pod != nil {
			sum = c.Pod.Backup
		}
		if time.Now().After(end) {
			t.Fatal("no backup")
		}
	}
	rec := m.do(adaIP, "GET", one+"/backup", "")
	if rec.Code != 200 || rec.Body.String() != "a backup" || rec.Header().Get("ETag") != `"`+sum+`"` {
		t.Errorf("the backup: %d %q %v", rec.Code, rec.Body, rec.Header())
	}
	c, _ := man.Get(id)
	good := podBackup(id, c.Session)
	if rec := m.do(adaIP, "PUT", one+"/backup", string(good)); rec.Code != 409 {
		t.Errorf("a backup while it runs: %d %s", rec.Code, rec.Body)
	}
	if rec := m.do(opIP, "DELETE", "/v1/devpods/"+adaPath, ""); rec.Code != 200 {
		t.Errorf("an admin ends it: %d %s", rec.Code, rec.Body)
	}
	if s := m.pod(id, api.Lost); s.Devpod.Backup != sum || s.Status == fleetapi.ChatEnded {
		t.Errorf("gone: %+v %+v", s, s.Devpod)
	}
	if rec := m.do(opIP, "DELETE", "/v1/devpods/"+adaPath, ""); rec.Code != 404 {
		t.Errorf("an admin ends it again: %d", rec.Code)
	}
	m.codes(adaIP, map[string]int{"GET " + one + "/backup": 409})
	for what, body := range map[string][]byte{"no archive": []byte("x"), "another chat's": podBackup("agent-other", c.Session), "no session": podBackup(id, "../x")} {
		if rec := m.do(adaIP, "PUT", one+"/backup", string(body)); rec.Code != 400 {
			t.Errorf("%s: %d %s", what, rec.Code, rec.Body)
		}
	}
	if left, _ := os.ReadDir(ops.dir); len(left) > 0 {
		t.Errorf("left with fleetd: %v", left)
	}
	if rec := m.do(adaIP, "PUT", one+"/backup", string(good)); rec.Code != 200 {
		t.Fatalf("the backup: %d %s", rec.Code, rec.Body)
	}
	m.pod(id, api.Running)
	d.mu.Lock()
	given := slices.Clone(d.given)
	d.mu.Unlock()
	if len(given) != 1 || given[0] != string(good) {
		t.Errorf("laid out %d", len(given))
	}
	if left, _ := os.ReadDir(ops.dir); len(left) > 0 {
		t.Errorf("left with fleetd: %v", left)
	}

	// Without a backup it goes on from its messages when its owner says so.
	m.do(opIP, "DELETE", "/v1/devpods/"+adaPath, "")
	m.pod(id, api.Lost)
	if rec := m.do(adaIP, "POST", one+"/messages", `{"text":"and now?","fresh":true}`); rec.Code != 200 {
		t.Errorf("fresh: %d %s", rec.Code, rec.Body)
	}
	m.pod(id, api.Running)
}

// The model's question comes to fleetd in what its turn wrote, and is answered by the chat's own route.
func TestAQuestionFromADevpod(t *testing.T) {
	t.Parallel()
	m, _, _, d := newPodRig(t)
	call := func(id, label string) string {
		return `{"type":"assistant","message":{"id":"m` + id + `","content":[{"type":"tool_use","id":"` + id + `","name":"mcp__fleet__ask","input":{"question":"Which one?","choices":[{"label":"` + label + `","suggested":true,"why":"it is smaller"},{"label":"Red"}]}}]}}` + "\n"
	}
	result := func(id, failed string) string {
		return `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"` + id + `","is_error":` + failed + `,"content":"x"}]}}` + "\n"
	}
	// The first was refused by the tool, the third is one too many.
	d.wrote = call("t1", "Green") + result("t1", "true") + call("t2", "Blue") + result("t2", "false") + call("t3", "Grey") + result("t3", "false")
	id := m.chat(adaIP, `{"profile":"dev","text":"hello"}`).ID
	one := chats + "/" + id
	s := streamOf(t, m.h, adaIP, one+"/stream", "")
	var q fleetapi.ChatQuestion
	if err := json.Unmarshal([]byte(s.podEvent("question").data), &q); err != nil || len(q.Questions) != 1 || len(q.Questions[0].Options) != 2 {
		t.Fatalf("asked %+v %v", q, err)
	}
	if o := q.Questions[0].Options[0]; o.Label != "Blue" || !o.Suggested || o.Why != "it is smaller" {
		t.Errorf("the first choice %+v", o)
	}
	d.mu.Lock()
	d.wrote = ""
	d.mu.Unlock()
	if rec := m.do(adaIP, "POST", one+"/answer", `{"question":"`+q.ID+`","choice":"Blue"}`); rec.Code != 200 {
		t.Fatalf("the answer: %d %s", rec.Code, rec.Body)
	}
	if e := s.podEvent("question"); !strings.Contains(e.data, `"answered":true`) || !strings.Contains(e.data, "Blue") {
		t.Errorf("over: %+v", e)
	}
	// What the tool let through and fleetd does not is said in the chat, without its text.
	d.mu.Lock()
	d.wrote = strings.ReplaceAll(call("t4", "RED")+result("t4", "false"), "Which one?", "Which secret word?")
	d.mu.Unlock()
	m.do(adaIP, "POST", one+"/messages", `{"text":"and now"}`)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		body := m.do(adaIP, "GET", one+"/messages", "").Body.String()
		if strings.Contains(body, "A question could not be shown: choice 2 has the label of another one") {
			break
		}
		if time.Now().After(end) {
			t.Fatalf("nothing is said of it: %s", body)
		}
	}
}
