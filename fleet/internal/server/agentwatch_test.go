package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentwatch"
	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

const watchGroups = `groups:
  watchers:
    logins: [ada@example.com]
    allow:
      - {api: agents.watch, agents: [agent-01, agent-07]}
      - {api: agents.steer, agents: [agent-01, agent-07]}
  developers:
    logins: [bob@example.org]
    allow: [{api: agents.watch, agents: [agent-01], detail: words}]
`

const heldSecret = "kept-by-fleetd-0001"

// boxFake is a slot's container: its transcripts, and who follows them.
type boxFake struct {
	mu            sync.Mutex
	files         map[string]string
	grew          chan struct{}
	followed, now int
	down          bool
}

func (b *boxFake) say(session string, lines ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.files[session] += strings.Join(lines, "\n") + "\n"
	close(b.grew)
	b.grew = make(chan struct{})
}

func (b *boxFake) set(down bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.down = down
	close(b.grew)
	b.grew = make(chan struct{})
}

func (b *boxFake) Follow(ctx context.Context, session string, from, back int64, w io.Writer) error {
	b.mu.Lock()
	b.followed++
	b.now++
	b.mu.Unlock()
	defer func() { b.mu.Lock(); b.now--; b.mu.Unlock() }()
	for at := int64(-1); ; {
		b.mu.Lock()
		f, ok, grew, down := b.files[session], false, b.grew, b.down
		_, ok = b.files[session]
		b.mu.Unlock()
		if down {
			return errors.New("the host is away")
		}
		if !ok {
			return os.ErrNotExist
		}
		if at < 0 {
			if at = from; at < 0 || at > int64(len(f)) {
				at = max(0, int64(len(f))-back)
			}
			fmt.Fprintf(w, "container-key-77\n\n%d %d\n", at, len(f))
		}
		for ; at < int64(len(f)); at = min(at+700, int64(len(f))) { // in pieces that cut lines and words
			if _, err := io.WriteString(w, f[at:min(at+700, int64(len(f)))]); err != nil {
				return err
			}
		}
		select {
		case <-grew:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (b *boxFake) Range(_ context.Context, session string, from int64, limit int) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	f := b.files[session][from:]
	return []byte(f[:min(limit, len(f))]), nil
}

// watchFake is a fleet with agent-01, agent-01:2 and agent-07.
type watchFake struct {
	*memberFake
	box *boxFake
	man *agentwatch.Manager

	mu    sync.Mutex
	rows  []daemon.Row
	tasks map[string]ledger.Task
	had   map[string][]string // a session's tasks
	chats []string
	told  []string
	err   error
	ask   *ledger.Question
	wrote map[string]string // what fleetd sent: the text with its line, by its sender and the text without spaces
	real  *daemon.Fleet     // takes what is written, when it is there

	projects map[string][]string // their tasks
}

func (f *watchFake) AgentWatch() *agentwatch.Manager { return f.man }
func (f *watchFake) ChatsOn(string) []string         { f.mu.Lock(); defer f.mu.Unlock(); return f.chats }
func (f *watchFake) Status(time.Time) []daemon.Row {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]daemon.Row{}, f.rows...)
}
func (f *watchFake) TaskAgent(id string) (*ledger.Task, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if t, ok := f.tasks[id]; ok {
		return &t, nil
	}
	return nil, daemon.ErrNoTask
}
func (f *watchFake) Tasks(bool, string, string, int) (out []ledger.Task, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.tasks {
		out = append(out, t)
	}
	return out, nil
}
func (f *watchFake) SessionTasks(_, session string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.had[session], nil
}
func (f *watchFake) WroteTo(_, from, words string, _ time.Time) (*who.Person, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if whole, ok := f.wrote[from+"\n"+words]; ok {
		return who.Read(whole)
	}
	return nil, words
}
func (f *watchFake) Followup(ctx context.Context, task, from, text string, now time.Time) error {
	if f.real != nil {
		return f.real.Followup(ctx, task, from, text, now)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		if errors.As(f.err, new(*daemon.Held)) {
			f.told = append(f.told, task+"|"+from+"|"+text)
		}
		return f.err
	}
	f.told = append(f.told, task+"|"+from+"|"+text)
	return nil
}
func (f *watchFake) ProjectList(bool) (out []fleetapi.ProjectSummary, err error) {
	for id := range f.projects {
		out = append(out, fleetapi.ProjectSummary{ID: id})
	}
	return out, nil
}
func (f *watchFake) ProjectTime(context.Context, string, time.Time) (*fleetapi.ProjectTime, error) {
	return &fleetapi.ProjectTime{}, nil
}
func (f *watchFake) ProjectDetail(id string) (*fleetapi.ProjectDetail, error) {
	d := &fleetapi.ProjectDetail{}
	for _, t := range f.projects[id] {
		d.Tasks = append(d.Tasks, fleetapi.PlanTask{ID: "p", Task: t, Title: "Title of " + id})
	}
	return d, nil
}
func (f *watchFake) OpenQuestion(task string) (*ledger.Question, error) {
	if f.real != nil {
		return f.real.OpenQuestion(task)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ask != nil && f.ask.Task == task {
		q := *f.ask
		return &q, nil
	}
	return nil, nil
}
func (f *watchFake) AnswerQuestion(ctx context.Context, task string, id int64, from, text string, now time.Time) error {
	if f.real != nil {
		return f.real.AnswerQuestion(ctx, task, id, from, text, now)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.ask == nil || f.ask.ID != id || f.ask.Task != task {
		return fmt.Errorf("%w: the question is already answered", daemon.ErrConflict)
	}
	f.ask = nil
	f.told = append(f.told, "answer|"+task+"|"+from+"|"+text)
	return nil
}
func (f *watchFake) at(slot, task, session, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.rows {
		if f.rows[i].Agent == slot {
			f.rows[i].Task, f.rows[i].Session, f.rows[i].State = task, session, state
		}
	}
}

func newWatchRig(t *testing.T) (*memberRig, *watchFake) {
	m := newMemberRig(t, watchGroups)
	box := &boxFake{files: map[string]string{}, grew: make(chan struct{})}
	day := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	f := &watchFake{memberFake: m.f, box: box, had: map[string][]string{}, tasks: map[string]ledger.Task{
		"20261227-one": {ID: "20261227-one", Agent: "agent-01:2", Assigner: "operator", Repo: "web", Assigned: day},
		"20261227-two": {ID: "20261227-two", Agent: "agent-01:2", Assigner: "cc-0a1b2c3d", Repo: "api", Assigned: day.Add(time.Minute)},
		"20261227-ada": {ID: "20261227-ada", Agent: "agent-01:2", Assigner: "ada@example.com", Repo: "web", Assigned: day},
	}, rows: []daemon.Row{{Agent: "agent-01", State: "standby", IdleS: 60}, {Agent: "agent-01:2", State: "working", Task: "20261227-one", Session: "s1"}, {Agent: "agent-07", State: "standby"}}}
	f.man = &agentwatch.Manager{Log: t.Logf, Linger: 50 * time.Millisecond, Source: func(slot string) (agentwatch.Source, string) { return box, "pc2" },
		Mask: func() (func(string) string, error) {
			return func(s string) string { return strings.ReplaceAll(s, heldSecret, "[secret:x]") }, nil
		}}
	m.api = Handler(WithAccess(f, m.g), Tokens{Full: "full", Relay: "relay"}, nil)
	m.h = rigListener(m)
	return m, f
}

func jl(v any) string { b, _ := json.Marshal(v); return string(b) }
func saysLine(id, role, text string) string {
	return jl(map[string]any{"type": role, "uuid": id, "timestamp": "2026-12-27T10:00:00Z", "message": map[string]any{"role": role, "model": "claude-opus-5-6", "content": text}})
}
func toolLine(id, tool string, in any) string {
	return jl(map[string]any{"type": "assistant", "uuid": id, "timestamp": "2026-12-27T10:00:01Z", "message": map[string]any{"role": "assistant",
		"content": []any{map[string]any{"type": "tool_use", "id": "tu-" + id, "name": tool, "input": in}}}})
}
func resultLine(id, of, out string) string {
	return jl(map[string]any{"type": "user", "uuid": id, "timestamp": "2026-12-27T10:00:02Z", "message": map[string]any{"role": "user",
		"content": []any{map[string]any{"type": "tool_result", "tool_use_id": "tu-" + of, "content": out}}}})
}
func briefLine(id, text string) string {
	return jl(map[string]any{"type": "user", "uuid": id, "isMeta": true, "timestamp": "2026-12-27T09:59:00Z",
		"origin":  map[string]any{"kind": "peer", "body": "[relayed from operator — reply with: fleetctl tell operator \"<text>\"]\n\n" + text},
		"message": map[string]any{"role": "user", "content": "<cross-session-message>" + text + "</cross-session-message>"}})
}

const (
	slot2   = "/v1/agents/agent-01%3A2/chat"
	madeKey = "Zx9Qw7Er5Ty3Ui1Op0"
)

func watchHeadOf(t *testing.T, m *memberRig, ip, path string) (v fleetapi.AgentChat) {
	t.Helper()
	rec := m.do(ip, "GET", path, "")
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
		t.Fatalf("%s %s: %d %s", ip, path, rec.Code, rec.Body)
	}
	return v
}

func readOf(t *testing.T, m *memberRig, ip, path string) (v fleetapi.ChatMessages, body string) {
	t.Helper()
	rec := m.do(ip, "GET", path, "")
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &v) != nil {
		t.Fatalf("%s %s: %d %s", ip, path, rec.Code, rec.Body)
	}
	return v, rec.Body.String()
}

