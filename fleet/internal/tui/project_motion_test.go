package tui

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/tui/motion"
)

// movie is the animated app in the shop project, on a clock the test turns.
type movie struct {
	t   *testing.T
	a   *App
	f   *fleetapi.Fake
	now time.Time
}

func newMovie(t *testing.T, w, h int) *movie {
	t.Helper()
	m := &movie{t: t, now: testNow}
	m.f = fleetapi.NewFake(fleetapi.RoleAdmin, clock)
	m.a = newApp(context.Background(), Options{Client: m.f, Now: func() time.Time { return m.now }})
	m.a.booting = false
	m.send(tea.WindowSizeMsg{Width: w, Height: h})
	s, err := m.f.Watch(context.Background(), 0)
	if err != nil {
		t.Fatal(err)
	}
	m.send(SnapshotMsg{Snap: s})
	m.a.openProject("shop")
	return m
}

// load gives the project view its first answers.
func (m *movie) load() *movie {
	m.t.Helper()
	m.send(projDetailMsg{id: "shop", d: m.detail()})
	msgs, err := m.f.Threads(context.Background(), fleetapi.ThreadQuery{Project: "shop"})
	if err != nil {
		m.t.Fatal(err)
	}
	m.send(projThreadsMsg{id: "shop", msgs: msgs})
	m.at(2 * time.Second)
	return m
}

func (m *movie) detail() *fleetapi.ProjectDetail {
	m.t.Helper()
	d, err := m.f.Project(context.Background(), "shop")
	if err != nil {
		m.t.Fatal(err)
	}
	return d
}

func (m *movie) send(msg tea.Msg) { m.a.Update(msg); m.a.View() }

// at turns the clock on by d, draws a frame there and gives its text.
func (m *movie) at(d time.Duration) string {
	m.now = m.now.Add(d)
	m.send(FrameMsg{})
	v := view(m.a)
	checkSize(m.t, v, m.a.w, m.a.h)
	return ansi.Strip(v)
}

// still is what the same state looks like at rest.
func (m *movie) still() string {
	on := m.a.c.Motion
	m.a.c.Motion = nil
	v := ansi.Strip(m.a.render())
	m.a.c.Motion = on
	return v
}

func ms(n int) time.Duration { return time.Duration(n) * time.Millisecond }

func TestSwitchingTabsSlidesAndEnds(t *testing.T) {
	t.Parallel()
	m := newMovie(t, 80, 24).load()
	was := m.still()
	m.send(keyMsg("3"))
	if m.a.current().Title() != "Threads" {
		t.Fatal("the key did not switch at once")
	}
	mid := m.at(ms(40))
	golden(t, "motion_slide_80x24", mid)
	if mid == was || mid == m.still() {
		t.Error("40 ms in, the frame is not between the two tabs")
	}
	if got := m.at(ms(150)); got != m.still() {
		t.Errorf("after 190 ms the slide is not over:\n%s", got)
	}
}

func TestAKeyEndsATransition(t *testing.T) {
	t.Parallel()
	m := newMovie(t, 80, 24).load()
	m.send(keyMsg("3"))
	m.at(ms(40))
	m.send(keyMsg("/"))
	if got := ansi.Strip(view(m.a)); got != m.still() {
		t.Errorf("a key left the transition running:\n%s", got)
	}
}

func TestPSlidesBetweenTheFleetAndTheProject(t *testing.T) {
	t.Parallel()
	m := newMovie(t, 120, 40).load()
	for range 2 {
		was := m.still()
		m.send(keyMsg("P"))
		mid := m.at(ms(40))
		if mid == was || mid == m.still() {
			t.Errorf("inProj %v: no transition 40 ms in", m.a.inProj)
		}
		if got := m.at(ms(150)); got != m.still() {
			t.Errorf("inProj %v: the transition did not end", m.a.inProj)
		}
	}
}

func TestALoadingProjectShowsASkeleton(t *testing.T) {
	t.Parallel()
	m := newMovie(t, 80, 24)
	v := m.at(0)
	if !strings.Contains(v, "loading shop…") || strings.Count(v, "░") < 200 {
		t.Errorf("no skeleton:\n%s", v)
	}
	if w := m.a.c.Motion.Wait(); w != motion.AmbientEvery {
		t.Errorf("the shimmer's next frame is in %v", w)
	}
	a := view(m.a)
	m.at(ms(300))
	if view(m.a) == a {
		t.Error("the shimmer does not move")
	}
}

