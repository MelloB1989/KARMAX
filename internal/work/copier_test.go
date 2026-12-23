package work_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
)

type copyRig struct {
	t   testing.TB
	st  *store.Store
	e   *work.Engine
	c   *worktest.Clock
	srv *worktest.StateServer
	cp  *work.Copier
}

func newRig(t testing.TB) *copyRig {
	r := &copyRig{t: t, st: worktest.Store(t, ":memory:"), c: worktest.NewClock()}
	r.srv = worktest.NewStateServer(t, r.c.Now)
	r.restart()
	return r
}

func (r *copyRig) client() work.StateClient {
	return work.NewStateClient(r.srv.URL, worktest.StateNamespace, worktest.StateKey)
}

// restart is a new process on the same database.
func (r *copyRig) restart() {
	r.e = worktest.Open(r.t, r.st, r.c)
	r.cp = work.NewCopier(r.e, r.client())
}

func (r *copyRig) step() {
	r.t.Helper()
	for {
		more, err := r.cp.Step(ctx)
		if err != nil {
			r.t.Fatal(err)
		}
		if !more {
			return
		}
	}
}

// same fails unless GitLoom has exactly what KARMAX has.
func (r *copyRig) same() {
	r.t.Helper()
	rows := r.srv.Rows()
	n := 0
	if err := r.st.WorkRead(func(t *store.WorkTx) error {
		ours, err := t.StateRows("", 10000)
		for _, o := range ours {
			n++
			got, ok := rows[o.Key]
			if !ok {
				return fmt.Errorf("%s is not in GitLoom (%s)", o.Key, o.Status)
			}
			if string(got.Value) != o.Value || got.Version != o.Version || o.Status != store.StateSent {
				return fmt.Errorf("%s differs: %s v%d here, v%d there\n%s\n%s", o.Key, o.Status, o.Version, got.Version, o.Value, got.Value)
			}
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	if n != len(rows) || n == 0 {
		r.t.Fatalf("%d rows here, %d there", n, len(rows))
	}
}

// busy makes a change of every kind that is copied.
func (r *copyRig) busy() work.Item {
	r.t.Helper()
	must(r.e.SetMapping(ctx, work.OwnerKey("github.com", "some-org"), "alpha"))(r.t)
	it := attachOrCreate(r.t, r.e, prNotice("n1", "l1", "some-org/app", 1)).Item
	must(r.e.AddNote(ctx, work.Note{Item: it.ID, Text: "a note", ExpiresAt: r.c.Now().Add(48 * time.Hour).Unix()}))(r.t)
	must(r.e.Heartbeat(ctx, work.Beat{Session: "desk", Kind: work.Operator, Directory: "/home/op/x"}))(r.t)
	return must(r.e.Claim(ctx, work.Claim{Item: it.ID, By: operator}))(r.t).Item
}

func TestEverythingIsCopied(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	it := r.busy()
	r.step()
	r.same()
	got, ok := r.srv.Rows()["alpha/item/"+it.ID]
	var there work.Item
	if err := json.Unmarshal(got.Value, &there); !ok || err != nil || there.Rev != it.Rev || there.Owner.Kind != work.Operator {
		t.Fatalf("%v %+v", err, there)
	}
	if got.ExpiresAt != nil || got.PurgeAfter != nil {
		t.Fatal("an open item expires")
	}
	puts := r.srv.Puts()
	r.step()
	if r.srv.Puts() != puts {
		t.Fatal("sent again with nothing changed")
	}
	must(r.e.Finish(ctx, work.Finish{Item: it.ID, By: operator, Outcome: "shipped"}))(t)
	must(r.e.StartFold(ctx, it.ID))(t)
	must(r.e.FinishFold(ctx, it.ID))(t)
	r.step()
	r.same()
	for k, row := range r.srv.Rows() {
		if (strings.Contains(k, "/item/") || strings.Contains(k, "/ref/")) && row.PurgeAfter == nil {
			t.Fatalf("%s is never purged", k)
		}
	}
	if s := r.e.Status(); s.Pending != 0 || s.StuckSince != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestOnlyTheNewestRevisionIsSent(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	it := newItem(t, r.e, "e1")
	r.step()
	before := r.srv.Puts()
	for i := range 20 {
		s := fmt.Sprint("step ", i)
		must(r.e.Update(ctx, it.ID, operator, work.Change{NextStep: &s}))(t)
	}
	r.step()
	if n := r.srv.Puts() - before; n != 1 {
		t.Fatalf("%d writes for one row", n)
	}
	r.same()
}

func TestAnOutageDelaysAndLosesNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.step()
	r.srv.Down(true)
	it := r.busy()
	started := r.c.Now()
	var tries []time.Duration
	for r.c.Now().Sub(started) < 20*time.Minute {
		if _, err := r.cp.Step(ctx); err != nil {
			tries = append(tries, r.c.Now().Sub(started))
		}
		r.c.Add(time.Second)
	}
	for i, want := range []time.Duration{0, 2, 6, 14, 30, 62, 126, 254, 510, 810} {
		if i >= len(tries) || tries[i] != want*time.Second {
			t.Fatalf("tried at %v", tries)
		}
	}
	if s := r.e.Status(); s.StuckSince != started.Unix() || s.Pending == 0 {
		t.Fatalf("%+v", s)
	}
	if got := must(r.e.Get(ctx, it.ID))(t); got.Owner.Kind != work.Operator {
		t.Fatal("the outage reached the record")
	}
	r.srv.Down(false)
	r.c.Add(6 * time.Minute)
	r.step()
	r.c.Add(6 * time.Minute)
	r.step()
	r.same()
	if s := r.e.Status(); s.StuckSince != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestARowRefusedForGoodBlocksNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.step()
	bad := newItem(t, r.e, "bad")
	good := newItem(t, r.e, "good")
	r.srv.Refuse(func(key, _ string) (int, string) {
		if strings.HasSuffix(key, bad.ID) {
			return 422, "secret_in_value"
		}
		return 0, ""
	})
	r.step()
	if _, ok := r.srv.Rows()[good.Boundary+"/item/"+good.ID]; !ok {
		t.Fatal("the good row waited for the bad one")
	}
	s := r.e.Status()
	if s.Quarantined != 1 || s.Pending != 0 || len(s.Quarantine) != 1 || !strings.Contains(s.Quarantine[0], bad.ID) || !strings.Contains(s.Quarantine[0], "secret_in_value") {
		t.Fatalf("%+v", s)
	}
	// A later revision gets a fresh chance.
	r.srv.Refuse(nil)
	next := "try again"
	must(r.e.Update(ctx, bad.ID, operator, work.Change{NextStep: &next}))(t)
	r.step()
	r.same()
	if s := r.e.Status(); s.Quarantined != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestARefusedRowIsFilteredOnceMore(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	it := newItem(t, r.e, "e1")
	next := `use "hunter2" now`
	must(r.e.Update(ctx, it.ID, operator, work.Change{NextStep: &next}))(t)
	// The filter has learned a secret since the row was written.
	r.e = work.New(r.st, work.Options{Mode: work.On, Now: r.c.Now, Filter: func(s string) string { return strings.ReplaceAll(s, "hunter2", "[masked]") }})
	r.cp = work.NewCopier(r.e, r.client())
	r.srv.Refuse(func(_, value string) (int, string) {
		if strings.Contains(value, "hunter2") {
			return 422, "secret_in_value"
		}
		return 0, ""
	})
	r.step()
	r.same()
	if s := r.e.Status(); s.Quarantined != 0 {
		t.Fatalf("%+v", s)
	}
}

func TestAnOlderGitLoomIsAskedHourly(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.srv.Old(true)
	r.busy()
	r.step()
	if s := r.e.Status(); !s.CopyWaits || s.StuckSince != 0 {
		t.Fatalf("%+v", s)
	}
	r.srv.Old(false)
	r.c.Add(59 * time.Minute)
	r.step()
	if r.srv.Puts() != 0 {
		t.Fatal("asked again within the hour")
	}
	r.c.Add(2 * time.Minute)
	r.step()
	r.same()
	if r.e.Status().CopyWaits {
		t.Fatal("still waiting")
	}
}

func TestAfterARestoreOrALostDatabaseTheLaterCopyWins(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	it := r.busy()
	r.step()
	backup := r.srv.Rows()
	next := "after the backup"
	it = must(r.e.Update(ctx, it.ID, operator, work.Change{NextStep: &next}))(t)
	r.step()

	t.Run("GitLoom restored from a backup", func(t *testing.T) {
		r.srv.SetRows(backup)
		r.restart()
		r.step()
		r.same()
	})
	t.Run("GitLoom emptied", func(t *testing.T) {
		r.srv.SetRows(nil)
		r.restart()
		r.step()
		r.same()
	})
	t.Run("KARMAX's database lost", func(t *testing.T) {
		lost := &copyRig{t: t, st: worktest.Store(t, ":memory:"), c: r.c, srv: r.srv}
		lost.restart()
		lost.step()
		lost.same()
		if got := must(lost.e.Get(ctx, it.ID))(t); got.NextStep != next || got.Owner.Kind != work.Operator {
			t.Fatalf("%+v", got)
		}
		if n := must(lost.e.Notes(ctx, work.NoteQuery{Item: it.ID}))(t); len(n) != 1 {
			t.Fatalf("%+v", n)
		}
		if m := must(lost.e.Mappings(ctx))(t); len(m) != 1 || m[0].Boundary != "alpha" {
			t.Fatalf("%+v", m)
		}
		if p := must(lost.e.Attach(ctx, prNotice("later", "l9", "some-org/app", 1)))(t); p.Item.ID != it.ID {
			t.Fatalf("the PR started again: %+v", p)
		}
		lost.step()
		lost.same()
	})
	t.Run("KARMAX restored from a backup", func(t *testing.T) {
		// The tables go back a revision while GitLoom keeps the later one.
		old := backup["alpha/item/"+it.ID]
		if err := r.st.WorkTx(func(tx *store.WorkTx) error {
			var was work.Item
			if err := json.Unmarshal(old.Value, &was); err != nil {
				return err
			}
			row, _, err := tx.Item(it.ID)
			if err != nil {
				return err
			}
			now := row.Rev
			row.Rev, row.Doc = was.Rev, string(old.Value)
			if err := tx.PutItem(row, now); err != nil {
				return err
			}
			o, _, err := tx.State(old.Key)
			o.Rev, o.Value, o.WriteID, o.Version = was.Rev, string(old.Value), was.WriteID, old.Version
			if err != nil {
				return err
			}
			return tx.PutState(o)
		}); err != nil {
			t.Fatal(err)
		}
		r.srv.SetRows(func() map[string]worktest.StateRow {
			rows := r.srv.Rows()
			row := rows[old.Key]
			b, _ := json.Marshal(it)
			row.Value = b
			rows[old.Key] = row
			return rows
		}())
		r.restart()
		r.step()
		r.same()
		if got := must(r.e.Get(ctx, it.ID))(t); got.NextStep != next {
			t.Fatalf("the restored copy won: %+v", got)
		}
	})
}

func TestARowGitLoomPurgedIsCreatedAgain(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	it := newItem(t, r.e, "e1")
	r.step()
	r.srv.SetRows(nil)
	next := "still going"
	must(r.e.Update(ctx, it.ID, operator, work.Change{NextStep: &next}))(t)
	r.step()
	if _, ok := r.srv.Rows()[it.Boundary+"/item/"+it.ID]; !ok {
		t.Fatal("lost")
	}
}

// crashing is a GitLoom that the process dies while talking to.
type crashing struct {
	work.StateClient
	left  int
	after bool // the write arrives before the process dies
}

var errCrash = errors.New("crash")

func (c *crashing) die() bool { c.left--; return c.left == 0 }

func (c *crashing) Put(ctx context.Context, key string, v int64, p work.StatePut) (int64, error) {
	if c.die() {
		if c.after {
			if _, err := c.StateClient.Put(ctx, key, v, p); err != nil {
				panic(err)
			}
		}
		panic(errCrash)
	}
	return c.StateClient.Put(ctx, key, v, p)
}

func (c *crashing) List(ctx context.Context, prefix, after string, limit int) ([]work.StateRemote, string, error) {
	if c.die() {
		panic(errCrash)
	}
	return c.StateClient.List(ctx, prefix, after, limit)
}

func TestACrashAtEveryStepOfACopyLosesNothing(t *testing.T) {
	t.Parallel()
	for _, after := range []bool{false, true} {
		for n := 1; ; n++ {
			r := newRig(t)
			it := r.busy()
			r.step()
			next := "changed"
			must(r.e.Update(ctx, it.ID, operator, work.Change{NextStep: &next}))(t)
			must(r.e.Create(ctx, inChat("second", "x"), nil))(t)
			c := &crashing{StateClient: r.client(), left: n, after: after}
			crashed := func() (crashed bool) {
				defer func() {
					if p := recover(); p != nil {
						if p != errCrash {
							panic(p)
						}
						crashed = true
					}
				}()
				if _, err := work.NewCopier(r.e, c).Step(ctx); err != nil {
					t.Fatal(err)
				}
				return
			}()
			// Work goes on before the copier is back.
			last := "after the crash"
			r.restart()
			must(r.e.Update(ctx, it.ID, operator, work.Change{NextStep: &last}))(t)
			r.step()
			r.same()
			if got := must(r.e.Get(ctx, it.ID))(t); got.NextStep != last {
				t.Fatalf("crash %d: %+v", n, got)
			}
			if !crashed {
				if n < 4 {
					t.Fatalf("only %d places to crash", n)
				}
				break
			}
		}
	}
}

// The change and its copy are one write: when the copy cannot be queued, the
// change did not happen either.
func TestAChangeAndItsCopyAreOneWrite(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	it := newItem(t, r.e, "e1")
	if _, err := r.st.DB().Exec(`CREATE TRIGGER broken BEFORE INSERT ON state_outbox BEGIN SELECT RAISE(ABORT, 'broken'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.e.Claim(ctx, work.Claim{Item: it.ID, By: operator}); err == nil {
		t.Fatal("claimed without a copy")
	}
	if got := must(r.e.Get(ctx, it.ID))(t); got.Owner.Kind != "" || got.Rev != it.Rev {
		t.Fatalf("half written: %+v", got)
	}
}

func TestAnAnswerThatGotLostIsNotAConflict(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.step()
	newItem(t, r.e, "e1")
	lost := map[string]bool{}
	r.srv.Lose(func(k string) bool { first := !lost[k]; lost[k] = true; return first })
	for range 10 {
		_, _ = r.cp.Step(ctx)
		r.c.Add(10 * time.Second)
	}
	r.same()
	for k, row := range r.srv.Rows() {
		if row.Version != 1 {
			t.Fatalf("%s was written %d times", k, row.Version)
		}
	}
}

func TestSwitchingOffFlushesFirst(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.busy()
	off := work.New(r.st, work.Options{Now: r.c.Now})
	work.NewCopier(off, r.client()).Run(ctx)
	r.same()
}

func TestNothingWaitsForGitLoom(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	hang, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	entered := make(chan struct{})
	go func() {
		defer close(done)
		work.NewCopier(r.e, hanging{hang, entered}).Run(hang)
	}()
	<-entered
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		it := newItem(t, r.e, "e1")
		must(r.e.Claim(ctx, work.Claim{Item: it.ID, By: operator}))(t)
		must(r.e.List(ctx, work.Query{}))(t)
	}()
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Error("a change waited for GitLoom")
	}
	stop()
	<-done
}

type hanging struct {
	until   context.Context
	entered chan struct{}
}

func (h hanging) Put(context.Context, string, int64, work.StatePut) (int64, error) {
	<-h.until.Done()
	return 0, h.until.Err()
}

func (h hanging) List(context.Context, string, string, int) ([]work.StateRemote, string, error) {
	close(h.entered)
	<-h.until.Done()
	return nil, "", h.until.Err()
}
