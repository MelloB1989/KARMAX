package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/chatmemory"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

var memorySwitches = []string{"KARMAX_MEMORY_OUTBOX", "KARMAX_MEMORY_SCOPES", "KARMAX_MEMORY_RECONCILE", "KARMAX_MEMORY_CAPTURE",
	"KARMAX_MEMORY_FACTS", "KARMAX_MEMORY_AUTOFILES", "KARMAX_MEMORY_AUTOFILES_MAX", "KARMAX_WORK", "KARMAX_WORK_CLAIMS",
	"KARMAX_MEMORY_FACTCHECK", "KARMAX_MEMORY_PEOPLE_DIRS", "KARMAX_GITHUB_SCOPE", "KARMAX_GITHUB_OWN_ONLY",
	"GITLOOM_API_KEY", "GITLOOM_BASE_URL"}

// memoryRuntime has a home of its own, a memory in its database, and every
// switch unset.
func memoryRuntime(t *testing.T) *KarmaxRuntime {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	for _, k := range memorySwitches {
		t.Setenv(k, "")
	}
	rt := selfcareRuntime(t)
	rt.memory = memory.NewFactory(filepath.Join(t.TempDir(), "memory"), rt.store, zap.NewNop())
	t.Cleanup(rt.memory.StopAll)
	return rt
}

// decided answers every question with the first of its options that is named.
func decided(calls *int, choices ...string) chatmemory.Decide {
	return func(_ context.Context, _ any, qs loopkit.Questions) (*loopkit.Decision, error) {
		*calls++
		out := &loopkit.Decision{Answers: map[string]loopkit.Answer{}}
		for name, q := range qs {
			raw, err := json.Marshal(q)
			if err != nil {
				return nil, err
			}
			for _, c := range choices {
				if strings.Contains(string(raw), `"`+c+`"`) {
					out.Answers[name] = loopkit.Answer{Choice: c, Probabilities: map[string]float64{c: 0.95}}
					break
				}
			}
		}
		return out, nil
	}
}

// endedSession writes one of the operator's sessions, which ended at at.
func endedSession(t *testing.T, id string, at time.Time, text string) string {
	t.Helper()
	home, _ := os.UserHomeDir()
	dir := filepath.Join(home, ".claude", "projects", "-work-app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(map[string]any{"type": "user", "uuid": id + "-u", "sessionId": id, "cwd": "/work/app", "entrypoint": "cli",
		"timestamp": at.UTC().Format(time.RFC3339Nano), "message": map[string]any{"role": "user", "content": text}})
	path := filepath.Join(dir, id+".jsonl")
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMemoryOffIsOff(t *testing.T) {
	rt := memoryRuntime(t)
	endedSession(t, "s1", time.Now().Add(-time.Hour), "we keep one queue")
	calls := 0
	h := rt.newMemoryHost(decided(&calls, "keep"))
	h.ask = func(context.Context, string, string) (string, error) { t.Error("a model was asked"); return "", nil }
	for _, v := range []string{"", "0", "off", "no", "maybe"} {
		for _, k := range []string{"KARMAX_MEMORY_OUTBOX", "KARMAX_MEMORY_RECONCILE", "KARMAX_MEMORY_CAPTURE", "KARMAX_MEMORY_AUTOFILES", "KARMAX_MEMORY_FACTS", "KARMAX_MEMORY_FACTCHECK"} {
			t.Setenv(k, v)
		}
		if jobs := h.jobs(); len(jobs) != 0 || h.record != nil {
			t.Fatalf("switches at %q start %d jobs", v, len(jobs))
		}
	}
	before := goruntime.NumGoroutine()
	rt.startMemory(context.Background(), decided(&calls, "keep"))
	if n := goruntime.NumGoroutine(); n > before {
		t.Errorf("%d goroutines started", n-before)
	}
	for _, table := range []string{"kv_memory", "memory_entries", "work_items", "work_notes", "notifications"} {
		if n := rows(t, rt, table); n != 0 {
			t.Errorf("%d rows in %s", n, table)
		}
	}
	if calls != 0 {
		t.Errorf("%d decisions", calls)
	}
}