func worked() []string {
	return []string{
		briefLine("b1", "Task 20261227-one from operator. Use DB_PASSWORD="+madeKey+" and "+heldSecret+" and container-key-77."),
		saysLine("a1", "assistant", "I look at it."),
		toolLine("a2", "Bash", map[string]string{"command": "psql postgres://app:" + madeKey + "@db.example.com/x", "description": "look"}),
		resultLine("u2", "a2", "PASSWORD="+madeKey+" "+heldSecret),
		toolLine("a3", "Write", map[string]string{"file_path": "/work/web/.env", "content": "ODD=" + madeKey}),
		resultLine("u3", "a3", "ok"),
		toolLine("a4", "Agent", map[string]string{"description": "find the page", "prompt": "the subagent's words"}),
		jl(map[string]any{"type": "assistant", "uuid": "x1", "isSidechain": true, "message": map[string]any{"role": "assistant", "content": "the subagent's words"}}),
		saysLine("a5", "assistant", "Done, "+strings.Repeat("long ", 300)+heldSecret),
	}
}

func TestAnAgentIsWatched(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	v := watchHeadOf(t, m, adaIP, slot2)
	if v.Agent != "agent-01:2" || v.State != "working" || v.Repo != "web" || v.Title == "" || v.Why != "" || v.Session == "" || fmt.Sprint(v.Can) != "[read write]" ||
		v.Settings == nil || v.Settings.Model == nil || v.Settings.May != nil {
		t.Errorf("shown: %+v", v)
	}
	if v := watchHeadOf(t, m, bobIP, "/v1/agents/agent-01:2/chat"); fmt.Sprint(v.Can) != "[read]" {
		t.Errorf("without steer: %+v", v)
	}
	l, body := readOf(t, m, adaIP, slot2+"/messages")
	var got []string
	for _, x := range l.Messages {
		got = append(got, x.Role+":"+x.Tool)
	}
	if fmt.Sprint(got) != "[user: assistant: tool:Bash tool:Write tool:Agent assistant:]" || l.Status != "working" || l.Cursor == "" || l.More {
		t.Fatalf("read %v %+v", got, l)
	}
	if !strings.HasPrefix(l.Messages[0].Text, "[from operator] Task 20261227-one") || !strings.Contains(l.Messages[4].Text, "find the page") {
		t.Errorf("%+v", l.Messages)
	}
	for _, bad := range []string{madeKey, heldSecret, "container-key-77", "subagent's words", "cross-session"} {
		if strings.Contains(body, bad) {
			t.Errorf("%q is shown: %s", bad, body)
		}
	}
	w, body := readOf(t, m, bobIP, slot2+"/messages")
	if len(w.Messages) != 6 || strings.Contains(body, "psql postgres") || !strings.Contains(body, "/work/web/.env") || !strings.Contains(body, "I look at it.") || strings.Contains(body, madeKey) {
		t.Errorf("words alone: %s", body)
	}
	if l, _ := readOf(t, m, adaIP, slot2+"/messages?after="+l.Cursor); len(l.Messages) != 0 || l.Cursor == "" {
		t.Errorf("behind the last: %+v", l)
	}
	f.box.say("s1", saysLine("a6", "assistant", "more"))
	if l, _ := readOf(t, m, adaIP, slot2+"/messages?wait=5&after="+l.Cursor); len(l.Messages) != 1 || l.Messages[0].Text != "more" {
		t.Errorf("what came after: %+v", l)
	}
	if rec := m.do(bobIP, "POST", slot2+"/messages", `{"text":"x","request":"req-00001","seen":"`+v.Session+`"}`); rec.Code != 403 {
		t.Errorf("bob steers: %d %s", rec.Code, rec.Body)
	}
}

