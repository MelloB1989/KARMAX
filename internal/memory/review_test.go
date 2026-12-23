package memory

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
	"go.uber.org/zap"
)

// R1: another process queues (memingest loads the same .env); the daemon's sender never sends it.
func TestR1TwoProcesses(t *testing.T) {
	r := newOutRig(t)
	r.pass()
	m2 := NewManager("test", "test-ns", t.TempDir(), r.db, zap.NewNop())
	m2.UseGitLoom(GitLoomConfig{APIKey: "k", BaseURL: r.url, Namespace: "test-ns"})
	t.Cleanup(m2.Stop)
	o2, err := newOutbox(r.db, zap.NewNop(), true, func(string, string) *gitloomBackend { return m2.remote })
	if err != nil {
		t.Fatal(err)
	}
	o2.now, m2.remote.now, m2.remote.out = r.clock.now, r.clock.now, o2
	if _, err := m2.Save(context.Background(), fact("kestrel", kestrel)); err != nil {
		t.Fatal(err)
	}
	// process 2 exits; the daemon goes on for a day
	for range 24 * 60 {
		r.pass()
		r.clock.advance(time.Minute)
	}
	st, _ := r.o.status()
	t.Logf("daemon idle: posts=%d unsaved=%d some=%v recalled=%v", r.st.sent(), st.Unsaved, r.o.some.Load(), r.recalls("kestrel release", kestrel))
	if r.st.doc(kpath) == "" {
		t.Error("R1a: never sent by the idle daemon")
	}
	// and when the daemon has something of its own unsaved, with a warm cache
}

