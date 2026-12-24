package memory

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Facts on their way to GitLoom. A change of value is two documents: the new
// one, and the old one with its end. The one thing that must never happen is
// that one of them is lost.

type factsRig struct{ *outRig }

func newFactsRig(t *testing.T) factsRig {
	r := factsRig{newOutRig(t)}
	r.back()
	return r
}

// back is the daemon coming back over the same database, with the rules on and
// the outbox's own switch unset.
func (r factsRig) back() {
	r.restart(false)
	r.m.scopes = ScopesOn
	r.m.facts = &facts{FactsConfig: FactsConfig{Mode: FactsTold, People: newOffice(), Now: r.clock.now}, db: r.db, log: zap.NewNop(), spaces: map[string]*space{}}
}

func (r factsRig) message(by string, c ...Claim) Said {
	room := rooms["team"]
	return Said{Source: ChatSource("chat", "acct", "team", by, fmt.Sprint(by, r.clock.now().UnixNano()), r.clock.now()), Name: by, Place: "team", Room: &room, Claims: c}
}

func (r factsRig) learn(s Said) {
	r.t.Helper()
	if err := r.m.Learn(context.Background(), s); err != nil {
		r.t.Fatal(err)
	}
}

func (r factsRig) ask() string {
	r.t.Helper()
	got, err := r.m.Recall(context.Background(), Query{Text: which, TopK: 6}, direct("cy"))
	if err != nil {
		r.t.Fatal(err)
	}
	var out []string
	for _, x := range got.Results {
		out = append(out, x.Entry.Content)
	}
	return strings.Join(out, "\n")
}

// files are the store's documents about the host, by the value they hold.
func (r factsRig) files() map[string]string {
	out := map[string]string{}
	r.st.set(func() {
		for p, c := range r.st.files {
			if !IsFactPath(p) {
				continue
			}
			for _, v := range []string{"alder", "birch", "cedar"} {
				if strings.Contains(c, v) {
					out[v] += c
				}
			}
		}
	})
	return out
}

// moved is a value that changed: alder, then birch.
func (r factsRig) moved(t *testing.T) {
	t.Helper()
	if err := lines(r.ask(), 1, "The staging host of Kite is birch. [since", "Earlier, no longer so: alder"); err != nil {
		t.Errorf("recall: %v", err)
	}
}

func (r factsRig) movedInStore(t *testing.T) {
	t.Helper()
	f := r.files()
	if len(f) != 2 || f["birch"] != "The staging host of Kite is birch." || !strings.HasPrefix(f["alder"], "Earlier, until ") || strings.Count(f["alder"], "alder") != 1 {
		t.Errorf("the store has %q", f)
	}
}

func (r factsRig) alderInStore() {
	r.learn(r.message("ana", host("alder", KindStated)))
	r.settle()
	r.clock.advance(10 * day)
}

func TestAChangeIsTwoDocumentsAndOneTransaction(t *testing.T) {
	r := newFactsRig(t)
	r.alderInStore()
	r.st.set(func() { r.st.down, r.st.posts = true, nil })
	r.learn(r.message("bo", host("birch", KindChanged)))
	r.pass()
	r.moved(t) // from here, while the store is down
	if rows, _ := r.db.UnsavedMemory("test-ns"); len(rows) != 2 {
		t.Fatalf("%d rows in the outbox, want both documents", len(rows))
	}
	r.st.set(func() { r.st.down = false })
	r.clock.advance(time.Hour)
	r.settle()
	r.moved(t)
	r.movedInStore(t)
	r.st.set(func() {
		if len(r.st.posts) < 2 || !strings.Contains(r.st.last[r.st.posts[0]].Content, "birch") {
			t.Errorf("sent %v: what is so must go before the end of what was", r.st.posts)
		}
		var now, was string
		for p, d := range r.st.last {
			if strings.HasPrefix(d.Content, "Earlier") {
				was = p
				if d.Confidence > 0.4 || d.Confidence == 0 {
					t.Errorf("what was has confidence %v", d.Confidence)
				}
			} else {
				now = p
			}
		}
		if r.st.last[now].Supersedes != was || was == "" {
			t.Errorf("%s supersedes %q, want %q", now, r.st.last[now].Supersedes, was)
		}
	})
	r.st.set(func() { r.st.posts = nil })
	r.learn(r.message("cy", host("birch", KindRecalled)))
	r.settle()
	if r.st.sent() != 0 {
		t.Errorf("said again, and %d documents were written", r.st.sent())
	}
}