func TestAFirstPageIsTheEnd(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	var ls []string
	for i := range 9000 {
		ls = append(ls, saysLine(fmt.Sprintf("n%05d", i), "assistant", fmt.Sprintf("word %05d %s", i, strings.Repeat("w", 400))))
	}
	f.box.say("s1", ls...)
	l, _ := readOf(t, m, adaIP, slot2+"/messages")
	if n := len(l.Messages); n != 200 || !strings.HasPrefix(l.Messages[n-1].Text, "word 08999") {
		t.Fatalf("%d messages", n)
	}
	// Far behind what is in memory, and still on the way.
	at := int64(len(strings.Join(ls[:1000], "\n")) + 1)
	l, _ = readOf(t, m, adaIP, fmt.Sprintf("%s/messages?after=s1.%d", slot2, at))
	if len(l.Messages) == 0 || !strings.HasPrefix(l.Messages[0].Text, "word 01000") || !l.More {
		t.Errorf("from far behind: %d %v", len(l.Messages), l.More)
	}
	n := 1000 + len(l.Messages)
	for l.More {
		l, _ = readOf(t, m, adaIP, slot2+"/messages?after="+l.Cursor)
		if len(l.Messages) > 0 && !strings.HasPrefix(l.Messages[0].Text, fmt.Sprintf("word %05d", n)) {
			t.Fatalf("%q comes after %d", l.Messages[0].Text[:12], n)
		}
		n += len(l.Messages)
	}
	if n != 9000 {
		t.Errorf("read to %d", n)
	}
}