// The fact check's subjects are seeded only with its switch: off, the tables
// of subjects are not even made.
func TestFactCheckSubjectsAreBehindTheSwitch(t *testing.T) {
	rt := memoryRuntime(t)
	t.Setenv("KARMAX_GITHUB_SCOPE", "ram=contoso/kite,contoso/eval-*")
	tables := func() (n int) {
		if err := rt.store.DB().QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name LIKE 'subject!_%' ESCAPE '!'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	h := rt.newMemoryHost(nil)
	if jobs := h.jobs(); len(jobs) != 0 || tables() != 0 {
		t.Fatalf("off: %d jobs, %d tables", len(jobs), tables())
	}
	for _, v := range []string{"shadow", "fields", "on"} {
		t.Setenv("KARMAX_MEMORY_FACTCHECK", v)
		jobs := h.jobs()
		if len(jobs) != 1 {
			t.Fatalf("%s: %d jobs, want the seeding", v, len(jobs))
		}
		jobs[0].do(context.Background())
		if slug, ok, err := rt.store.SubjectSlug(store.SubjectProject, "contoso/kite"); err != nil || !ok || slug != "kite" {
			t.Errorf("%s: %q %v %v", v, slug, ok, err)
		}
		if n := rows(t, rt, "subject_slugs"); n != 1 {
			t.Errorf("%s: %d subjects, want 1: a glob names no repository", v, n)
		}
	}
}

func TestOperatorNamesComeFromTheConfiguration(t *testing.T) {
	t.Setenv("KARMAX_OPERATOR_NAME", "Quinn")
	t.Setenv("KARMAX_GOOGLE_ACCOUNT", "quinn@example.com")
	t.Setenv("KARMAX_GITHUB_ACCOUNTS", "work")
	t.Setenv("KARMAX_GITHUB_SCOPE", "quinn-dev=contoso/*")
	t.Setenv("KARMAX_GITHUB_OWN_ONLY", "")
	got := operatorNames([]string{"15550001111@s.whatsapp.net", "120363000000000001@g.us"})
	if want := []string{"Quinn", "quinn@example.com", "15550001111", "quinn-dev"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// The switches reach the memory manager: a fact that updates another is kept
// beside it, and only "merge" puts it in its place; what expires is a note
// only with the record of work.
func TestMemorySwitchesReachTheManager(t *testing.T) {
	ctx := context.Background()
	calls := 0
	for _, tc := range []struct {
		name, reconcile, work string
		outbox                string
		decide                chatmemory.Decide
		facts                 int
		asked, notes          bool
	}{
		{name: "off", work: "on", decide: decided(&calls, "updates"), facts: 2},
		{name: "nobody to ask", reconcile: "1", facts: 2},
		{name: "judged", reconcile: "1", work: "on", decide: decided(&calls, "updates"), facts: 2, asked: true, notes: true},
		{name: "merged", reconcile: "merge", decide: decided(&calls, "updates"), facts: 1, asked: true},
		{name: "the outbox compares nothing", outbox: "1", work: "on", decide: decided(&calls, "updates"), facts: 2, notes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := memoryRuntime(t)
			t.Setenv("KARMAX_MEMORY_RECONCILE", tc.reconcile)
			t.Setenv("KARMAX_WORK", tc.work)
			t.Setenv("KARMAX_MEMORY_OUTBOX", tc.outbox)
			calls = 0
			h := rt.newMemoryHost(tc.decide)
			h.jobs()
			m := h.manager()
			for _, s := range []string{"The corner shop opens at nine in the morning.", "The corner shop opens at ten in the morning."} {
				if _, err := m.Save(ctx, memory.MemoryEntry{Content: s, Category: "context", Source: memory.Internal("test")}); err != nil {
					t.Fatal(err)
				}
			}
			if n := rows(t, rt, "memory_entries"); n != tc.facts || calls > 0 != tc.asked {
				t.Errorf("%d facts after %d decisions, want %d", n, calls, tc.facts)
			}
			end := time.Now().Add(time.Hour)
			_, err := m.AddNote(ctx, memory.MemoryEntry{Content: "The shop is shut this hour.", ExpiresAt: &end, Source: memory.Internal("test")})
			if errors.Is(err, memory.ErrNotesOff) == tc.notes || tc.notes && err != nil {
				t.Errorf("a note: %v", err)
			}
		})
	}
}

// Without a judgement nothing that needs one starts, and no transcript is read.
func TestMemoryWithoutAModelReadsNothing(t *testing.T) {
	rt := memoryRuntime(t)
	t.Setenv("KARMAX_MEMORY_CAPTURE", "1")
	t.Setenv("KARMAX_MEMORY_AUTOFILES", "1") // and no outbox
	t.Setenv("KARMAX_WORK", "on")
	h := rt.newMemoryHost(nil)
	h.ask = func(context.Context, string, string) (string, error) { return `{"facts":[]}`, nil }
	if jobs := h.jobs(); len(jobs) != 0 {
		t.Fatalf("%d jobs", len(jobs))
	}
	calls := 0
	h = rt.newMemoryHost(decided(&calls, "keep")) // the harness is off
	if jobs := h.jobs(); len(jobs) != 0 {
		t.Fatalf("%d jobs", len(jobs))
	}
	t.Setenv("KARMAX_WORK", "shadow")
	h.ask = func(context.Context, string, string) (string, error) { return `{"facts":[]}`, nil }
	if jobs := h.jobs(); len(jobs) != 1 || jobs[0].every != captureEvery {
		t.Fatalf("%+v: finished work is folded only with KARMAX_WORK=on", jobs)
	}
}

// A day through the real memory and database: a pass every 20 minutes over
// sessions that never stop giving facts, with restarts in the middle, a crash
// of the model now and then, and an operator told once.
func TestMemoryDayStaysInsideItsLimit(t *testing.T) {
	rt := memoryRuntime(t)
	t.Setenv("KARMAX_MEMORY_CAPTURE", "1")
	now := time.Date(2026, 12, 21, 0, 5, 0, 0, time.UTC)
	calls, asked := 0, 0
	start := func() job {
		h := rt.newMemoryHost(decided(&calls, "keep"))
		h.now = func() time.Time { return now }
		h.ask = func(_ context.Context, key, prompt string) (string, error) {
			if key != "memory-capture" {
				t.Errorf("asked in session %q", key)
			}
			if asked++; asked%5 == 0 {
				return "", errors.New("the model is away")
			}
			i := strings.LastIndex(prompt, "topic ")
			topic, _, _ := strings.Cut(prompt[i:], "\n")
			return fmt.Sprintf(`{"facts":[{"fact":"%[1]s belongs to Asha","basis":"said"},{"fact":"%[1]s is closed on Sundays","basis":"said"},{"fact":"%[1]s has two doors","basis":"said"}]}`, topic), nil
		}
		jobs := h.jobs()
		if len(jobs) != 1 {
			t.Fatalf("%d jobs", len(jobs))
		}
		return jobs[0]
	}
	j := start()
	for i := range 72 {
		endedSession(t, fmt.Sprintf("s%02d", i), now.Add(-time.Minute), fmt.Sprintf("remember topic %02d", i))
		if i%9 == 4 {
			j = start()
		}
		j.do(context.Background())
		now = now.Add(20 * time.Minute)
	}
	facts := 0
	for _, topic := range []string{"belongs to Asha", "is closed on Sundays", "has two doors"} {
		var n int
		if err := rt.store.DB().QueryRow("SELECT COUNT(*) FROM memory_entries WHERE content LIKE ?", "%"+topic+"%").Scan(&n); err != nil {
			t.Fatal(err)
		}
		facts += n
	}
	if facts == 0 || facts > 30 {
		t.Errorf("%d facts in a day", facts)
	}
	if n := rows(t, rt, "notifications"); n != 1 {
		t.Errorf("the operator was told %d times", n)
	}
	if line := chatmemory.CaptureLine(rt.store, now.Add(-time.Hour)); !strings.HasPrefix(line, "ALARM") || !strings.Contains(line, "30 of at most 30 facts") {
		t.Errorf("status says %q", line)
	}
	if asked > 20 {
		t.Errorf("the model was asked %d times: a full day reads nothing", asked)
	}
}

// A restart does not run a pass sooner than the one before it allows.
func TestMemoryRestartKeepsThePace(t *testing.T) {
	rt := memoryRuntime(t)
	t.Setenv("KARMAX_MEMORY_CAPTURE", "1")
	calls := 0
	h := rt.newMemoryHost(decided(&calls, "keep"))
	h.ask = func(context.Context, string, string) (string, error) { return `{"facts":[]}`, nil }
	now := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	h.now = func() time.Time { return now }
	for last, want := range map[time.Duration]time.Duration{time.Minute: 19 * time.Minute, time.Hour: 2 * time.Minute} {
		if err := chatmemory.NotePass(rt.store, now.Add(-last), nil); err != nil {
			t.Fatal(err)
		}
		if got := h.jobs()[0].first.Sub(now); got != want {
			t.Errorf("last pass %s ago: next in %s, want %s", last, got, want)
		}
	}
}

// A job is repeated until its context ends, and one that hangs is ended.
func TestRepeat(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	ran, ended := 0, make(chan struct{})
	go func() {
		defer close(ended)
		repeat(ctx, time.Now, job{first: time.Now(), every: time.Millisecond, do: func(once context.Context) {
			if _, bounded := once.Deadline(); !bounded {
				t.Error("a job without an end")
			}
			if ran++; ran == 3 {
				cancel()
			}
		}})
	}()
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Fatal("it did not stop")
	}
	if ran != 3 {
		t.Errorf("ran %d times", ran)
	}
}

func TestMemoryFilesWaitForAPerson(t *testing.T) {
	rt := memoryRuntime(t)
	t.Setenv("KARMAX_MEMORY_AUTOFILES", "1")
	t.Setenv("KARMAX_MEMORY_OUTBOX", "1")
	path := endedSession(t, "s1", time.Now().Add(-time.Hour), "hello")
	dir := filepath.Join(filepath.Dir(path), "memory")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for i := range 51 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%d.md", i)), fmt.Appendf(nil, "Shop number %d has its own till.", i), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	pass := func() string {
		t.Helper()
		jobs := rt.newMemoryHost(nil).jobs() // files need no judgement
		if len(jobs) != 1 {
			t.Fatalf("%d jobs", len(jobs))
		}
		jobs[0].do(context.Background())
		return chatmemory.CaptureLine(rt.store, time.Now())
	}
	if line := pass(); rows(t, rt, "memory_entries") != 0 || !strings.Contains(line, "KARMAX_MEMORY_AUTOFILES_MAX=51") {
		t.Fatalf("%d written; status says %q", rows(t, rt, "memory_entries"), line)
	}
	t.Setenv("KARMAX_MEMORY_AUTOFILES_MAX", "51")
	if line := pass(); rows(t, rt, "memory_entries") == 0 || !strings.Contains(line, "in step") {
		t.Fatalf("%d written; status says %q", rows(t, rt, "memory_entries"), line)
	}
}

