package fleetctl

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// project show prints the summary, each milestone's tasks with what they wait on, open blocks and loops.
func TestProjectShowPrintsTasksBlocksAndLoops(t *testing.T) {
	at := time.Now().Add(-time.Hour).Truncate(time.Minute)
	d := fleetapi.ProjectDetail{
		Summary: fleetapi.ProjectSummary{ID: "shop", Repo: "shop", Base: "main", Lead: "lead-shop", LeadState: "idle", State: "active",
			Source: "git@example.com:org/shop.git (sync.source)", Fetched: at, PlanCommit: "0123456789abcdef", Counts: map[string]int{"merged": 1, "blocked": 1, "working": 1}, Blocked: 1,
			Milestones: []fleetapi.MilestoneSummary{{ID: "m1", Title: "Cart", State: "active", Done: 1, Total: 3}}},
		Tasks: []fleetapi.PlanTask{
			{ID: "cart", Milestone: "m1", State: "merged"},
			{ID: "checkout", Milestone: "m1", State: "blocked", Agent: "agent-05", Task: "20261221-shop-checkout-ab12", WaitsOn: []string{"tax"}, Messages: 2, Note: "blocked on tax: rates API"},
			{ID: "tax", Milestone: "m1", State: "working", Agent: "agent-03", WaitsOn: []string{"checkout"}},
		},
		Links: []fleetapi.TaskLink{{ID: 1, Src: "checkout", Dst: "tax", Kind: "blocked_on", Reason: "rates API", By: "agent-05", At: at}},
		Loops: [][]string{{"checkout", "tax"}},
	}
	f := &fakeFleetd{reply: map[string]string{"/v1/projects/shop": mustJSON(t, d)}}
	out, err := fleetctl(t, f, "project", "show", "shop")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"shop  active  repo shop  base main  plan 0123456789  lead lead-shop (idle)",
		"source git@example.com:org/shop.git (sync.source), last fetched " + at.Format("15:04"),
		"1/3 merged, 1 blocked, 0 parked",
		"m1  Cart  active  1/3 merged",
		"checkout  blocked  agent-05  20261221-shop-checkout-ab12  tax",
		"checkout waits on tax since " + at.Format("15:04") + " (agent-05): rates API",
		"loop: checkout -> tax -> checkout",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

// threads prints each message with both ends' tasks, its kind, thread and where it got to.
func TestThreadsPrintsEachMessageWithItsMetadata(t *testing.T) {
	at := time.Now().Add(-time.Hour).Truncate(time.Minute)
	ms := []fleetapi.ThreadMessage{
		{ID: 7, Project: "shop", From: "agent-05", To: "agent-03", FromTask: "t-co", ToTask: "t-tax", Kind: "question", Text: "rates?", Thread: 7, Sent: at, Delivered: at, Read: at.Add(time.Minute)},
		{ID: 8, Project: "shop", From: "agent-03", To: "agent-05", FromTask: "t-tax", ToTask: "t-co", Kind: "answer", Text: "tomorrow", Thread: 7, ReplyTo: 7, Sent: at, Delivered: at},
		{ID: 9, Project: "shop", From: "agent-03", To: "receipts", Kind: "fyi", Text: "v2 table", Thread: 9, Sent: at, Held: true},
	}
	f := &fakeFleetd{reply: map[string]string{"/v1/threads": mustJSON(t, ms)}}
	out, err := fleetctl(t, f, "threads", "--project", "shop", "--kind", "question")
	if err != nil {
		t.Fatal(err)
	}
	hm, read := at.Format("15:04"), at.Add(time.Minute).Format("15:04")
	want := "#7 " + hm + " agent-05 (t-co) -> agent-03 (t-tax) question (read " + read + "): rates?\n" +
		"#8 " + hm + " agent-03 (t-tax) -> agent-05 (t-co) answer [thread #7, re #7] (delivered): tomorrow\n" +
		"#9 " + hm + " agent-03 -> receipts fyi (held): v2 table\n"
	if out != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
	if got := f.reqs[0]; !strings.Contains(got, "GET /v1/threads?") || !strings.Contains(got, "project=shop") || !strings.Contains(got, "kind=question") {
		t.Fatalf("request: %s", got)
	}
}

// tell --reply-to and the kinds only threads carry go to /v1/threads; a report still goes to /v1/tell.
func TestTellRepliesGoThroughThreads(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{"/v1/threads": `{"ok":true,"id":12}`}}
	out, err := fleetctl(t, f, "tell", "agent-05", "--reply-to", "7", "--kind", "answer", "tomorrow")
	if err != nil || out != "ok #12\n" {
		t.Fatalf("%q %v", out, err)
	}
	if got := f.reqs[0]; got != `POST /v1/threads {"from":"operator","to":"agent-05","kind":"answer","text":"tomorrow","reply_to":7}` {
		t.Fatalf("request: %s", got)
	}
	if _, err := fleetctl(t, f, "tell", "karmax", "DONE"); err != nil || !strings.HasPrefix(f.reqs[1], "POST /v1/tell ") {
		t.Fatalf("a report: %v %v", f.reqs, err)
	}
	if _, err := fleetctl(t, f, "tell", "karmax", "--kind", "gossip", "x"); err == nil || len(f.reqs) != 2 {
		t.Fatalf("a bad kind went out: %v %v", f.reqs, err)
	}
}