func TestWhyNothingIsShown(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	nothing := func(ip, path, why, what string) {
		t.Helper()
		v := watchHeadOf(t, m, ip, path)
		l, body := readOf(t, m, ip, path+"/messages")
		if v.Why != why || l.Why != why || len(l.Messages) != 0 || strings.Contains(body, "look") || v.Settings != nil || fmt.Sprint(v.Can) != "[read]" && why != "offline" {
			t.Errorf("%s: %+v %s", what, v, body)
		}
		if why == "private" && (v.Title != "" || v.Repo != "" || v.Project != "" || !v.Since.IsZero() || v.Session != "") {
			t.Errorf("%s says what it is: %+v", what, v)
		}
	}
	nothing(adaIP, "/v1/agents/agent-01/chat", "idle", "no task")
	f.mu.Lock()
	f.chats = []string{"bob@example.org"}
	f.mu.Unlock()
	nothing(adaIP, "/v1/agents/agent-01/chat", "private", "a person's chat")
	f.at("agent-01:2", "20261227-ada", "s1", "working")
	nothing(bobIP, slot2, "private", "another's task")
	nothing(opIP, slot2, "private", "a member's task, for an admin")
	if v := watchHeadOf(t, m, adaIP, slot2); v.Why != "" || v.Title == "" {
		t.Errorf("one's own: %+v", v)
	}
	f.at("agent-01:2", "20261227-one", "s1", "working")
	f.mu.Lock()
	f.had["s1"] = []string{"20261227-ada", "20261227-one"}
	f.mu.Unlock()
	nothing(bobIP, slot2, "private", "a session that had another's task before")
	f.mu.Lock()
	f.had = map[string][]string{}
	f.mu.Unlock()
	for _, s := range []string{"down", "unreachable"} {
		f.at("agent-01:2", "20261227-one", "s1", s)
		nothing(adaIP, slot2, "offline", s)
	}
	if f.box.followed > 2 { // ada's own
		t.Errorf("%d readers for nothing to show", f.box.followed)
	}
}

func TestSlotsThatAreNone(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	for _, s := range []string{"agent-01:3", "agent-01:2;id", "..%2f..", "agent-01%00", "*", "agent-*", "$(id)", "agent-01:2/../agent-07", strings.Repeat("a", 5000), "-rf", "agent-01%0a", "%2e%2e"} {
		for _, end := range []string{"", "/messages", "/stream"} {
			p := s
			if !strings.Contains(p, "%") {
				p = url.PathEscape(s)
			}
			for ip, want := range map[string][]int{adaIP: {403, 404, 400, 301, 307}, bobIP: {403, 404, 400, 301, 307}, opIP: {404, 400, 301, 307}} {
				rec := m.do(ip, "GET", "/v1/agents/"+p+"/chat"+end, "")
				ok := false
				for _, c := range want {
					ok = ok || rec.Code == c
				}
				if !ok {
					t.Errorf("%s %.40q%s: %d %.200s", ip, s, end, rec.Code, rec.Body)
				}
			}
		}
	}
	m.codes(bobIP, map[string]int{"GET /v1/agents/agent-07/chat": 403, "GET /v1/agents/agent-07/chat/messages": 403, "GET /v1/agents/agent-07/chat/stream": 403})
	m.codes(eveIP, map[string]int{"GET " + slot2: 403, "GET " + slot2 + "/messages": 403, "GET " + slot2 + "/stream": 403, "POST " + slot2 + "/messages": 403})
	if rec := do(t, m.api, "GET", slot2, "full", ""); rec.Code != 403 {
		t.Errorf("a token watches: %d", rec.Code)
	}
	if f.box.followed != 0 {
		t.Error("a container was asked")
	}
}

