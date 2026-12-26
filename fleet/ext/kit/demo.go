package kit

import (
	"context"
	"os"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
	"github.com/MelloB1989/karmax/fleet/internal/tui/motion"
)

// Demo runs a screen in this terminal without a fleet.
type Demo struct {
	Screen screen.Screen
	Routes Routes // asked again every second while a request is held, so an edited file shows at once
	Me     screen.Me
	Now    func() time.Time // the clock the screen sees; nil: time.Now
	NoAnim bool
	Light  bool
	Exec   func(ctx context.Context, stdin, name string, args ...string) (string, error) // nil: programs really run
}

// Run shows the screen until q or ctrl+c.
func (d Demo) Run(ctx context.Context) error {
	if d.Now == nil {
		d.Now = time.Now
	}
	if os.Getenv("NO_COLOR") != "" {
		d.NoAnim = true
	}
	m := &demo{d: d}
	m.c = screen.Ctx{Now: d.Now(), NoAnim: d.NoAnim, Theme: tui.ScreenTheme(tui.NewTheme(!d.Light)),
		Motion: motion.New(!d.NoAnim), Me: d.Me, Life: ctx, Transport: routes{do: d.Routes, hold: time.Second}, Exec: d.Exec}
	_, err := tea.NewProgram(m, tea.WithContext(ctx)).Run()
	return err
}

type demo struct {
	d        Demo
	c        screen.Ctx
	w, h     int
	ticking  bool
	toast    screen.ToastMsg
	toastEnd time.Time
}

type demoFrame struct{}

func (m *demo) Init() tea.Cmd {
	cmds := []tea.Cmd{tea.RequestBackgroundColor}
	if s, ok := m.d.Screen.(screen.Starter); ok {
		cmds = append(cmds, s.Start(&m.c))
	}
	return tea.Batch(cmds...)
}

func (m *demo) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	m.c.Now = m.d.Now()
	m.c.Motion.At(m.c.Now)
	var cmd tea.Cmd
	frame := false
	switch x := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = x.Width, x.Height
	case tea.BackgroundColorMsg:
		if !m.d.Light {
			m.c.Theme = tui.ScreenTheme(tui.NewTheme(x.IsDark()))
		}
	case screen.ToastMsg:
		m.toast, m.toastEnd = x, time.Now().Add(4*time.Second)
		return m, tea.Tick(4*time.Second, func(time.Time) tea.Msg { return demoFrame{} })
	case demoFrame:
		frame, m.ticking = true, false
		m.c.Frame++
		cmd = m.d.Screen.Update(screen.FrameMsg{}, &m.c)
	case tea.KeyPressMsg:
		k := x.String()
		if k == "ctrl+c" || k == "q" && !m.d.Screen.Capturing() {
			return m, tea.Quit
		}
		cmd = m.d.Screen.Update(msg, &m.c)
	default:
		cmd = m.d.Screen.Update(msg, &m.c)
	}
	if !m.ticking && m.c.Motion.On() && (!frame || m.c.Motion.Wait() > 0) {
		m.ticking = true
		cmd = tea.Batch(cmd, tea.Tick(max(motion.FrameEvery, m.c.Motion.Wait()), func(time.Time) tea.Msg { return demoFrame{} }))
	}
	return m, cmd
}

func (m *demo) View() tea.View {
	v := tea.NewView("")
	v.AltScreen = true
	if m.w < 4 || m.h < 5 {
		return v
	}
	t := m.c.Theme
	w, h := m.w-2, m.h-4
	m.c.W, m.c.H = w, h
	m.c.Motion.Draw()
	out := []string{Bold(t.Ground, lipgloss.NewStyle().Background(t.Act).Render(" "+m.d.Screen.Title()+" ")) + Paint(t.Dim, "  demo, no fleet"), ""}
	for l := range strings.SplitSeq(Block(strings.Split(m.d.Screen.View(&m.c, w, h), "\n"), w, h), "\n") {
		out = append(out, " "+l)
	}
	foot := ""
	if time.Now().Before(m.toastEnd) {
		sign := Bold(t.OK, "✓ ")
		if m.toast.Err {
			sign = Bold(t.Bad, "✕ ")
		}
		foot = sign + Paint(t.Text, m.toast.Text)
	} else {
		for _, b := range m.d.Screen.Help() {
			s := Bold(t.Text, b.Help().Key) + " " + Paint(t.Dim, b.Help().Desc) + "   "
			if Width(foot)+Width(s) > w {
				break
			}
			foot += s
		}
	}
	v.SetContent(strings.Join(append(out, "", " "+foot), "\n"))
	return v
}
