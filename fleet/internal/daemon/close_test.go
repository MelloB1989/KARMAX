package daemon

import (
	"context"
	"errors"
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
	session, transcript, screen string
}

// The real desk is a leadCloser: without this, a drifted signature would close projects and leave their leads running.
var _ leadCloser = (*desk.Manager)(nil)

func (d *closeDesk) List(context.Context, int) (fleetapi.DeskList, error) {
	d.fakeDesk.mu.Lock()
	defer d.fakeDesk.mu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	var l fleetapi.DeskList
	for _, c := range d.created {
		if !slices.Contains(d.ended, c.Name) {
			l.Sessions = slices.DeleteFunc(l.Sessions, func(s fleetapi.DeskSession) bool { return s.Name == c.Name })
			l.Sessions = append(l.Sessions, fleetapi.DeskSession{Name: c.Name, Running: true, Claude: d.session, Busy: d.busy, Dir: c.Dir})
		}
	}
	return l, nil
}

func (d *closeDesk) Create(ctx context.Context, c fleetapi.DeskCreate) (fleetapi.DeskSession, error) {
	d.mu.Lock()
	d.ended = slices.DeleteFunc(d.ended, func(n string) bool { return n == c.Name })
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

func (d *closeDesk) Transcript(_ context.Context, _, id string) ([]byte, error) {
	st := d.state()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "transcript "+id+" "+st)
	if d.transcript == "" {
		return nil, os.ErrNotExist
	}
	return []byte(d.transcript), nil
}

func (d *closeDesk) Resumable(_, id string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.resumable && id == d.session
}

func (d *closeDesk) End(_ context.Context, name string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.calls = append(d.calls, "end "+name)
	if slices.Contains(d.ended, name) {
		return desk.ErrNoSession
	}
	d.ended = append(d.ended, name)
	return nil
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
	d.session = sid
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
	if p.State != ledger.ProjectClosed || a.Error != "this fleetd has no desk" || a.Ended.IsZero() {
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