func TestTwoWatchersOneReader(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	a, b := streamOf(t, m.h, adaIP, slot2+"/stream", ""), streamOf(t, m.h, bobIP, slot2+"/stream", "")
	last := named("message", "Done, long")
	one, _ := a.until("the last", last), b.until("the last", last)
	f.box.say("s1", toolLine("c1", "Read", map[string]string{"file_path": "/work/web/a.go"}))
	run := a.until("a tool", named("tool", "running"))
	b.until("a tool", named("tool", "running"))
	f.box.say("s1", resultLine("c2", "c1", "TOKEN="+madeKey))
	done := a.until("its end", named("tool", "done"))
	b.until("its end", named("tool", "done"))
	for _, e := range append(append(one, run...), done...) {
		if strings.Contains(e.data, madeKey) || strings.Contains(e.data, heldSecret) || strings.Contains(e.data, "container-key-77") {
			t.Errorf("shown: %+v", e)
		}
	}
	f.box.mu.Lock()
	n := f.box.followed
	f.box.mu.Unlock()
	if n != 1 || f.man.Open() != 1 {
		t.Errorf("%d readers for two", n)
	}
	a.cut()
	b.cut()
	for end := time.Now().Add(10 * time.Second); f.man.Open() > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the reader stays without watchers")
		}
	}
}

// One reads to some event, goes, and comes back with its id: nothing is missing and nothing comes twice.
func TestAWatcherComesBack(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	var ids []string
	keep := func(es []sseEvent) (last string) {
		for _, e := range es {
			if e.name == "message" || e.name == "tool" {
				ids = append(ids, e.id)
				last = e.id
			}
			if e.name == "session" {
				t.Errorf("a new session: %+v", e)
			}
		}
		return last
	}
	s := streamOf(t, m.h, adaIP, slot2+"/stream", "")
	at := keep(s.until("the first tool", named("tool", "running")))
	s.cut()
	s = streamOf(t, m.h, adaIP, slot2+"/stream", at)
	at = keep(s.until("the last", named("message", "Done, long")))
	s.cut()
	f.box.say("s1", saysLine("d1", "assistant", "while it was away"))
	s = streamOf(t, m.h, adaIP, slot2+"/stream", at)
	keep(s.until("the word", named("message", "while it was away")))
	s.cut()
	whole := streamOf(t, m.h, adaIP, slot2+"/stream", "")
	was := ids
	ids = nil
	keep(whole.until("the word", named("message", "while it was away")))
	whole.cut()
	if fmt.Sprint(was) != fmt.Sprint(ids) || len(ids) != 9 {
		t.Errorf("in parts\n%q\nat once\n%q", was, ids)
	}
}

func TestANewTaskWhileWatching(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	s := streamOf(t, m.h, adaIP, slot2+"/stream", "")
	all := s.until("the last", named("message", "Done, long"))
	at := all[len(all)-1].id
	f.at("agent-01:2", "", "s2", "standby")
	s.until("that it is idle", named("status", `"why":"idle"`))
	f.box.say("s2", saysLine("z1", "assistant", "the second task's words"))
	f.at("agent-01:2", "20261227-two", "s2", "working")
	got := s.until("the new one's word", named("message", "the second task"))
	i := 0
	for i < len(got) && got[i].name != "session" {
		if got[i].name == "message" {
			t.Errorf("a message before it is said: %+v", got[i])
		}
		i++
	}
	if i == len(got) || !strings.Contains(got[i].data, `"repo":"api"`) {
		t.Errorf("no word of a new session: %+v", got)
	}
	late := streamOf(t, m.h, adaIP, slot2+"/stream", at).until("the word", named("message", "the second task"))
	if late[0].name != "session" {
		t.Errorf("who comes back with the old one's cursor: %+v", late)
	}
	// Another's task takes the slot: not a word of it.
	f.box.say("s3", saysLine("y1", "assistant", secretWords))
	f.at("agent-01:2", "20261227-ada", "s3", "working")
	b := streamOf(t, m.h, bobIP, slot2+"/stream", "")
	for _, e := range b.until("that it is private", named("status", `"why":"private"`)) {
		if strings.Contains(e.data, secretWords) {
			t.Errorf("%+v", e)
		}
	}
}

func TestARightToWatchThatGoes(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	s := streamOf(t, m.h, adaIP, slot2+"/stream", "")
	s.until("the last", named("message", "Done, long"))
	m.write(strings.ReplaceAll(watchGroups, "ada@example.com", "someone@example.com"))
	m.mu.Lock()
	m.now = m.now.Add(time.Minute)
	m.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	s.ends(5 * time.Second)
	m.codes(adaIP, map[string]int{"GET " + slot2: 403, "GET " + slot2 + "/messages": 403, "POST " + slot2 + "/messages": 403})
}

func TestAHostThatGoesAway(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	s := streamOf(t, m.h, adaIP, slot2+"/stream", "")
	s.until("the last", named("message", "Done, long"))
	f.box.set(true)
	s.until("that it is away", named("status", `"why":"offline"`))
	f.box.say("s1", saysLine("e1", "assistant", "back again"))
	f.box.set(false)
	for _, e := range s.until("its next word", named("message", "back again")) {
		if e.name == "message" && !strings.Contains(e.data, "back again") || e.name == "session" {
			t.Errorf("again: %+v", e)
		}
	}
}