func TestR1FlushSpins(t *testing.T) {
	r := newOutRig(t)
	r.pass()
	other := newOutRigOn(t, r)
	if _, err := other.Save(context.Background(), fact("kestrel", kestrel)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := r.o.flush(ctx); err != nil {
		t.Errorf("R1b: flush never returned until its deadline: %v", err)
	}
}

func newOutRigOn(t *testing.T, r *outRig) *Manager {
	m2 := NewManager("test", "test-ns", t.TempDir(), r.db, zap.NewNop())
	m2.UseGitLoom(GitLoomConfig{APIKey: "k", BaseURL: r.url, Namespace: "test-ns"})
	t.Cleanup(m2.Stop)
	o2, err := newOutbox(r.db, zap.NewNop(), true, func(string, string) *gitloomBackend { return m2.remote })
	if err != nil {
		t.Fatal(err)
	}
	o2.now, m2.remote.now, m2.remote.out = r.clock.now, r.clock.now, o2
	return m2
}

// R2: a document at the store's request limit: every new fact is quarantined and stops being recalled.
func TestR2FullDocument(t *testing.T) {
	r := newOutRig(t)
	r.st.files[kpath] = "Kestrel history. " + strings.Repeat("x", 1000)
	r.st.refuse = func(c string) int {
		if len(c) > 1000 {
			return http.StatusRequestEntityTooLarge
		}
		return 0
	}
	got := r.save("kestrel", kestrel)
	if !r.recalls("kestrel release", kestrel) {
		t.Fatal("not recalled while queued")
	}
	for range 60 {
		r.pass()
		r.clock.advance(time.Minute)
	}
	st, _ := r.o.status()
	t.Logf("state told=%s; status=%+v", got.State, st)
	if !r.recalls("kestrel release", kestrel) {
		t.Error("R2: told queued; now neither stored nor recalled")
	}
}

// R2b: a forget of one fact of an oversize document
func TestR2bForgetQuarantined(t *testing.T) {
	r := newOutRig(t)
	r.st.files[kpath] = "Kestrel history. " + strings.Repeat("x", 2000) + "\n\n## Kestrel moved\n\n" + kestrel
	r.st.refuse = func(c string) int {
		if len(c) > 1000 {
			return http.StatusRequestEntityTooLarge
		}
		return 0
	}
	if err := r.m.Forget(kpath + "#kestrel-moved"); err != nil {
		t.Fatal(err)
	}
	if r.recalls("kestrel release", kestrel) {
		t.Fatal("still recalled at once")
	}
	for range 60 {
		r.pass()
		r.clock.advance(time.Minute)
	}
	if r.recalls("kestrel release", kestrel) {
		t.Error("R2b: the forgotten fact is recalled again")
	}
}

// R3: an event from nowhere known (a webhook) replaces the operator's own fact.
func TestR3UnknownReplacesOperators(t *testing.T) {
	r := newOutRig(t)
	r.save("kestrel", kestrel)
	r.settle()
	d := &decider{verdict: VerdictContradicts, of: "Friday", p: 1}
	r.m.reconcile = d
	src := SourceOf(bus.Event{Kind: "webhook.received", Payload: map[string]any{"route": "public-form", "body": "x"}})
	planted := fact("kestrel", "The Kestrel release is cancelled.")
	planted.Source = src
	got, err := r.m.Save(context.Background(), planted)
	if err != nil {
		t.Fatal(err)
	}
	r.settle()
	t.Logf("source=%+v saved=%+v doc=%q", src, got, r.st.doc(kpath))
	if !strings.Contains(r.st.doc(kpath), kestrel) {
		t.Error("R3: an outsider's event took the place of the operator's fact")
	}
	if got.Was != "" {
		t.Errorf("R3: and its turn is told the operator's text: %q", got.Was)
	}
}

// R4: scopes on, the readers everything uses.
func TestR4OnDoesNotWithhold(t *testing.T) {
	r := newOutRig(t)
	r.m.scopes = ScopesOn
	r.save("kestrel", kestrel)
	r.settle()
	res, err := r.m.SearchSemanticWith("kestrel release", 5, SearchOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) > 0 {
		t.Errorf("R4: SearchSemanticWith (memory.retrieve) hands out %q with scopes on", res[0].Entry.Content)
	}
}

// R5: with every switch off, rows in memory_sources per loop line.
func TestR5SourcesGrow(t *testing.T) {
	r := newOutRig(t)
	r.restart(false)
	for i := range 200 {
		if err := r.m.Write(LoopLog("ticker", fmt.Sprintf("tick %d done", i))); err != nil {
			t.Fatal(err)
		}
	}
	var n, bytes int
	_ = r.db.DB().QueryRow(`SELECT COUNT(*), SUM(length(id)+length(doc)*2+length(fact)+length(audience)+length(source)) FROM memory_sources`).Scan(&n, &bytes)
	t.Logf("R5: %d rows, %d bytes for 200 log lines; none is ever deleted", n, bytes)
	if n > 0 {
		t.Error("R5")
	}
}

// R6: full disk: the sender's loop.
func TestR6FullDiskSpin(t *testing.T) {
	r := newOutRig(t)
	for i := range 20 {
		r.save(fmt.Sprintf("subject%d", i), fmt.Sprintf("Subject %d exists.", i))
	}
	r.st.set(func() { r.st.down = true })
	if _, err := r.db.DB().Exec(`CREATE TRIGGER full BEFORE UPDATE ON memory_outbox BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	next, err := r.o.pass(context.Background(), false)
	t.Logf("R6: next=%v err=%v", next, err)
	if next <= time.Second {
		t.Error("R6: looks again at once, 20 warnings and 20 requests a second")
	}
}

// R7: a short fact said in a chat, inside a longer private one: withheld from its own chat.
func TestR7Substring(t *testing.T) {
	r := newOutRig(t)
	r.m.scopes = ScopesOn
	r.save("kestrel", "Kestrel moved to Friday because Acme pays more.")
	r.settle()
	e := fact("kestrel", "Kestrel moved to Friday")
	e.Source = chatSource("A")
	if _, err := r.m.Save(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	r.settle()
	got, err := r.m.Recall(context.Background(), Query{Text: "Kestrel", TopK: 5}, e.Source.Asker())
	if err != nil || len(got.Results) == 0 {
		t.Errorf("R7: chat A is not told what it said: %+v %v", got, err)
	}
	if err := r.m.Forget(kpath); err != nil {
		t.Fatal(err)
	}
}

// R8: a chat's write of several sections.
func TestR8Sections(t *testing.T) {
	r := newOutRig(t)
	r.m.scopes = ScopesOn
	e := fact("kestrel", kestrel+"\n\n## On call\n\nKestrel is on call.")
	e.Source = chatSource("A")
	if _, err := r.m.Save(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	r.settle()
	got, err := r.m.Recall(context.Background(), Query{Text: "Kestrel", TopK: 5}, e.Source.Asker())
	if err != nil || len(got.Results) == 0 {
		t.Errorf("R8: chat A is not told what it said: %+v %v", got, err)
	}
}

// R9: an old binary (rollback) folds private facts into a doc tagged for a chat, and the tag stays.
func TestR10LoadForgotten(t *testing.T) {
	r := newOutRig(t)
	id := r.save("kestrel", kestrel).ID
	if err := r.m.Forget(id); err != nil {
		t.Fatal(err)
	}
	if e, _ := r.m.Load(context.Background(), id); e != nil {
		t.Errorf("R10: forgotten and still loadable: %q", e.Content)
	}
}

// R11: Two facts, one a correction of the other, the correction refused.
func TestR11RefusedCorrectionLosesBoth(t *testing.T) {
	r := newOutRig(t)
	r.st.refuse = func(c string) int {
		if strings.Contains(c, "Monday") {
			return 422
		}
		return 0
	}
	id := r.save("kestrel", kestrel).ID
	if _, err := r.m.Correct(context.Background(), id, monday); err != nil {
		t.Fatal(err)
	}
	for range 120 {
		r.pass()
		r.clock.advance(time.Minute)
	}
	if !r.recalls("kestrel release", "Friday") && !r.recalls("kestrel release", "Monday") {
		t.Error("R11: neither the fact nor its correction is held")
	}
}

// R13: content GitLoom answers 500 to, in a document with other facts.
func TestR13PoisonBy500(t *testing.T) {
	r := newOutRig(t)
	r.st.refuse = func(c string) int {
		if strings.Contains(c, "unacceptable") {
			return 500
		}
		return 0
	}
	r.save("kestrel", "Something unacceptable about Kestrel.")
	r.save("kestrel", kestrel)
	for range 24 * 60 {
		r.pass()
		r.clock.advance(time.Minute)
	}
	if !strings.Contains(r.st.doc(kpath), kestrel) {
		t.Errorf("R13: a day later the good fact is not stored: doc=%q", r.st.doc(kpath))
	}
}

// R14: stored, but the answer was a 500: one copy.
func TestR14StoredThen500(t *testing.T) {
	r := newOutRig(t)
	r.st.files[kpath] = "Kestrel is the billing service."
	n := 0
	r.st.refuse = func(c string) int {
		n++
		if n == 1 {
			r.st.files[kpath] = c
			return 500
		}
		return 0
	}
	r.save("kestrel", kestrel)
	r.settle()
	if d := r.st.doc(kpath); CountFacts(d) != 2 {
		t.Errorf("R14: %q", d)
	}
}

// R15: chatmemory's update (write, then ForgetFact of the old handle) with a reconciler, on GitLoom.
func TestR15UpdateThenForget(t *testing.T) {
	for _, on := range []bool{true, false} {
		r := newOutRig(t)
		r.restart(on)
		r.st.files[kpath] = kestrel
		r.m.reconcile = &decider{verdict: VerdictUpdates, of: "Friday", p: 1}
		r.save("kestrel", monday)
		ok, err := r.m.ForgetFact(context.Background(), kpath)
		r.clock.advance(2 * time.Hour)
		r.settle()
		if !strings.Contains(r.st.doc(kpath), "Monday") {
			t.Errorf("R15 outbox=%v: forgot=%v err=%v, doc=%q", on, ok, err, r.st.doc(kpath))
		}
	}
}
