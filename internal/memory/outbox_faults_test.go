package memory

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// beside is another process over the same database and store.
func (r *outRig) beside() *Manager {
	r.t.Helper()
	m := NewManager("test", "test-ns", r.t.TempDir(), r.db, zap.NewNop())
	m.UseGitLoom(GitLoomConfig{APIKey: "k", BaseURL: r.url, Namespace: "test-ns"})
	r.t.Cleanup(m.Stop)
	o, err := newOutbox(r.db, zap.NewNop(), true, func(string, string) *gitloomBackend { return m.remote })
	if err != nil {
		r.t.Fatal(err)
	}
	o.now, m.remote.now, m.remote.out = r.clock.now, r.clock.now, o
	return m
}

func (r *outRig) minutes(n int) {
	for range n {
		r.pass()
		r.clock.advance(time.Minute)
	}
}

// tooLong has the store refuse documents of more than n bytes.
func (r *outRig) tooLong(n int) {
	r.st.refuse = func(c string) int {
		if len(c) > n {
			return http.StatusRequestEntityTooLarge
		}
		return 0
	}
}

// stored is how many facts in the store hold a text.
func (r *outRig) stored(text string) int {
	n := 0
	r.st.set(func() {
		for _, doc := range r.st.files {
			for _, f := range splitFacts(doc) {
				if strings.Contains(f.text(), text) {
					n++
				}
			}
		}
	})
	return n
}

// A command that saves and ends leaves its writes to the daemon, which had
// nothing of its own and must still look.
func TestWhatAnotherProcessQueuedIsSent(t *testing.T) {
	r := newOutRig(t)
	r.pass()
	other := r.beside()
	if _, err := other.Save(context.Background(), fact("kestrel", kestrel)); err != nil {
		t.Fatal(err)
	}
	next, err := r.o.pass(context.Background(), false)
	if err != nil || next > time.Minute {
		t.Errorf("next look in %v, %v", next, err)
	}
	if r.st.doc(kpath) != kestrel {
		t.Fatalf("not sent: %q", r.st.doc(kpath))
	}
	// And again, with something of its own under way.
	r.save("heron", "Heron is the search service.")
	if _, err := other.Save(context.Background(), fact("osprey", "Osprey is the mail service.")); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if r.stored("Osprey") != 1 || r.stored("Heron") != 1 {
		t.Errorf("files = %v", r.st.files)
	}
}