func TestSteering(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	seen := watchHeadOf(t, m, adaIP, slot2).Session
	post := func(ip, text, req, seen string) (int, string) {
		b, _ := json.Marshal(fleetapi.AgentSteer{Text: text, Request: req, Seen: seen})
		rec := m.do(ip, "POST", slot2+"/messages", string(b))
		return rec.Code, rec.Body.String()
	}
	told := func() []string { f.mu.Lock(); defer f.mu.Unlock(); return append([]string{}, f.told...) }
	if c, b := post(adaIP, "/clear", "req-00001", seen); c != 200 {
		t.Fatalf("%d %s", c, b)
	}
	if c, b := post(adaIP, "/clear", "req-00001", seen); c != 200 || len(told()) != 1 {
		t.Errorf("the same again: %d %s %q", c, b, told())
	}
	if got := told()[0]; !strings.HasPrefix(got, "20261227-one|ada@example.com|") || !strings.Contains(got, "ada@example.com") || !strings.Contains(got, "/clear") {
		t.Errorf("told %q", got)
	}
	for _, c := range []struct {
		ip, text, req, seen string
		code                int
	}{
		{adaIP, "other", "req-00001", seen, 409}, {adaIP, "x", "req-00002", "0011223344556677", 409}, {adaIP, "x", "req-00003", "", 400},
		{adaIP, "x", "", seen, 400}, {adaIP, " ", "req-00004", seen, 400}, {adaIP, "a\x1b[2Jb", "req-00005", seen, 400},
		{adaIP, strings.Repeat("x", 200<<10), "req-00006", seen, 413}, {bobIP, "x", "req-00007", seen, 403},
	} {
		if code, b := post(c.ip, c.text, c.req, c.seen); code != c.code && !(c.code == 413 && code == 400) {
			t.Errorf("%.20q %s %s: %d, want %d: %.200s", c.text, c.req, c.seen, code, c.code, b)
		}
	}
	f.mu.Lock()
	f.err = &daemon.Held{To: "agent-01:2", Cause: errors.New("its host pc2 does not answer")}
	f.mu.Unlock()
	if c, b := post(adaIP, "away", "req-00008", seen); c != http.StatusAccepted || strings.Contains(b, "pc2") {
		t.Errorf("away: %d %s", c, b)
	}
	f.mu.Lock()
	f.err = fmt.Errorf("%w: task is closed", daemon.ErrConflict)
	f.mu.Unlock()
	if c, _ := post(adaIP, "late", "req-00009", seen); c != 409 {
		t.Errorf("closed meanwhile: %d", c)
	}
	f.mu.Lock()
	f.err = nil
	f.mu.Unlock()
	if c, _ := post(adaIP, "late", "req-00009", seen); c != 200 {
		t.Errorf("one that was not sent, again: %d", c)
	}
	n := len(told())
	f.at("agent-01:2", "20261227-two", "s1", "working") // the next task, in the same session
	if c, _ := post(adaIP, "for the first", "req-00010", seen); c != 409 {
		t.Errorf("another task: %d", c)
	}
	f.at("agent-01:2", "", "s1", "standby")
	if c, _ := post(adaIP, "for none", "req-00011", seen); c != 409 {
		t.Errorf("no task: %d", c)
	}
	f.mu.Lock()
	f.tasks["20261227-bob"] = ledger.Task{ID: "20261227-bob", Assigner: "bob@example.org"}
	f.mu.Unlock()
	f.at("agent-01:2", "20261227-bob", "s1", "working")
	if c, _ := post(adaIP, "in another's", "req-00012", seen); c != 403 {
		t.Errorf("a private one: %d", c)
	}
	if len(told()) != n {
		t.Errorf("told more: %q", told()[n:])
	}
	// The right to write alone, and the right taken away.
	for _, g := range []string{strings.ReplaceAll(watchGroups, "agents.steer, agents: [agent-01, agent-07]", "agents.steer, agents: [agent-07]"),
		strings.Replace(watchGroups, "agents.watch, agents: [agent-01, agent-07]", "agents.watch, agents: [agent-07]", 1)} {
		f.at("agent-01:2", "20261227-one", "s1", "working")
		m.write(g)
		m.mu.Lock()
		m.now = m.now.Add(time.Minute)
		m.mu.Unlock()
		if c, b := post(adaIP, "x", "req-00020", seen); c != 403 {
			t.Errorf("without it: %d %s", c, b)
		}
	}
}

