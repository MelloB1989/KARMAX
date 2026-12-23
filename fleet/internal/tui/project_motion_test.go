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
	m.a.cost = 0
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

// finish merges every task of m1 and blocks m2-cart, as the next poll tells it.
func (m *movie) finish() {
	d := m.detail()
	for i := range d.Tasks {
		switch {
		case d.Tasks[i].Milestone == "m1":
			d.Tasks[i].State = "merged"
		case d.Tasks[i].ID == "m2-cart":
			d.Tasks[i].State = "blocked"
		}
	}
	for i := range d.Milestones {
		if d.Milestones[i].ID == "m1" {
			d.Milestones[i].State = "done"
		}
	}
	for i := range d.Summary.Milestones {
		if x := &d.Summary.Milestones[i]; x.ID == "m1" {
			x.Done, x.State = x.Total, "done"
		}
	}
	d.Summary.Queue = 9
	m.send(projDetailMsg{id: "shop", d: d})
}

func lineWith(t *testing.T, v, s string) string {
	t.Helper()
	for _, l := range strings.Split(v, "\n") {
		if strings.Contains(ansi.Strip(l), s) {
			return l
		}
	}
	t.Fatalf("no line with %q:\n%s", s, ansi.Strip(v))
	return ""
}

func TestAMilestoneCompletingSlidesPulsesAndSparkles(t *testing.T) {
	t.Parallel()
	m := newMovie(t, 80, 24).load()
	m.finish()
	filled := func(v string) int { l := lineWith(t, v, "m1 Accounts"); return 10 - strings.Count(l, "░") }
	last := 0
	for i := range 6 {
		v := m.at(ms(60))
		if n := filled(v); n < last {
			t.Errorf("the bar shrank from %d to %d", last, n)
		} else {
			last = n
		}
		if i == 2 { // 180 ms in
			golden(t, "motion_milestone_80x24", v)
		}
	}
	if v := m.at(ms(100)); !strings.Contains(lineWith(t, v, "m1 Accounts"), "✦") {
		t.Errorf("no sparkle on the bar:\n%s", v)
	}
	if got := m.at(time.Second); got != m.still() {
		t.Errorf("the overview is not at rest:\n%s", got)
	}
}

func TestARowPulsesInItsNewStatesColor(t *testing.T) {
	t.Parallel()
	m := newMovie(t, 80, 24).load()
	m.finish()
	th := m.a.c.Theme
	first := lineWith(t, view(m.a), "Cart service")
	if want := paint(th.Alert, "Cart service"); !strings.Contains(first, want) {
		t.Errorf("a blocked row does not start red: %q", first)
	}
	m.at(ms(400))
	mid := lineWith(t, view(m.a), "Cart service")
	m.at(ms(300))
	end := lineWith(t, view(m.a), "Cart service")
	if mid == first || mid == end || !strings.Contains(end, paint(th.Text, "Cart service")) {
		t.Errorf("the pulse does not fade back:\n%q\n%q\n%q", first, mid, end)
	}
}

func TestTaskDetailOpensFromItsRow(t *testing.T) {
	t.Parallel()
	m := newMovie(t, 80, 24).load()
	was := strings.Split(m.still(), "\n")
	row := slices.IndexFunc(was, func(l string) bool { return strings.Contains(l, "▸ ") && strings.Contains(l, "m1-schema") })
	m.send(keyMsg("enter"))
	if m.a.pass.kind != grow || m.a.pass.row != row {
		t.Fatalf("opens from row %d, the task is on %d", m.a.pass.row, row)
	}
	golden(t, "motion_open_80x24", m.at(ms(40)))
	if got := m.at(ms(150)); got != m.still() {
		t.Error("the detail did not finish opening")
	}
	m.send(keyMsg("esc"))
	if m.a.pass.kind != shrink {
		t.Error("esc does not close it to its row")
	}
	m.at(ms(200))
	if v := m.still(); v != strings.Join(was, "\n") {
		t.Errorf("not back on the overview:\n%s", v)
	}
}

func TestWorkingTasksBreatheAndIdleOnesDoNot(t *testing.T) {
	t.Parallel()
	m := newMovie(t, 80, 24).load()
	frame := func() (string, string) {
		v := view(m.a)
		return lineWith(t, v, "Cart service"), lineWith(t, v, "Pricing rules")
	}
	w1, i1 := frame()
	m.at(ms(500))
	w2, i2 := frame()
	if w1 == w2 || i1 != i2 {
		t.Errorf("working moved: %v, in review moved: %v", w1 != w2, i1 != i2)
	}
	if d := m.a.tickDue.Sub(m.now); d < motion.AmbientEvery {
		t.Errorf("a pulse alone asks for a frame every %v", d)
	}
}