// The daemon dies at every step between hearing of the change and both
// documents being in the store.
func TestACrashAtAnyStepOfAChange(t *testing.T) {
	steps := map[string]func(r factsRig){
		"both queued, none sent": func(r factsRig) {},
		"the new one sent, not yet applied": func(r factsRig) {
			r.st.set(func() { r.st.held = true })
			r.one()
		},
		"the new one applied, that not recorded": func(r factsRig) {
			rows, _ := r.db.UnsavedMemory("test-ns")
			r.one()
			if err := r.db.UpdateMemoryOutbox(rows...); err != nil {
				r.t.Fatal(err)
			}
		},
		"the new one lost on the way": func(r factsRig) { r.st.set(func() { r.st.lose = 1 }); r.one() },
		"both lost on the way":        func(r factsRig) { r.st.set(func() { r.st.lose = 2 }); r.pass() },
		"both applied, that not recorded": func(r factsRig) {
			rows, _ := r.db.UnsavedMemory("test-ns")
			r.pass()
			if err := r.db.UpdateMemoryOutbox(rows...); err != nil {
				r.t.Fatal(err)
			}
		},
	}
	for name, step := range steps {
		t.Run(name, func(t *testing.T) {
			r := newFactsRig(t)
			r.t = t
			r.alderInStore()
			s := r.message("bo", host("birch", KindChanged))
			r.learn(s)
			step(r)
			r.back()
			r.moved(t)
			if f := r.files(); f["alder"] == "" {
				t.Errorf("the store lost the old value before it had its end: %q", f)
			}
			r.learn(s) // the chat's cursor did not move, so it is read again
			r.moved(t)
			r.st.apply()
			r.st.set(func() { r.st.held = false })
			r.settle()
			r.moved(t)
			r.movedInStore(t)
		})
	}
}

// one lets a single post out.
func (r factsRig) one() {
	r.o.posts = []time.Time{r.clock.now()}
	r.pass()
	if n := len(r.o.posts); n != 2 {
		r.t.Fatalf("%d posts", n-1)
	}
}

// Each write of the transaction fails in turn. The old value stays as it was,
// and the message can be read again.
func TestAChangeIsStoredWholeOrNotAtAll(t *testing.T) {
	for table, when := range map[string]string{
		"memory_tellings": "1", "memory_names": "NEW.kind = 'version'",
		"memory_values": "NEW.entry LIKE '%Earlier%'", "memory_values ": "NEW.entry NOT LIKE '%Earlier%'",
		"memory_outbox": "NEW.entry LIKE '%Earlier%'", "memory_outbox ": "NEW.entry NOT LIKE '%Earlier%'",
	} {
		t.Run(table+when, func(t *testing.T) {
			r := newFactsRig(t)
			r.t = t
			r.alderInStore()
			was := r.files()
			if _, err := r.db.DB().Exec(`CREATE TRIGGER broken BEFORE INSERT ON ` + table + ` WHEN ` + when + ` BEGIN SELECT RAISE(ABORT, 'broken'); END`); err != nil {
				t.Fatal(err)
			}
			s := r.message("bo", host("birch", KindChanged))
			if err := r.m.Learn(context.Background(), s); err == nil || !strings.Contains(err.Error(), "broken") {
				t.Fatalf("Learn: %v", err)
			}
			for range 2 { // in this process, and in the next
				if got := r.ask(); !strings.HasPrefix(got, "The staging host of Kite is alder") || strings.Contains(got, "birch") {
					t.Errorf("after the failure: %q", got)
				}
				if rows, _ := r.db.UnsavedMemory("test-ns"); len(rows) != 0 {
					t.Errorf("half a change is on its way: %+v", rows)
				}
				r.back()
			}
			if _, err := r.db.DB().Exec(`DROP TRIGGER broken`); err != nil {
				t.Fatal(err)
			}
			if now := r.files(); now["alder"] != was["alder"] {
				t.Errorf("the store has %q", now)
			}
			r.learn(s)
			r.settle()
			r.moved(t)
			r.movedInStore(t)
		})
	}
}

func TestAFullDiskLosesNoFact(t *testing.T) {
	r := newFactsRig(t)
	r.alderInStore()
	free := fillDisk(t, r.db)
	c := host("birch", KindChanged)
	c.Text += strings.Repeat(" It has one more detail.", 400)
	s := r.message("bo", c)
	if err := r.m.Learn(context.Background(), s); err == nil {
		t.Fatal("nothing could hold the fact, and Learn reported success")
	}
	if err := hasAll(r.ask(), "alder"); err != nil {
		t.Error(err)
	}
	free()
	r.learn(s)
	r.settle()
	if err := hasAll(r.ask(), "birch", "Earlier, no longer so: alder"); err != nil {
		t.Error(err)
	}
}