// GET /v1/board names every slot, and the list says where the desk has a session.
func TestTheBoardHasEverySlot(t *testing.T) {
	t.Parallel()
	m, _ := newWatchRig(t)
	m.write(watchGroups + "  board:\n    logins: [ada@example.com]\n    allow: [{api: fleet.board}]\n")
	m.mu.Lock()
	m.now = m.now.Add(time.Minute)
	m.mu.Unlock()
	var b fleetapi.Board
	if rec := m.do(adaIP, "GET", "/v1/board", ""); json.Unmarshal(rec.Body.Bytes(), &b) != nil || len(b.Agents) != 3 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if x := b.Agents[1]; x.Name != "agent-01:2" || x.State != "working" || x.Title == "" || b.Agents[0].Name != "agent-01" {
		t.Errorf("%+v", b.Agents)
	}
}

func TestASessionHasItsWorkspace(t *testing.T) {
	t.Parallel()
	c := newChatRig(t)
	c.f.spaces = []fleetapi.DeskWorkspace{{ID: "w1", Name: "Shop", Order: 0}, {ID: "w2", Name: "Hidden", Order: 1}}
	for i := range c.f.sessions {
		c.f.sessions[i].Workspace = "w1"
	}
	c.f.sessions[1].Workspace = "w2" // a shell: no chat
	a := agentChats{ops: &fake{}, last: &lastSaid{}}
	l := a.sessions(t.Context(), c.f, chatRights{}, c.f.sessions[0], c.f.sessions[2])
	if w := l[0].Workspace; w == nil || *w != (fleetapi.ChatWorkspace{ID: "w1", Name: "Shop"}) || l[1].Workspace != nil {
		t.Errorf("%+v and %+v", l[0].Workspace, l[1].Workspace)
	}
	if b, _ := json.Marshal(l); strings.Contains(string(b), "Hidden") || !strings.Contains(string(b), `"order":0`) {
		t.Errorf("%s", b)
	}
}

func TestAnAgentsQuestion(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	s := streamOf(t, m.h, bobIP, slot2+"/stream", "")
	s.until("the last", named("message", "Done, long"))
	f.mu.Lock()
	f.ask = &ledger.Question{ID: 41, Task: "20261227-one", Text: "Which of the two? PASSWORD=" + madeKey + " " + heldSecret}
	f.mu.Unlock()
	open := s.until("the question", named("question", `"id":"q41"`))
	v := watchHeadOf(t, m, adaIP, slot2)
	if q := v.Question; q == nil || q.ID != "q41" || len(q.Questions) != 1 || !strings.HasPrefix(q.Questions[0].Text, "Which of the two?") || q.Questions[0].Options == nil ||
		strings.Contains(open[len(open)-1].data+q.Questions[0].Text, madeKey) || strings.Contains(open[len(open)-1].data+q.Questions[0].Text, heldSecret) {
		t.Fatalf("asked %+v %+v", v.Question, open)
	}
	post := func(ip, body string) int { return m.do(ip, "POST", slot2+"/answer", body).Code }
	with := func(q, text, seen string) string {
		return jl(fleetapi.AgentAnswer{ChatAnswer: fleetapi.ChatAnswer{Question: q, Answers: []fleetapi.ChatAnswerPart{{Text: text}}}, Seen: seen})
	}
	for _, c := range []struct {
		ip, body string
		code     int
	}{
		{bobIP, with("q41", "x", v.Session), 403}, {eveIP, with("q41", "x", v.Session), 403}, {adaIP, with("q40", "x", v.Session), 409},
		{adaIP, with("q41", "x", "0011223344556677"), 409}, {adaIP, with("q41", "x", ""), 400}, {adaIP, with("41", "x", v.Session), 400}, {adaIP, with("q41", " ", v.Session), 400},
		{adaIP, `{"question":"q41","seen":"` + v.Session + `","answers":[{"choices":["a"]}]}`, 400}, {adaIP, `{"question":"q41","seen":"` + v.Session + `","answers":[]}`, 400},
		{adaIP, with("q41", "The second.", v.Session), 200}, {adaIP, with("q41", "The second.", v.Session), 409},
	} {
		if code := post(c.ip, c.body); code != c.code {
			t.Errorf("%s %s: %d, want %d", c.ip, c.body, code, c.code)
		}
	}
	f.mu.Lock()
	told := f.told
	f.mu.Unlock()
	if len(told) != 1 || !strings.HasPrefix(told[0], "answer|20261227-one|ada@example.com|") || !strings.Contains(told[0], "The second.") {
		t.Errorf("told %q", told)
	}
	s.until("its end", named("question", `"id":"q41","answered":true`))
}

