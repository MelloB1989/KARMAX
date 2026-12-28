package daemon

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// closeDesk is fakeDesk that is also a leadCloser; each call notes what fleetd had done by then.
type closeDesk struct {
	*fakeDesk
	f                           *Fleet
	mu                          sync.Mutex
	calls, ended                []string // calls: "screen lead-shop closed token=gone", "transcript <sid> closed token=gone", "end lead-shop"
	busy, resumable             bool
	endErr                      error             // End fails with it while set
	copyErr                     error             // CopyTranscript fails with it while set, after writing
	lookErr                     error             // Resumable cannot look while set
	unseen                      bool              // List cannot see what runs
	createErr                   error             // Create fails with it while set
	dead                        bool              // the desk has lead-shop's record but could not bring it back
	atList                      func()            // called at each List, before it answers
	transcripts                 map[string]string // by session, before transcript
	orphan                      bool              // List leaves the sessions out, as a desk.json that lost them; tmux still runs them
	session, transcript, screen string
}

// The real desk is a leadCloser: without this, a drifted signature would close projects and leave their leads running.
var _ leadCloser = (*desk.Manager)(nil)

func (d *closeDesk) List(context.Context, int) (fleetapi.DeskList, error) {
	d.mu.Lock()
	at := d.atList
	d.mu.Unlock()
	if at != nil {
		at()
	}
	d.fakeDesk.mu.Lock()
	defer d.fakeDesk.mu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	var l fleetapi.DeskList
	for i, c := range d.created {
		if !d.orphan && !slices.Contains(d.ended, c.Name) {
			l.Sessions = slices.DeleteFunc(l.Sessions, func(s fleetapi.DeskSession) bool { return s.Name == c.Name })
			l.Sessions = append(l.Sessions, fleetapi.DeskSession{Name: c.Name, Running: true, Created: t0.Add(time.Duration(i) * time.Second), Claude: d.session, Busy: d.busy, Unseen: d.unseen, Dir: c.Dir, Label: c.Label})
			if s := &l.Sessions[len(l.Sessions)-1]; d.dead && c.Name == "lead-shop" {
				s.Running, s.Error = false, "not restored: no pty"
			}
		}
	}
	return l, nil
}

func (d *closeDesk) Create(ctx context.Context, c fleetapi.DeskCreate) (fleetapi.DeskSession, error) {
	d.mu.Lock()
	if err := d.createErr; err != nil {
		d.mu.Unlock()
		return fleetapi.DeskSession{}, err
	}
	d.ended = slices.DeleteFunc(d.ended, func(n string) bool { return n == c.Name })
	d.dead = d.dead && c.Name != "lead-shop"
	d.mu.Unlock()
	return d.fakeDesk.Create(ctx, c)
}

// state is what fleetd had done when the desk was called.
func (d *closeDesk) state() string {
	p, _ := d.f.db.Project("shop")
	tok := "kept"
	if _, err := os.Stat(filepath.Join(d.f.leadsDir(), "shop.token")); errors.Is(err, os.ErrNotExist) {
		tok = "gone"
	}
	return p.State + " token=" + tok
}

func (d *closeDesk) Screen(_ context.Context, name string, _ int) (string, error) {
	st := d.state()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "screen "+name+" "+st)
	return d.screen, nil
}

func (d *closeDesk) CopyTranscript(_ context.Context, _, id string, w io.Writer) error {
	st := d.state()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "transcript "+id+" "+st)
	if t, ok := d.transcripts[id]; ok && t != "" {
		_, err := io.WriteString(w, t)
		return err
	} else if ok || d.transcript == "" {
		return os.ErrNotExist
	}
	if _, err := io.WriteString(w, d.transcript); err != nil {
		return err
	}
	return d.copyErr // after a part of it, as a full disk
}

func (d *closeDesk) Resumable(_, id string) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.resumable && id == d.session, d.lookErr
}

func (d *closeDesk) End(_ context.Context, name string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "end "+name)
	if d.endErr != nil {
		return d.endErr
	}
	if slices.Contains(d.ended, name) {
		return desk.ErrNoSession
	}
	d.ended = append(d.ended, name)
	return nil
}

func (d *closeDesk) Running(_ context.Context, name string) bool {
	d.fakeDesk.mu.Lock()
	defer d.fakeDesk.mu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.ContainsFunc(d.created, func(c fleetapi.DeskCreate) bool { return c.Name == name }) && !slices.Contains(d.ended, name) && !(d.dead && name == "lead-shop")
}

func (d *closeDesk) endedNames() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.ended)
}

func (d *closeDesk) callList() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