// project add, block and park send what fleetd needs.
func TestProjectAddBlockAndParkSendTheirRequests(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{
		"/v1/projects": mustJSON(t, fleetapi.ProjectSummary{ID: "shop", Repo: "shop", Base: "main", Lead: "lead-shop", Counts: map[string]int{"ready": 2}}),
		"/v1/block":    mustJSON(t, fleetapi.TaskLink{ID: 3, Src: "checkout", Dst: "tax", Kind: "blocked_on"}),
	}}
	out, err := fleetctl(t, f, "project", "add", "shop", "--repo", "shop", "--base", "main")
	if err != nil || out != "added shop: repo shop, base main, lead lead-shop, 2 plan tasks\n" {
		t.Fatalf("%q %v", out, err)
	}
	if f.reqs[0] != `POST /v1/projects {"id":"shop","repo":"shop","base":"main"}` {
		t.Fatalf("add: %s", f.reqs[0])
	}
	handoff := t.TempDir() + "/handoff.md"
	if err := writeAtomic(handoff[:strings.LastIndex(handoff, "/")], "handoff.md", []byte("client half done")); err != nil {
		t.Fatal(err)
	}
	out, err = fleetctl(t, f, "block", "--on", "tax", "rates", "API", "--park", "--handoff", handoff)
	if err != nil || !strings.HasPrefix(out, "blocked: checkout waits on tax (link 3)\nparked:") {
		t.Fatalf("%q %v", out, err)
	}
	if f.reqs[1] != `POST /v1/block {"from":"operator","on":"tax","reason":"rates API","park":true,"handoff":"client half done"}` {
		t.Fatalf("block: %s", f.reqs[1])
	}
	if _, err := fleetctl(t, f, "park", "where", "I", "got", "to"); err != nil || f.reqs[2] != `POST /v1/park {"from":"operator","handoff":"where I got to"}` {
		t.Fatalf("park: %v %v", f.reqs, err)
	}
	if _, err := fleetctl(t, f, "park"); err == nil {
		t.Fatal("a park with no handoff went out")
	}
}

// project task names the task that does a plan task's work.
func TestProjectTaskPostsWhatDoesItsWork(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{
		"/v1/projects/shop/task": mustJSON(t, fleetapi.PlanTask{ID: "cart", State: "review", Task: "T9", Agent: "agent-05"}),
	}}
	out, err := fleetctl(t, f, "project", "task", "shop", "cart", "--by", "T9")
	if err != nil || out != "cart: review, task T9 on agent-05\n" {
		t.Fatalf("%q %v", out, err)
	}
	if f.reqs[0] != `POST /v1/projects/shop/task {"task":"cart","by":"T9","from":"operator"}` {
		t.Fatalf("request: %s", f.reqs[0])
	}
	if _, err := fleetctl(t, f, "project", "task", "shop", "cart"); err == nil {
		t.Fatal("it went out without --by")
	}
}

// project dispatch posts the plan task and prints where it went.
func TestProjectDispatchPostsThePlanTask(t *testing.T) {
	f := &fakeFleetd{reply: map[string]string{
		"/v1/projects/shop/dispatch": mustJSON(t, fleetapi.PlanTask{ID: "cart", State: "working", Task: "T1", Agent: "agent-03"}),
	}}
	out, err := fleetctl(t, f, "project", "dispatch", "shop", "cart")
	if err != nil || out != "cart: working, task T1 on agent-03\n" {
		t.Fatalf("%q %v", out, err)
	}
	if f.reqs[0] != `POST /v1/projects/shop/dispatch {"task":"cart"}` {
		t.Fatalf("request: %s", f.reqs[0])
	}
	if _, err := fleetctl(t, f, "project", "dispatch", "shop"); err == nil {
		t.Fatal("a dispatch with no plan task went out")
	}
}

// An agent's tell to a name fleetd knows no agent by goes to the plan task of that name, through threads.
func TestTellFallsBackToAPlanTaskName(t *testing.T) {
	var reqs []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		reqs = append(reqs, r.URL.Path+" "+strings.TrimSpace(string(b)))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/tell" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"no agent named \"checkout\""}`)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true,"id":9}`)
	}))
	defer srv.Close()
	for k, v := range map[string]string{"FLEETD_URL": srv.URL, "FLEET_TOKEN": "tok", "FLEET_NAME": "", "FLEET_SESSION": "", "FLEET_AGENT": "agent-03",
		"FLEET_AGENT_KEY": "", "CLAUDE_CODE_SESSION_ID": "", "FLEET_CONFIG": t.TempDir() + "/none.yaml", "HOME": t.TempDir()} {
		t.Setenv(k, v)
	}
	r, w, _ := os.Pipe()
	old := os.Stdout
	os.Stdout = w
	err := run("tell", []string{"checkout", "--kind", "question", "is Reserve() idempotent?"})
	w.Close()
	os.Stdout = old
	out, _ := io.ReadAll(r)
	if err != nil || string(out) != "ok #9\n" {
		t.Fatalf("%q %v", out, err)
	}
	if len(reqs) != 2 || reqs[1] != `/v1/threads {"from":"agent-03","to":"checkout","kind":"question","text":"is Reserve() idempotent?"}` {
		t.Fatalf("requests: %q", reqs)
	}
}

func TestClockFormatsRecentAndOldTimes(t *testing.T) {
	recent := time.Now().Add(-time.Hour)
	old := time.Now().Add(-48 * time.Hour)
	for _, c := range []struct {
		name string
		in   time.Time
		want string
	}{
		{"zero", time.Time{}, "-"},
		{"recent", recent, recent.Local().Format("15:04")},
		{"two days ago", old, old.Local().Format("Mon 15:04")},
	} {
		if got := clock(c.in); got != c.want {
			t.Errorf("%s: clock = %q, want %q", c.name, got, c.want)
		}
	}
}