func TestThreeValuesBeforeAnyIsSent(t *testing.T) {
	r := newFactsRig(t)
	r.st.set(func() { r.st.down = true })
	r.learn(r.message("ana", host("alder", KindStated)))
	r.clock.advance(10 * day)
	r.learn(r.message("bo", host("birch", KindChanged)))
	r.clock.advance(10 * day)
	r.learn(r.message("cy", host("cedar", KindChanged)))
	r.st.set(func() { r.st.down = false })
	r.clock.advance(time.Hour)
	r.settle()
	f := r.files()
	if len(f) != 3 || f["cedar"] != "The staging host of Kite is cedar." || !strings.HasPrefix(f["birch"], "Earlier") || !strings.HasPrefix(f["alder"], "Earlier") {
		t.Errorf("the store has %q", f)
	}
	r.st.set(func() {
		if len(r.st.last) != 3 || len(r.st.posts) != 3 {
			t.Errorf("%d documents in %d posts: what was never sent needs no post of its own", len(r.st.last), len(r.st.posts))
		}
	})
}

func TestAnEditOnItsWayOut(t *testing.T) {
	for _, sent := range []bool{true, false} {
		r := newFactsRig(t)
		r.alderInStore()
		s := r.message("bo", host("birch", KindChanged))
		r.learn(s)
		if sent {
			r.settle()
		}
		r.clock.advance(time.Minute)
		s.Claims = []Claim{host("cedar", KindChanged)}
		r.learn(s)
		r.back()
		r.settle()
		f := r.files()
		if f["birch"] != "" || f["cedar"] != "The staging host of Kite is cedar." || !strings.HasPrefix(f["alder"], "Earlier") {
			t.Errorf("sent %v, edited: the store has %q", sent, f)
		}
		if err := r.m.Unsay(context.Background(), s.Source); err != nil {
			t.Fatal(err)
		}
		r.settle()
		if f = r.files(); len(f) != 1 || f["alder"] != "The staging host of Kite is alder." {
			t.Errorf("sent %v, deleted: the store has %q", sent, f)
		}
	}
}

// A longer absence has the same document with a later end; its words say
// nothing of that.
func TestALaterEndReachesTheStore(t *testing.T) {
	r := newFactsRig(t)
	c := Claim{About: "Bo Lind", What: "leave", Value: "on leave", Text: "Bo Lind is on leave.", Kind: KindStated, Until: r.clock.now().Add(5 * day)}
	r.learn(r.message("bo", c))
	r.settle()
	r.st.set(func() { r.st.posts = nil })
	c.Until = r.clock.now().Add(15 * day)
	r.learn(r.message("bo", c))
	r.settle()
	r.st.set(func() {
		if len(r.st.posts) == 0 {
			t.Fatal("the later end was not sent")
		}
		if d := r.st.last[r.st.posts[0]]; d.TTL != "16d" && d.TTL != "15d" {
			t.Errorf("it is kept for %q", d.TTL)
		}
	})
}