// doneShop is shop added at t0 on a closeDesk, every fleet task closed, cart and checkout merged, m1 done.
func doneShop(t *testing.T) (*Fleet, *closeDesk, *fakeRepo) {
	t.Helper()
	f, _, fd, repo := projectFleet(t, shopPlan)
	withSkills(t, f)
	d := &closeDesk{fakeDesk: fd, f: f}
	f.SetLeadDesk(d)
	if _, err := f.AddProject(context.Background(), fleetapi.ProjectAdd{ID: "shop", Repo: "shop"}, t0); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	ts, err := f.db.Tasks(true, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, ft := range ts {
		if err := f.db.CloseTask(ft.ID, t0, "done", "", ""); err != nil {
			t.Fatal(err)
		}
	}
	merge(t, f, "cart", t0)
	merge(t, f, "checkout", t0)
	if err := f.db.SetMilestoneState("shop", "m1", ledger.MilestoneDone, t0); err != nil {
		t.Fatal(err)
	}
	return f, d, repo
}

const sid = "0b5e7c1a-1111-4222-8333-944455556666"

// readFile is a file's text, failing the test when it cannot be read.
func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const doneTranscript = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"All merged.\nDone here."}]}}` + "\n"

// closedDoneShop is doneShop closed by hand at t1, the lead's session sid.
func closedDoneShop(t *testing.T) (*Fleet, *closeDesk, string) {
	t.Helper()
	f, d, _ := doneShop(t)
	d.session, d.screen, d.transcript = sid, "\x1b[1mlead-shop\x1b[0m idle", doneTranscript
	old := strings.TrimSpace(readFile(t, filepath.Join(f.leadsDir(), "shop.token")))
	p, _ := f.db.Project("shop")
	if err := f.closeNow(context.Background(), *p, t1); err != nil {
		t.Fatal(err)
	}
	return f, d, old
}

func TestClosingRunsItsStepsInOrder(t *testing.T) {
	t.Parallel()
	f, d, old := closedDoneShop(t)
	want := []string{"screen lead-shop closed token=gone", "transcript " + sid + " closed token=gone", "end lead-shop"}
	if got := d.callList(); !slices.Equal(got, want) {
		t.Fatalf("calls %q", got)
	}
	p, _ := f.db.Project("shop")
	a, _ := f.db.LeadArchiveOf("shop")
	kept := filepath.Join(f.cfg.StateDir, "lead-archive", "shop", strconv.FormatInt(t1.Unix(), 10))
	if p.State != ledger.ProjectClosed || !p.ClosedAt.Equal(t1) || a.Session != sid || a.Kept != kept || a.LastLine != "Done here." || a.Ended.IsZero() || a.Dir != "/code/shop" {
		t.Fatalf("%+v %+v", p, a)
	}
	if readFile(t, filepath.Join(kept, "transcript.jsonl")) != d.transcript || readFile(t, filepath.Join(kept, "screen.txt")) != d.screen {
		t.Fatal("kept files")
	}
	f.Tick(context.Background(), t1.Add(time.Minute))
	f.Settle()
	if _, ok := f.LeadProject(old); ok {
		t.Fatal("the old token is accepted")
	}
	if got := d.endedNames(); !slices.Equal(got, []string{"lead-shop"}) || len(d.callList()) != 3 {
		t.Fatalf("ended %q calls %q", got, d.callList())
	}
}

// Review Focus 2.
func TestAnInterruptedCloseIsFinishedByTheNextTick(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	d.session, d.transcript = sid, doneTranscript
	if ok, err := f.db.CloseProject("shop", t1); !ok || err != nil {
		t.Fatal(ok, err)
	}
	f.Tick(context.Background(), t1.Add(time.Minute))
	f.Settle()
	if _, err := os.Stat(filepath.Join(f.leadsDir(), "shop.token")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the token is still there")
	}
	if a, _ := f.db.LeadArchiveOf("shop"); a == nil || a.Ended.IsZero() {
		t.Fatalf("%+v", a)
	}
	if got := d.endedNames(); !slices.Equal(got, []string{"lead-shop"}) {
		t.Fatalf("ended %q", got)
	}
	n := len(d.callList())
	f.Tick(context.Background(), t1.Add(2*time.Minute))
	f.Settle()
	if len(d.callList()) != n {
		t.Fatalf("kept or ended twice: %q", d.callList())
	}
}

func TestClosingWithNoDeskStillClosesAndSaysWhy(t *testing.T) {
	t.Parallel()
	f, _, _ := doneShop(t)
	f.SetLeadDesk(nil)
	p, _ := f.db.Project("shop")
	if err := f.closeNow(context.Background(), *p, t1); err != nil {
		t.Fatal(err)
	}
	p, _ = f.db.Project("shop")
	a, _ := f.db.LeadArchiveOf("shop")
	if p.State != ledger.ProjectClosed || a.Error != "this fleetd has no desk" || !a.Ended.IsZero() {
		t.Fatalf("%+v %+v", p, a)
	}
}

func TestTheKeptConversationReadsBack(t *testing.T) {
	t.Parallel()
	f, _, _ := closedDoneShop(t)
	c, err := f.LeadConversation("shop")
	if err != nil {
		t.Fatal(err)
	}
	last := c.Turns[len(c.Turns)-1]
	if c.Session != sid || !c.ClosedAt.Equal(t1) || c.Turns[0] != (fleetapi.ConversationTurn{Role: "assistant", Text: "All merged.\nDone here."}) ||
		last.Role != "screen" || last.Text != "lead-shop idle" {
		t.Fatalf("%+v", c)
	}
	if _, err := f.LeadConversation("nope"); !errors.Is(err, ErrNoTask) {
		t.Fatal(err)
	}
	g, _, _ := doneShop(t)
	if _, err := g.LeadConversation("shop"); !errors.Is(err, ErrNoTask) {
		t.Fatal(err)
	}
}

// Review: the desk also hosts the operator's sessions; a session named like the lead but not labelled as this
// project's lead is neither read nor ended, and the operator is told. The close is not stamped ended while it runs.
func TestCloseNeverEndsASessionItCannotProveIsTheLead(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	d.session, d.transcript = sid, doneTranscript
	d.fakeDesk.mu.Lock()
	d.created[len(d.created)-1].Label = "my notes"
	d.fakeDesk.mu.Unlock()
	p, _ := f.db.Project("shop")
	if err := f.closeNow(context.Background(), *p, t1); err != nil {
		t.Fatal(err)
	}
	if got := d.endedNames(); len(got) != 0 {
		t.Fatalf("ended %q", got)
	}
	if calls := d.callList(); len(calls) != 0 {
		t.Fatalf("read a foreign session: %q", calls)
	}
	a, _ := f.db.LeadArchiveOf("shop")
	if a == nil || !a.Ended.IsZero() || !strings.Contains(a.Error, `labelled "my notes", not "lead shop"`) || strings.Count(a.Error, "labelled") != 1 {
		t.Fatalf("%+v", a)
	}
	f.finishClose(context.Background(), *projectNow(t, f), t1.Add(time.Hour))
	if n := leadAlerts(f, "left desk session lead-shop running"); n != 1 {
		t.Fatalf("%d alerts", n)
	}
	d.lose()
	f.finishClose(context.Background(), *projectNow(t, f), t1.Add(2*time.Hour))
	if archiveNow(t, f).Ended.IsZero() {
		t.Fatal("the close was not finished once the session was gone")
	}
}

// Review: close, reopen and close again within one second still ends the new lead.
func TestASecondCloseInTheSameSecondEndsTheNewLead(t *testing.T) {
	t.Parallel()
	f, d, _ := closedDoneShop(t)
	if _, err := f.ReopenProject(context.Background(), "shop", t1); err != nil {
		t.Fatal(err)
	}
	f.Settle()
	p, _ := f.db.Project("shop")
	if err := f.closeNow(context.Background(), *p, t1); err != nil {
		t.Fatal(err)
	}
	if got := d.endedNames(); !slices.Equal(got, []string{"lead-shop"}) {
		t.Fatalf("the reopened lead is still running: ended %q", got)
	}
	if _, err := os.Stat(filepath.Join(f.leadsDir(), "shop.token")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the reopened lead's token was not revoked")
	}
	if a, _ := f.db.LeadArchiveOf("shop"); a == nil || !a.Reopened.IsZero() || a.Ended.IsZero() {
		t.Fatalf("%+v", a)
	}
}

// Review: desk.json lost the lead's record but tmux still runs lead-<id>: not ended, not stamped ended, the
// operator told once.
func TestALeadTmuxStillRunsWithoutItsRecordIsNotStampedEnded(t *testing.T) {
	t.Parallel()
	f, d, _ := doneShop(t)
	d.mu.Lock()
	d.orphan = true
	d.mu.Unlock()
	p, _ := f.db.Project("shop")
	if err := f.closeNow(context.Background(), *p, t1); err != nil {
		t.Fatal(err)
	}
	f.Tick(context.Background(), t1.Add(time.Minute))
	f.Settle()
	a, _ := f.db.LeadArchiveOf("shop")
	if a == nil || !a.Ended.IsZero() || strings.Count(a.Error, "tmux still runs it") != 1 || len(d.endedNames()) != 0 {
		t.Fatalf("%+v ended %q", a, d.endedNames())
	}
	o := f.notify.(*outbox)
	o.mu.Lock()
	n := len(o.alerts)
	o.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d alerts", n)
	}
	d.mu.Lock()
	d.ended = append(d.ended, "lead-shop") // ended by hand
	d.mu.Unlock()
	f.Tick(context.Background(), t1.Add(2*time.Minute))
	f.Settle()
	if a, _ := f.db.LeadArchiveOf("shop"); a.Ended.IsZero() {
		t.Fatal("the close was not finished once the session was gone")
	}
}