func TestANewMessageSlidesIn(t *testing.T) {
	t.Parallel()
	m := newMovie(t, 80, 24).load()
	m.send(keyMsg("3"))
	m.at(time.Second)
	ps := m.a.proj
	x := ps.threads[len(ps.threads)-1]
	x.ID, x.Thread, x.Text = ps.after+1, 0, "the new message"
	m.send(projThreadsMsg{id: "shop", msgs: []fleetapi.ThreadMessage{x}})
	col := func(v string) int {
		for _, l := range strings.Split(v, "\n") {
			if i := strings.Index(l, "the new message"); i >= 0 {
				return i
			}
		}
		t.Fatalf("the message is not shown:\n%s", v)
		return 0
	}
	first, mid := col(m.at(0)), col(m.at(ms(60)))
	golden(t, "motion_message_80x24", ansi.Strip(view(m.a)))
	last := col(m.at(ms(300)))
	if !(first > mid && mid > last) {
		t.Errorf("the message is at cells %d, %d, %d", first, mid, last)
	}
}

func TestScrollingEasesToWhereTheKeyWent(t *testing.T) {
	t.Parallel()
	m := newMovie(t, 80, 24).load()
	m.send(keyMsg("3"))
	m.at(time.Second)
	v := m.a.current().(*projThreads)
	m.send(tea.KeyPressMsg{Code: tea.KeyPgDown})
	if v.top == 0 {
		t.Fatal("the threads do not scroll at this size")
	}
	mid := m.at(ms(20))
	if mid == m.still() {
		t.Error("the scroll jumped")
	}
	if got := m.at(ms(200)); got != m.still() {
		t.Error("the scroll did not arrive")
	}
}

// At rest nothing asks for frames; a slow terminal gets fewer of them.
func TestFramesComeOnlyWhileSomethingMoves(t *testing.T) {
	t.Parallel()
	m := newMovie(t, 80, 24).load()
	m.send(keyMsg("3"))
	m.at(time.Second)
	m.at(ms(100))
	if m.a.ticking {
		t.Error("an idle project view still asks for frames")
	}
	m.send(keyMsg("1"))
	if !m.a.ticking || m.a.tickDue.Sub(m.now) != motion.FrameEvery {
		t.Errorf("a transition's next frame is in %v", m.a.tickDue.Sub(m.now))
	}
	m.a.ticking, m.a.cost = false, 50*time.Millisecond
	m.a.tick()
	if d := m.a.tickDue.Sub(m.now); d != 100*time.Millisecond {
		t.Errorf("after a 50 ms drawing the next frame is in %v", d)
	}
}

// A pulse's slow frame on its way must not hold up a key's fast one.
func TestASoonerFrameReplacesASlowOne(t *testing.T) {
	t.Parallel()
	m := newMovie(t, 80, 24)
	m.a.ticking = false
	m.a.tickIn(motion.AmbientEvery)
	old := m.a.tickN
	m.a.tickIn(motion.FrameEvery)
	if m.a.tickN == old || m.a.tickDue.Sub(m.now) != motion.FrameEvery {
		t.Fatal("the sooner frame was not asked for")
	}
	m.a.Update(FrameMsg{n: old})
	if !m.a.ticking {
		t.Error("the replaced frame was taken for the new one")
	}
}

func TestGlideTrailsOnlyRowsOfItsOwn(t *testing.T) {
	t.Parallel()
	now := testNow
	c := &Ctx{Theme: NewTheme(true), Motion: motion.New(true)}
	rows := func() []string { return []string{"  a", "head", "  b", "  c", "▸ d"} }
	c.Motion.At(now)
	glide(c, "k", rows(), 0, "  ", "▸ ")
	glide(c, "k", rows(), 4, "  ", "▸ ")
	c.Motion.At(now.Add(ms(40)))
	got := rows()
	glide(c, "k", got, 4, "  ", "▸ ")
	for i := range got {
		got[i] = ansi.Strip(got[i])
	}
	if want := []string{"  a", "head", "▸ b", "▸ c", "▸ d"}; !slices.Equal(got, want) {
		t.Errorf("mid-glide: %q, want %q", got, want)
	}
	c.Motion.At(now.Add(time.Second))
	got = rows()
	if glide(c, "k", got, 4, "  ", "▸ "); !slices.Equal(got, rows()) {
		t.Errorf("at rest: %q", got)
	}
}

func TestPassKeepsEveryLinesWidth(t *testing.T) {
	t.Parallel()
	old := []string{"│ 日本語日本語 │", "│ aaaaaaaaaaaa │", "│ bbbbbbbbbbbb │"}
	for kind := slideLeft; kind <= shrink; kind++ {
		p := pass{kind: kind, old: old, x0: 2, x1: 14, y1: 3, row: 1}
		for e := 0.0; e <= 1; e += 0.05 {
			for i, l := range p.over([]string{"│ xxxxxxxxxxxx │", "│ 漢字漢字漢字 │", "│ zzzzzzzzzzzz │"}, e) {
				if w := ansi.StringWidth(l); w != 16 {
					t.Fatalf("kind %d at %.2f: line %d is %d cells: %q", kind, e, i, w, ansi.Strip(l))
				}
			}
		}
	}
}