// What a session did before, for a project that the entry does not name, is in its transcript too.
func TestAnEarlierProjectIsNotShown(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.box.say("s1", worked()...)
	f.projects = map[string][]string{"shop": {"20261227-one"}, "bank": {"20261227-two"}}
	m.write(strings.Replace(watchGroups, "detail: words}", "detail: words, projects: [shop]}", 1))
	m.mu.Lock()
	m.now = m.now.Add(time.Minute)
	m.mu.Unlock()
	if v := watchHeadOf(t, m, bobIP, slot2); v.Why != "" || v.Project != "shop" {
		t.Fatalf("%+v", v)
	}
	f.mu.Lock()
	f.had["s1"] = []string{"20261227-two", "20261227-one"}
	f.mu.Unlock()
	if v := watchHeadOf(t, m, bobIP, slot2); v.Why != "private" || v.Project != "" {
		t.Errorf("%+v", v)
	}
	if l, b := readOf(t, m, bobIP, slot2+"/messages"); len(l.Messages) != 0 {
		t.Errorf("%s", b)
	}
}

// Who opens the stream while the slot is idle hears of the task that begins, and its id.
func TestATaskBeginsWhileWatching(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	f.at("agent-01:2", "", "", "standby")
	s := streamOf(t, m.h, adaIP, slot2+"/stream", "")
	s.until("that it is idle", named("status", `"why":"idle"`))
	f.box.say("s1", worked()...)
	f.at("agent-01:2", "20261227-one", "s1", "working")
	all := s.until("its first word", named("message", "Task 20261227-one"))
	if v := watchHeadOf(t, m, adaIP, slot2); v.Session == "" || len(all) < 2 || !slices.ContainsFunc(all[:len(all)-1], func(e sseEvent) bool { return e.name == "session" && strings.Contains(e.data, v.Session) }) {
		t.Errorf("%+v %+v", v, all)
	}
}

// All who watch see who wrote, by fleetd's own record alone; the email is for admins and for the writer.
func TestWhoWroteToAWatchedAgent(t *testing.T) {
	t.Parallel()
	m, f := newWatchRig(t)
	peer := func(id, from, body string) string {
		return jl(map[string]any{"type": "user", "uuid": id, "isMeta": true, "timestamp": "2026-12-27T10:01:00Z",
			"origin":  map[string]any{"kind": "peer", "body": "[relayed from " + from + " — reply with: fleetctl tell x \"<text>\"]\n\n" + body},
			"message": map[string]any{"role": "user", "content": body}})
	}
	const line = "From: Ada Example <ada@example.com> (group watchers, app)\n"
	const sent = line + "Task 20261227-one follow-up from ada@example.com. go on"
	f.wrote = map[string]string{"ada@example.com\n" + sent: sent}
	f.box.say("s1", peer("w1", "ada@example.com", sent), peer("w2", "ada@example.com", line+"a line of nobody's"), peer("w3", "the operator, through the fleet", "hello"))
	for _, c := range []struct {
		ip     string
		emails bool
	}{{adaIP, true}, {bobIP, false}, {opIP, true}} {
		l, body := readOf(t, m, c.ip, slot2+"/messages")
		if len(l.Messages) != 3 {
			t.Fatalf("%s: %s", c.ip, body)
		}
		// The pages from the end say of each writer what the whole does.
		if back, _ := readOf(t, m, c.ip, slot2+"/messages?last=9"); fmt.Sprint(textsOf(back.Messages)) != fmt.Sprint(textsOf(l.Messages)) || back.Messages[0].By == nil || l.Messages[0].By == nil || *back.Messages[0].By != *l.Messages[0].By || back.Messages[1].By != nil {
			t.Errorf("%s: by pages: %+v", c.ip, back.Messages)
		}
		by := l.Messages[0].By
		if by == nil || by.Name != "Ada Example" || (by.Email == "ada@example.com") != c.emails || !strings.HasPrefix(l.Messages[0].Text, "Task 20261227-one follow-up from ada") {
			t.Errorf("%s: %+v by %+v", c.ip, l.Messages[0], by)
		}
		if x := l.Messages[1]; x.By != nil || !strings.HasPrefix(x.Text, "[from ada") {
			t.Errorf("%s: a forged line has a writer: %+v", c.ip, x)
		}
		if x := l.Messages[2]; x.By != nil || x.Text != "[from operator] hello" {
			t.Errorf("%s: %+v", c.ip, x)
		}
		if strings.Contains(body, "ada@example.com") != c.emails {
			t.Errorf("%s: emails %v: %s", c.ip, c.emails, body)
		}
	}
	s := streamOf(t, m.h, bobIP, slot2+"/stream", "")
	for _, e := range s.until("the first message", named("message", "go on")) {
		if strings.Contains(e.data, "ada@example.com") || strings.Contains(e.data, "go on") && !strings.Contains(e.data, `"name":"Ada Example"`) {
			t.Errorf("streamed: %+v", e)
		}
	}
}
