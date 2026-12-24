package chatmemory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// howtoMem is a capMemory that keeps procedures too.
type howtoMem struct {
	*capMemory
	howtos []memory.Howto
	from   []memory.Source
	fail   error // of the next SaveHowto
}

func (m *howtoMem) SaveHowto(_ context.Context, h memory.Howto, e memory.MemoryEntry) (memory.Saved, error) {
	if err := m.fail; err != nil {
		m.fail = nil
		return memory.Saved{}, err
	}
	m.howtos, m.from = append(m.howtos, h), append(m.from, e.Source)
	return memory.Saved{State: memory.SaveStored}, nil
}

// twoHowtos proposes a fact and two procedures, and keeps them all.
type twoHowtos struct{ steps string }

func (m twoHowtos) Propose(context.Context, Stretch) ([]Proposal, error) {
	how := func(name string) *memory.Howto {
		return &memory.Howto{Name: name, When: "a change is ready", Steps: []string{m.steps},
			Examples: []string{"ship acme-shop", "put the shop live", "release the new version"}}
	}
	fact := Proposal{Fact: "acme-shop deploys need a changelog entry.", Subject: "acme-shop", Basis: BasisSaid}
	if !memory.HowtosFromEnv() {
		fact.Howto = how("not asked for") // a model may send one all the same
	}
	return []Proposal{
		fact,
		{Howto: how("Deploy acme-shop"), Basis: BasisSaid}, {Howto: how("Renew the acme-shop certificate"), Basis: BasisSaid},
	}, nil
}

func (twoHowtos) Judge(_ context.Context, ps []Proposal) ([]Verdict, error) {
	out := make([]Verdict, len(ps))
	for i := range out {
		out[i] = Verdict{Outcome: Keep}
	}
	return out, nil
}

func captureHowtos(t *testing.T, steps string) *howtoMem {
	t.Helper()
	r := newCapRig(t, []session{{id: "p1", cwd: dirAcme, ended: capNow.Add(-time.Hour),
		lines: []rec{userLine("p1", "u1", dirAcme, capT0, "this is how we deploy the shop")}}})
	mem := &howtoMem{capMemory: r.mem}
	c := NewCapturer(CaptureConfig{Boundary: boundaryOf, Now: func() time.Time { return capNow }}, r.src, twoHowtos{steps}, mem, r.cur, nil)
	if _, err := c.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(mem.saved) != 1 {
		t.Errorf("%d facts saved, want the one", len(mem.saved))
	}
	return mem
}

func TestCaptureKeepsAtMostOneHowtoAPause(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	mem := captureHowtos(t, "Run make deploy")
	if len(mem.howtos) != 1 || mem.howtos[0].Name != "Deploy acme-shop" {
		t.Fatalf("kept %+v, want the first only", mem.howtos)
	}
	if mem.from[0].Channel == "" || mem.from[0].MessageID != "u1" {
		t.Errorf("source %+v", mem.from[0])
	}
}

func TestCaptureKeepsNoHowtoWithTheSwitchOffOrASecret(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SKILLS", "")
	if mem := captureHowtos(t, "Run make deploy"); len(mem.howtos) != 0 {
		t.Errorf("kept %+v with the switch off", mem.howtos)
	}
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	if mem := captureHowtos(t, "Log in with "+fakeKey); len(mem.howtos) != 0 {
		t.Errorf("kept a secret: %+v", mem.howtos)
	}
}

func TestCaptureAsksForAHowtoOnlyWithTheSwitchOn(t *testing.T) {
	var prompt string
	m := NewCaptureModel(func(_ context.Context, p string) (string, error) { prompt = p; return `{"facts":[]}`, nil },
		func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) { return nil, nil })
	for on, want := range map[string]bool{"": false, "1": true} {
		t.Setenv("KARMAX_MEMORY_SKILLS", on)
		if _, err := m.Propose(context.Background(), Stretch{Turns: []Turn{{Role: "user", Text: "hello"}}}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(prompt, "how-to") != want {
			t.Errorf("switch %q: asked for a how-to: %v", on, !want)
		}
	}
}

func TestAHowtoThatCouldNotBeWrittenIsWrittenLater(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	r := newCapRig(t, []session{{id: "p1", cwd: dirAcme, ended: capNow.Add(-time.Hour),
		lines: []rec{userLine("p1", "u1", dirAcme, capT0, "this is how we deploy the shop")}}})
	mem := &howtoMem{capMemory: r.mem, fail: context.DeadlineExceeded}
	state := &memKV{} // what the first pass judged waits here for the second
	run := func() error {
		c := NewCapturer(CaptureConfig{State: state, Boundary: boundaryOf, Now: func() time.Time { return capNow }}, r.src, twoHowtos{"Run make deploy"}, mem, r.cur, nil)
		_, err := c.Run(context.Background())
		return err
	}
	if err := run(); err == nil {
		t.Fatal("a failed write was not reported")
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if len(mem.howtos) != 1 || mem.howtos[0].Name != "Deploy acme-shop" || len(mem.howtos[0].Steps) != 1 || len(mem.howtos[0].Examples) != 3 {
		t.Errorf("written later: %+v", mem.howtos)
	}
	if len(mem.saved) != 1 {
		t.Errorf("%d facts saved, want the one", len(mem.saved))
	}
}