// The store took a value and never its end. Its message is deleted: the value
// must leave the store, and the queue.
func TestADeletedFactLeavesWhateverWasRefused(t *testing.T) {
	r := newFactsRig(t)
	first := r.message("ana", host("alder", KindStated))
	r.learn(first)
	r.settle()
	r.clock.advance(10 * day)
	r.st.set(func() {
		r.st.refuse = func(c string) int {
			if strings.HasPrefix(c, "Earlier") {
				return http.StatusUnprocessableEntity
			}
			return 0
		}
	})
	r.learn(r.message("bo", host("birch", KindChanged)))
	r.minutes(30)
	if f := r.files(); !strings.HasPrefix(f["alder"], "The staging host") {
		t.Fatalf("the store has %q; the test needs the end refused", f)
	}
	if err := r.m.Unsay(context.Background(), first.Source); err != nil {
		t.Fatal(err)
	}
	r.minutes(30)
	if f := r.files(); len(f) != 1 || f["birch"] == "" {
		t.Errorf("the store has %q", f)
	}
	var left int
	if err := r.db.DB().QueryRow(`SELECT COUNT(*) FROM memory_outbox WHERE status NOT IN ('saved', 'settled') AND entry LIKE '%alder%'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d rows still hold it, %v", left, err)
	}
}

// Two changes within a day: what is so goes first all the same.
func TestTheEndGoesLastWithinADayToo(t *testing.T) {
	r := newFactsRig(t)
	r.learn(r.message("ana", host("alder", KindStated)))
	r.settle()
	r.st.set(func() { r.st.posts = nil })
	r.clock.advance(time.Hour)
	r.learn(r.message("bo", host("birch", KindChanged)))
	r.settle()
	r.st.set(func() {
		if len(r.st.posts) < 2 || !strings.Contains(r.st.last[r.st.posts[0]].Content, "is birch") {
			t.Errorf("sent %v", r.st.posts)
		}
	})
}

func TestARefusedFactIsStillKnown(t *testing.T) {
	r := newFactsRig(t)
	r.alderInStore()
	r.st.set(func() {
		r.st.refuse = func(c string) int {
			if strings.Contains(c, "birch") {
				return http.StatusUnprocessableEntity
			}
			return 0
		}
	})
	r.learn(r.message("bo", host("birch", KindChanged)))
	r.minutes(30)
	r.moved(t)
	r.back()
	r.moved(t)
}

// The vocabulary was measured to find nothing more: a nickname stays here, and
// one that stands for two things is not used.
func TestANicknameStaysHere(t *testing.T) {
	r := newFactsRig(t)
	called := func(what, name string) Claim {
		return Claim{About: what, What: "nickname", Value: name, Text: what + " is called " + name + ".", Kind: KindNickname}
	}
	r.learn(r.message("ana", host("alder", KindStated), called("Kite", "the flyer")))
	r.settle()
	ask := func(who Asker) string {
		got, err := r.m.Recall(context.Background(), Query{Text: "the flyer staging", TopK: 6}, who)
		if err != nil || len(got.Results) == 0 {
			return ""
		}
		return got.Results[0].Entry.Content
	}
	if err := hasAll(ask(direct("cy")), "alder"); err != nil {
		t.Error(err)
	}
	r.st.set(func() {
		if len(r.st.last) != 1 {
			t.Errorf("%d documents", len(r.st.last))
		}
	})
	sp := &space{names: []store.NameRow{{Kind: nameNickname, Name: "the flyer", Means: "Kite"}, {Kind: nameNickname, Name: "the flyer", Means: "Osprey"}, {Kind: nameNickname, Name: "bird", Means: "Osprey"}}}
	if got := sp.withNames("the flyer and the bird"); got != "the flyer and the bird Osprey" {
		t.Errorf("with names: %q", got)
	}
}

// What was decided late ends as if it had been decided at once: in the store
// too, where the value was filed under a question of its own meanwhile.
func TestADecisionMadeLateMovesTheDocuments(t *testing.T) {
	r := newFactsRig(t)
	r.alderInStore()
	d := &moody{Reconciler: sameWords{"host"}, away: true}
	r.m.reconcile = d
	s := r.message("bo", Claim{About: "Kite", What: "test server", Value: "birch", Text: "The staging host of Kite is birch.", Kind: KindChanged})
	r.learn(s)
	r.settle()
	if err := hasAll(r.ask(), unsettled+"The staging host of Kite is birch.", "is alder"); err != nil {
		t.Error(err)
	}
	r.learn(s) // read again, it is still open
	if n, _, _ := r.m.Unsettled(); n != 1 {
		t.Errorf("%d facts wait after the message was read again", n)
	}
	d.away = false
	r.clock.advance(time.Hour)
	if err := r.m.SettleFacts(context.Background()); err != nil {
		t.Fatal(err)
	}
	r.settle()
	r.moved(t)
	r.movedInStore(t)
	if n, _, _ := r.m.Unsettled(); n != 0 {
		t.Errorf("%d facts still wait", n)
	}
}

// The rules send through the outbox with its switch unset, and other writes go
// as they did.
func TestTheFactoryStartsTheSenderForFacts(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_OUTBOX", "")
	for _, before := range []bool{true, false} {
		r := newOutRig(t)
		f := NewFactory(t.TempDir(), r.db, zap.NewNop())
		use := func() { f.UseFacts(FactsConfig{Mode: FactsTold, People: newOffice()}) }
		if before {
			use()
		}
		f.UseGitLoom(GitLoomConfig{APIKey: "k", BaseURL: r.url, Namespace: "test-ns", PrimaryLocal: "test-ns"})
		if !before {
			use()
		}
		m := f.For("test", "test-ns")
		value := map[bool]string{true: "alder", false: "birch"}[before]
		room := rooms["team"]
		if err := m.Learn(context.Background(), Said{Source: ChatSource("chat", "acct", "team", "ana", value, time.Now()), Room: &room, Claims: []Claim{host(value, KindChanged)}}); err != nil {
			t.Fatal(err)
		}
		if got, err := m.Save(context.Background(), fact("kestrel", kestrel)); err != nil || got.State == SaveQueued {
			t.Errorf("another write: %+v, %v", got, err)
		}
		for i := 0; ; i++ {
			if (factsRig{r}).files()[value] != "" {
				break
			}
			if i == 100 {
				t.Fatalf("facts turned on first %v: nothing sent", before)
			}
			time.Sleep(50 * time.Millisecond)
		}
		f.StopAll()
	}
}