// Finished work is folded through the real record and memory.
func TestMemoryFoldsFinishedWork(t *testing.T) {
	rt := memoryRuntime(t)
	t.Setenv("KARMAX_WORK", "on")
	calls := 0
	h := rt.newMemoryHost(decided(&calls, "lasts"))
	h.ask = func(_ context.Context, key, _ string) (string, error) {
		if key != "work-fold" {
			t.Errorf("asked in session %q", key)
		}
		return "The shop keeps one queue for retries.", nil
	}
	jobs := h.jobs()
	if len(jobs) != 1 || jobs[0].every != foldEvery {
		t.Fatalf("%+v", jobs)
	}
	ctx := context.Background()
	p, err := h.record.Create(ctx, work.Event{ID: "e1", Title: "pick the queue", What: "message",
		Arrival: work.Arrival{Chats: []string{work.ChatKey("conv:test:e1")}, Accounts: []string{work.AccountKey("test", "bot")}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	by := work.Actor{Kind: work.Orchestrator, Session: "s"}
	if _, err := h.record.Claim(ctx, work.Claim{Item: p.Item.ID, By: by}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.record.Finish(ctx, work.Finish{Item: p.Item.ID, By: by, Outcome: "one queue"}); err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	h.now = func() time.Time { return at }
	jobs = h.jobs() // with the clock the test moves
	for range 4 {
		at = at.Add(11 * time.Minute)
		jobs[0].do(ctx)
	}
	it, err := h.record.Get(ctx, p.Item.ID)
	if err != nil || it.Status != work.Folded {
		t.Fatalf("%s %v", it.Status, err)
	}
	if n := rows(t, rt, "memory_entries"); n != 1 {
		t.Errorf("%d memories", n)
	}
}

// The days a fact and those held are compared by are the operator's.
func TestFactJudgeReadsTheOperatorsDay(t *testing.T) {
	at := time.Date(2026, 12, 20, 11, 0, 0, 0, time.UTC)
	for zone, want := range map[string]string{"Pacific/Kiritimati": "2026-12-21", "Pacific/Pago_Pago": "2026-12-20", "Pacific/Honolulu": "2026-12-20"} {
		t.Setenv("KARMAX_TIMEZONE", zone)
		var got string
		j := factJudge{func(_ context.Context, state any, _ loopkit.Questions) (*loopkit.Decision, error) {
			b, err := json.Marshal(state)
			got = string(b)
			return nil, errors.Join(err, memory.ErrNoJudgement)
		}}
		_, _ = j.Reconcile(context.Background(), memory.MemoryEntry{Content: "new", OccurredAt: at}, []memory.Candidate{{ID: "1", Text: "held", OccurredAt: at}})
		if strings.Count(got, want) != 2 {
			t.Errorf("%s: %s, want %s twice", zone, got, want)
		}
	}
}

func TestFactJudge(t *testing.T) {
	held := []memory.Candidate{{ID: "1", Text: "The shop opens at nine."}, {ID: "2", Text: "The shop has two doors."}}
	fact := memory.MemoryEntry{Content: "The shop opens at ten.", Source: memory.Internal("test")}
	if _, err := (factJudge{}).Reconcile(context.Background(), fact, held); !errors.Is(err, memory.ErrNoJudgement) {
		t.Fatalf("without a model: %v", err)
	}
	answer := func(a, b string) chatmemory.Decide {
		return func(_ context.Context, _ any, qs loopkit.Questions) (*loopkit.Decision, error) {
			if len(qs) != 2 {
				t.Errorf("%d questions", len(qs))
			}
			return &loopkit.Decision{Answers: map[string]loopkit.Answer{
				"1": {Choice: a, Probabilities: map[string]float64{a: 0.95}}, "2": {Choice: b, Probabilities: map[string]float64{b: 0.6}}}}, nil
		}
	}
	for _, tc := range []struct {
		a, b string
		want memory.Decision
	}{
		{"updates", "unrelated", memory.Decision{Verdict: memory.VerdictUpdates, Of: "1", P: 0.95}},
		{"unrelated", "same", memory.Decision{Verdict: memory.VerdictSame, Of: "2", P: 0.6}},
		{"unrelated", "unrelated", memory.Decision{Verdict: memory.VerdictNew}},
		{"contradicts", "same", memory.Decision{Verdict: memory.VerdictContradicts, Of: "1", P: 0.95}},
	} {
		got, err := factJudge{answer(tc.a, tc.b)}.Reconcile(context.Background(), fact, held)
		if err != nil || got != tc.want {
			t.Errorf("%s/%s: %+v %v", tc.a, tc.b, got, err)
		}
	}
	if _, err := (factJudge{answer("maybe", "same")}).Reconcile(context.Background(), fact, held); err == nil {
		t.Error("an answer nobody offered was taken")
	}
	if all, err := (factJudge{answer("updates", "same")}).Judge(context.Background(), fact, held); err != nil || len(all) != 2 {
		t.Errorf("of every fact held: %+v %v", all, err)
	}
}

func TestFactJudgeOnTwoSentences(t *testing.T) {
	one, other := memory.Candidate{Text: "The shop opens at nine."}, memory.Candidate{Text: "The shop opens at ten."}
	for choice, both := range map[string]bool{"both": true, "one": false} {
		ask := func(_ context.Context, state any, _ loopkit.Questions) (*loopkit.Decision, error) {
			if s, _ := state.(map[string]any); len(s) != 2 || s["sentence_a"] != one.Text || s["sentence_b"] != other.Text {
				t.Errorf("it is shown %+v", state)
			}
			return &loopkit.Decision{Answers: map[string]loopkit.Answer{"pair": {Choice: choice, Probabilities: map[string]float64{choice: 0.95}}}}, nil
		}
		if got, p, err := (factJudge{ask}).BothTrue(context.Background(), one, other); got != both || p != 0.95 || err != nil {
			t.Errorf("%s: %v %v %v", choice, got, p, err)
		}
	}
	bad := func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) {
		return &loopkit.Decision{Answers: map[string]loopkit.Answer{"pair": {Choice: "maybe"}}}, nil
	}
	if both, _, err := (factJudge{bad}).BothTrue(context.Background(), one, other); err == nil || !both {
		t.Error("an answer nobody offered was taken")
	}
}

// KARMAX_MEMORY_FACTS turns the memory rules on for the manager and for every
// loop that reads chats, and unset it does for none.
func TestMemoryFactsSwitch(t *testing.T) {
	for v, want := range map[string]memory.FactsMode{"": memory.FactsOff, "1": memory.FactsHere, "told": memory.FactsTold, "mark": memory.FactsMark} {
		rt := memoryRuntime(t)
		t.Setenv("KARMAX_MEMORY_FACTS", v)
		h := rt.newMemoryHost(nil)
		if jobs := h.jobs(); len(jobs) != 0 {
			t.Errorf("%q starts %d jobs", v, len(jobs))
		}
		if got := h.manager().Facts(); got != want {
			t.Errorf("%q: the manager's rules are %v, want %v", v, got, want)
		}
	}
}

func TestChatBoundary(t *testing.T) {
	rt := memoryRuntime(t)
	if chatBoundary(rt.store, "whatsapp", zap.NewNop()) != nil {
		t.Error("a boundary without the record of work")
	}
	t.Setenv("KARMAX_WORK", "shadow")
	e := work.New(rt.store, work.Options{Mode: work.Shadow})
	if _, err := e.SetMapping(context.Background(), work.AccountKey("gchat", "ops@acme.example"), "acme"); err != nil {
		t.Fatal(err)
	}
	of := chatBoundary(rt.store, "gchat", zap.NewNop())
	for account, want := range map[string]string{"ops@acme.example": "acme", "someone@other.example": "", "": ""} {
		if got := of(chatmemory.Chat{ID: "spaces/A", Account: account}); got != want {
			t.Errorf("%q: %q, want %q", account, got, want)
		}
	}
}

// oneChat is a service with one message in one group, and a memory that notes
// how it was told of it.
type oneChat struct {
	at      time.Time
	learned []memory.Said
	recalls int
}

func (o *oneChat) Chats(context.Context) ([]chatmemory.Chat, error) {
	return []chatmemory.Chat{{ID: "spaces/A", Name: "Harbour", IsGroup: true, Account: "ops@acme.example", LastMessageAt: o.at}}, nil
}
func (o *oneChat) Messages(_ context.Context, c chatmemory.Chat, after chatmemory.Cursor, _ int) ([]chatmemory.Message, error) {
	if !after.At.Before(o.at) {
		return nil, nil
	}
	return []chatmemory.Message{{ID: "m1", Chat: c.ID, Sender: "users/7", SenderName: "Robin", Content: "the harbour desk opens at nine", At: o.at}}, nil
}
func (o *oneChat) Name(context.Context, string) string { return "" }
func (o *oneChat) Recall(context.Context, memory.Query, memory.Asker) (memory.Recalled, error) {
	o.recalls++
	return memory.Recalled{}, nil
}
func (o *oneChat) SourceOfFacts([]string) memory.Source             { return memory.Source{} }
func (o *oneChat) Write(memory.MemoryEntry) error                   { return nil }
func (o *oneChat) ForgetFact(context.Context, string) (bool, error) { return false, nil }
func (o *oneChat) Unsay(context.Context, memory.Source) error       { return nil }
func (o *oneChat) SaveInPlaceOf(_ context.Context, _ memory.MemoryEntry, h ...string) (memory.Saved, []error, error) {
	return memory.Saved{}, make([]error, len(h)), nil
}
func (o *oneChat) Learn(_ context.Context, s ...memory.Said) error {
	o.learned = append(o.learned, s...)
	return nil
}

type quietKit struct{ loopkit.Kit }

func (quietKit) Logf(string, ...any) {}

// A chat's messages reach memory as who said what only with the switch, and
// under the company its account is mapped to.
func TestChatMemoryLoopFollowsTheFactsSwitch(t *testing.T) {
	for _, facts := range []string{"", "mark", "1"} { // mark keeps notes, as unset does
		on := facts == "1"
		rt := memoryRuntime(t)
		t.Setenv("KARMAX_WORK", "shadow")
		t.Setenv("KARMAX_MEMORY_FACTS", facts)
		if _, err := work.New(rt.store, work.Options{Mode: work.Shadow}).SetMapping(context.Background(), work.AccountKey("gchat", "ops@acme.example"), "acme"); err != nil {
			t.Fatal(err)
		}
		o := &oneChat{at: time.Now().Add(-2 * time.Hour)}
		var loop loopkit.Loop
		env := map[string]string{"KARMAX_GCHAT_MEMORY_SINCE": time.Now().AddDate(0, 0, -3).Format("2006-01-02")}
		reply := `{"facts":[{"line":1,"fact":"The harbour desk opens at nine.","about":"harbour desk","matter":"opening hours","value":"nine","asked":[],"kind":"stated","until":""}]}`
		if !on {
			reply = `{"ops":[]}`
		}
		gchatMemory.start(chatMemoryDeps{Store: rt.store, Memory: o, Getenv: func(k string) string { return env[k] }, Home: t.TempDir(),
			Extract: func(context.Context, string, string) (string, error) { return reply, nil },
			Log:     zap.NewNop(), Covered: newMemorySync(), Register: func(l loopkit.Loop) { loop = l }}, o, nil, nil)
		if err := loop.Run(context.Background(), quietKit{}); err != nil {
			t.Fatal(err)
		}
		switch {
		case !on && (len(o.learned) != 0 || o.recalls == 0):
			t.Errorf("not on: learned %+v after %d recalls, want the old way", o.learned, o.recalls)
		case on && (len(o.learned) != 1 || len(o.learned[0].Claims) != 1 || o.learned[0].Source.Boundary != "acme"):
			t.Errorf("on: learned %+v, want one claim of acme's", o.learned)
		}
	}
}

// roomWhatsApp is a WhatsApp that knows who is in its groups.
type roomWhatsApp struct {
	*fakeWhatsApp
	fixedRoster
}

// The folders of people learn who is in a chat from the channel it is on, and
// know nobody where the channel cannot say.
func TestThePeopleRegisterKnowsWhoIsInAChat(t *testing.T) {
	rt, _ := criticalRuntime(t, policy.Policy{})
	reg := func(r fixedRoster) memory.StoreRegister {
		mgr := comms.NewManager(bus.NewLog(rt.store, "test", zap.NewNop()), rt.store, zap.NewNop())
		if err := mgr.Register(roomWhatsApp{&fakeWhatsApp{inbox: make(chan comms.Message)}, r}, "nexus"); err != nil {
			t.Fatal(err)
		}
		rt.comms = mgr
		return (&memoryHost{rt: rt, log: zap.NewNop()}).peopleRegister()
	}
	room := comms.Members{People: []string{"15550001111@s.whatsapp.net"}}
	known := reg(fixedRoster{m: room, known: true})
	if got := known.Members(t.Context(), "whatsapp", "", "team@g.us"); !slices.Equal(got, room.People) {
		t.Errorf("in the group: %v", got)
	}
	if got := known.Members(t.Context(), "slack", "", "C1"); got != nil {
		t.Errorf("on a channel there is none of: %v", got)
	}
	for _, r := range []fixedRoster{{m: room}, {m: room, known: true, err: errors.New("away")}} {
		if got := reg(r).Members(t.Context(), "whatsapp", "", "team@g.us"); got != nil {
			t.Errorf("%+v: %v", r, got)
		}
	}
}