func TestAFlushSendsWhatAnotherProcessQueued(t *testing.T) {
	r := newOutRig(t)
	r.pass()
	if _, err := r.beside().Save(context.Background(), fact("kestrel", kestrel)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.o.flush(ctx); err != nil || r.st.doc(kpath) != kestrel {
		t.Errorf("%v; doc = %q", err, r.st.doc(kpath))
	}
}

func TestAFactForAFullDocumentGoesToItsNextPart(t *testing.T) {
	r := newOutRig(t)
	r.st.files[kpath] = "Kestrel history. " + strings.Repeat("x", 900)
	r.tooLong(1000)
	r.save("kestrel", kestrel)
	r.save("kestrel", "Kestrel has a new owner, and that is worth a line of its own.")
	for range 60 {
		r.pass()
		if !r.recalls("kestrel release", kestrel) {
			t.Fatal("not recalled on the way")
		}
		r.clock.advance(time.Minute)
	}
	r.settle()
	if st, _ := r.o.status(); st.Quarantined != 0 {
		t.Errorf("%+v", st)
	}
	if r.stored(kestrel) != 1 || r.stored("new owner") != 1 {
		t.Errorf("files = %v", r.st.files)
	}
	// The next one goes there too, at once.
	n := r.st.sent()
	r.save("kestrel", "Kestrel is written in Go, as is all the rest of it here.")
	r.settle()
	if r.st.sent() != n+1 || r.stored("written in Go") != 1 {
		t.Errorf("%d more posts; files = %v", r.st.sent()-n, r.st.files)
	}
}

func TestAFactLeavesADocumentThatIsTooLong(t *testing.T) {
	r := newOutRig(t)
	r.st.files[kpath] = "Kestrel history. " + strings.Repeat("x", 2000) + "\n\n## Kestrel moved\n\n" + kestrel
	r.tooLong(1000)
	if err := r.m.Forget(WithEveryMemory(context.Background()), kpath+"#kestrel-moved"); err != nil {
		t.Fatal(err)
	}
	for range 60 {
		if r.recalls("kestrel release", kestrel) {
			t.Fatal("the forgotten fact is recalled")
		}
		r.pass()
		r.clock.advance(time.Minute)
	}
	r.settle()
	if r.stored(kestrel) != 0 || r.stored("Kestrel history.") != 1 {
		t.Errorf("doc = %q", r.st.doc(kpath))
	}
}

func TestACorrectionInADocumentThatIsTooLong(t *testing.T) {
	r := newOutRig(t)
	r.st.files[kpath] = "Kestrel history. " + strings.Repeat("x", 2000) + "\n\n## Kestrel moved\n\n" + kestrel
	r.tooLong(1000)
	if _, err := r.m.Correct(WithEveryMemory(context.Background()), kpath+"#kestrel-moved", monday); err != nil {
		t.Fatal(err)
	}
	for range 90 {
		if !r.recalls("kestrel release", "Monday") {
			t.Fatal("the correction is not recalled")
		}
		r.pass()
		r.clock.advance(time.Minute)
	}
	r.settle()
	if r.stored("Monday") != 1 || r.stored("Friday") != 0 || r.stored("Kestrel history.") != 1 {
		t.Errorf("files = %v", r.st.files)
	}
}

// The caller was told that it is kept.
func TestARefusedWriteIsStillRead(t *testing.T) {
	r := newOutRig(t)
	r.st.refuse = func(c string) int {
		if strings.Contains(c, "Monday") {
			return http.StatusUnprocessableEntity
		}
		return 0
	}
	got := r.save("kestrel", kestrel)
	if _, err := r.m.Correct(WithEveryMemory(context.Background()), got.ID, monday); err != nil {
		t.Fatal(err)
	}
	r.minutes(120)
	r.restart(true)
	if !r.recalls("kestrel release", "Monday") {
		t.Error("the refused correction is not recalled")
	}
	st, err := r.o.status()
	if err != nil || st.Quarantined != 1 || st.Unsaved != 0 {
		t.Errorf("%+v, %v", st, err)
	}
	if line := st.Line(r.clock.now()); !strings.Contains(line, "1 refused") {
		t.Errorf("status says %q", line)
	}
	// It is not built on, so the facts after it are taken.
	r.save("kestrel", "Kestrel has a new owner.")
	r.settle()
	if r.stored("new owner") != 1 || r.stored("Monday") != 0 {
		t.Errorf("files = %v", r.st.files)
	}
}

func TestAFactTheStoreChokesOnHoldsUpNoOther(t *testing.T) {
	r := newOutRig(t)
	r.st.refuse = func(c string) int {
		if strings.Contains(c, "unacceptable") {
			return http.StatusInternalServerError
		}
		return 0
	}
	r.save("kestrel", "Something unacceptable about Kestrel.")
	r.save("kestrel", kestrel)
	r.save("kestrel", "Kestrel has a new owner.")
	r.minutes(6 * 60)
	if r.stored(kestrel) != 1 || r.stored("new owner") != 1 {
		t.Errorf("doc = %q", r.st.doc(kpath))
	}
	if !r.recalls("kestrel", "unacceptable") {
		t.Error("the fact that is not taken is not recalled")
	}
	// It is tried for as long as it takes, and goes once the store can.
	r.st.set(func() { r.st.refuse = nil })
	r.settle()
	if r.stored("unacceptable") != 1 || r.stored(kestrel) != 1 {
		t.Errorf("doc = %q", r.st.doc(kpath))
	}
}

func TestAWriteThatWasStoredAndAnsweredWithAFaultIsThereOnce(t *testing.T) {
	r := newOutRig(t)
	r.st.files[kpath] = "Kestrel is the billing service."
	n := 0
	r.st.refuse = func(c string) int {
		if n++; n == 1 {
			r.st.files[kpath] = c
			return http.StatusInternalServerError
		}
		return 0
	}
	r.save("kestrel", kestrel)
	r.settle()
	if d := r.st.doc(kpath); CountFacts(d) != 2 {
		t.Errorf("%q", d)
	}
}

// What is wrong is told when it starts and when it ends, not every minute.
func TestAFullDiskIsToldOnceAndTriedSlowly(t *testing.T) {
	r := newOutRig(t)
	core, logs := observer.New(zap.InfoLevel)
	r.o.log = zap.New(core)
	for i := range 20 {
		r.save(fmt.Sprintf("subject%d", i), fmt.Sprintf("Subject %d exists.", i))
	}
	r.st.set(func() { r.st.down = true })
	if _, err := r.db.DB().Exec(`CREATE TRIGGER disk_full BEFORE UPDATE ON memory_outbox BEGIN SELECT RAISE(ABORT, 'database or disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	for range 30 {
		next, err := r.o.pass(context.Background(), false)
		if next < time.Minute || err == nil {
			t.Fatalf("looks again in %v, %v", next, err)
		}
		r.clock.advance(next)
	}
	if n := logs.FilterLevelExact(zap.WarnLevel).Len(); n != 1 {
		t.Errorf("%d warnings for one trouble: %v", n, logs.All())
	}
	if _, err := r.db.DB().Exec(`DROP TRIGGER disk_full`); err != nil {
		t.Fatal(err)
	}
	r.st.set(func() { r.st.down = false })
	r.settle()
	if n := logs.FilterMessage("memory: writes go out again").Len(); n != 1 {
		t.Errorf("%d lines say that it is over", n)
	}
	for i := range 20 {
		if r.stored(fmt.Sprintf("Subject %d exists.", i)) != 1 {
			t.Errorf("subject %d is not stored once", i)
		}
	}
}

func TestAnOutageIsToldOnce(t *testing.T) {
	r := newOutRig(t)
	core, logs := observer.New(zap.InfoLevel)
	r.o.log = zap.New(core)
	r.st.set(func() { r.st.down = true })
	r.save("kestrel", kestrel)
	r.minutes(50)
	r.st.set(func() { r.st.down = false })
	r.settle()
	if w, i := logs.FilterLevelExact(zap.WarnLevel).Len(), logs.FilterMessage("memory: writes go out again").Len(); w != 1 || i != 1 {
		t.Errorf("%d warnings, %d recoveries: %v", w, i, logs.All())
	}
}

func TestWhatIsForgottenCannotBeLoaded(t *testing.T) {
	r := newOutRig(t)
	id := r.save("kestrel", kestrel).ID
	if err := r.m.Forget(WithEveryMemory(context.Background()), id); err != nil {
		t.Fatal(err)
	}
	if e, _ := r.m.Load(context.Background(), id); e != nil {
		t.Errorf("%q", e.Content)
	}
}

func TestShown(t *testing.T) {
	ctx := context.Background()
	r := newOutRig(t)
	r.st.files["facts/context/heron.md"] = "Heron is old.\n\n## Heron moved\n\nHeron moved to Pune."
	id := r.save("kestrel", kestrel).ID
	is := func(what, handle string, want bool) {
		t.Helper()
		if got := r.m.Shown(ctx, handle); got != want {
			t.Errorf("%s: shown = %v", what, got)
		}
	}
	is("queued", id, true)
	is("stored", "facts/context/heron.md", true)
	is("a stored section", "facts/context/heron.md#heron-moved", true)
	is("no such section", "facts/context/heron.md#heron-left", false)
	is("no such document", "facts/context/osprey.md", false)
	is("nothing", "", false)
	is("no such note", noteID+"nope", false)
	r.settle()
	is("queued once and stored since", id, true)
	if err := r.m.Forget(WithEveryMemory(context.Background()), id); err != nil {
		t.Fatal(err)
	}
	is("queued to go", id, false)
	is("its document", kpath, false)
	r.st.set(func() { r.st.down = true })
	is("not to be read", "facts/context/heron.md", false)
}

func TestShownOnTheLocalStore(t *testing.T) {
	m := localManager(t)
	if err := m.Write(fact("kestrel", kestrel)); err != nil {
		t.Fatal(err)
	}
	all, err := m.Recent(1)
	if err != nil || len(all) != 1 {
		t.Fatalf("%+v, %v", all, err)
	}
	got := all[0]
	if !m.Shown(context.Background(), got.ID) || m.Shown(context.Background(), "nope") {
		t.Error("shown says the wrong thing")
	}
	if err := m.Forget(WithEveryMemory(context.Background()), got.ID); err != nil {
		t.Fatal(err)
	}
	if m.Shown(context.Background(), got.ID) {
		t.Error("shown once forgotten")
	}
}

// The release before this one writes whole documents and knows nothing of what
// is queued or of sources. Going back to it and forward again loses nothing.
func TestWritesQueuedBeforeARollbackAreSentAfterIt(t *testing.T) {
	r := newOutRig(t)
	e := fact("kestrel", "Kestrel is the billing service.")
	e.Source = chatSource("A")
	if _, err := r.m.Save(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.st.set(func() { r.st.down = true })
	r.save("kestrel", kestrel)
	r.pass()
	// The older release, for a day.
	r.st.set(func() {
		r.st.down = false
		r.st.files[kpath] += "\n\n## Kestrel owner\n\nKestrel has a new owner."
	})
	r.clock.advance(24 * time.Hour)
	r.restart(true)
	r.settle()
	for _, want := range []string{"Kestrel is the billing service.", kestrel, "Kestrel has a new owner."} {
		if n := r.stored(want); n != 1 {
			t.Errorf("%q is there %d times: %q", want, n, r.st.doc(kpath))
		}
	}
	// What it wrote says nothing of where it came from, so it is the operator's.
	r.m.scopes = ScopesOn
	got, err := r.m.Recall(context.Background(), Query{Text: "Kestrel", TopK: 5}, chatSource("A").Asker())
	if err != nil || len(got.Results) != 1 || got.Results[0].Entry.Content != "Kestrel is the billing service." {
		t.Errorf("the chat is told %+v, %v", got, err)
	}
}

// What the store will not take is kept here and can be read, but it is not in
// memory: who waits to be told so must not be.
func TestWhatTheStoreRefusedIsNotShown(t *testing.T) {
	ctx := context.Background()
	r := newOutRig(t)
	r.st.refuse = func(c string) int {
		if strings.Contains(c, "unacceptable") {
			return http.StatusUnprocessableEntity
		}
		return 0
	}
	good := r.save("kestrel", kestrel)
	bad := r.save("kestrel", "Something unacceptable about Kestrel.")
	alone := r.save("osprey", "Something unacceptable about Osprey.")
	r.settle()
	for handle, want := range map[string]bool{good.ID: true, kpath: true, bad.ID: false, alone.ID: false, "facts/context/osprey.md": false} {
		if got := r.m.Shown(ctx, handle); got != want {
			t.Errorf("%s: shown = %v", handle, got)
		}
	}
}
