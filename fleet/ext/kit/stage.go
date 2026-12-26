package kit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
)

// Routes answers a screen's requests without a fleet. A body is sent with an
// ETag made from it, and a request that already has that ETag is held, as a
// long poll is.
type Routes func(method, path string, body []byte) (status int, answer []byte)

// errHeld is a request that a Stage does not wait for.
var errHeld = errors.New("held")

type routes struct {
	do   Routes
	hold time.Duration // how often a held request looks again; 0: never answered
}

// Do is a screen.Transport.
func (r routes) Do(ctx context.Context, method, path string, h http.Header, body []byte) (*http.Response, error) {
	for {
		status, b := r.do(method, path, body)
		if status == 0 {
			return nil, errors.New("no route to the fleet")
		}
		tag := fmt.Sprintf("\"%x\"", sha256.Sum256(b))[:18]
		if status != http.StatusOK || h.Get("If-None-Match") != tag {
			return &http.Response{StatusCode: status, Header: http.Header{"Etag": {tag}}, Body: io.NopCloser(bytes.NewReader(b))}, nil
		}
		if r.hold == 0 {
			return nil, errHeld
		}
		select {
		case <-ctx.Done():
			return &http.Response{StatusCode: http.StatusNotModified, Header: http.Header{"Etag": {tag}}, Body: http.NoBody}, nil
		case <-time.After(r.hold):
		}
	}
}

// Stage runs a screen without a terminal and without waiting: a test sends
// it keys and looks at what it draws.
type Stage struct {
	Screen screen.Screen
	Ctx    screen.Ctx
	Toasts []string // every notice so far
	Opened []string // every address opened in the browser
	Copied []string // every text put on the clipboard
	Waits  []string // the keys of After that have not been sent
}

// NewStage starts s for me at now, in a dark terminal and without motion.
func NewStage(s screen.Screen, me screen.Me, now time.Time, r Routes) *Stage {
	g := &Stage{Screen: s}
	g.Ctx = screen.Ctx{Now: now, NoAnim: true, W: 120, H: 40, Theme: tui.ScreenTheme(tui.NewTheme(true)),
		Motion: screen.NewMotion(false), Me: me, Transport: routes{do: r},
		OpenURL: func(u string) error { g.Opened = append(g.Opened, u); return nil },
		Exec: func(context.Context, string, string, ...string) (string, error) {
			return "", errors.New("no programs on a stage")
		},
		Later: func(_ time.Duration, m tea.Msg) tea.Cmd {
			if w, ok := m.(screen.WakeMsg); ok {
				g.Waits = append(g.Waits, w.Key)
			}
			return nil
		}}
	if st, ok := s.(screen.Starter); ok {
		g.run(st.Start(&g.Ctx))
	}
	return g
}

// Light draws as in a light terminal.
func (g *Stage) Light() { g.Ctx.Theme = tui.ScreenTheme(tui.NewTheme(false)) }

// Send gives the screen a message, and whatever its commands answer.
func (g *Stage) Send(m tea.Msg) { g.run(g.Screen.Update(m, &g.Ctx)) }

func (g *Stage) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch m := cmd().(type) {
	case nil:
	case tea.BatchMsg:
		for _, c := range m {
			g.run(c)
		}
	case screen.ToastMsg:
		g.Toasts = append(g.Toasts, m.Text)
	case screen.ReplyMsg:
		if !errors.Is(m.Err, errHeld) {
			g.Send(m)
		}
	default:
		if s := fmt.Sprintf("%T", m); strings.HasPrefix(s, "tea.") {
			if strings.Contains(strings.ToLower(s), "clipboard") {
				g.Copied = append(g.Copied, fmt.Sprint(m))
			}
			return
		}
		g.Send(m)
	}
}

// Press sends keys by name: "enter", "down", "ctrl+s", "a".
func (g *Stage) Press(keys ...string) {
	for _, k := range keys {
		g.Send(Key(k))
	}
}

// Type sends a text letter by letter.
func (g *Stage) Type(text string) {
	for _, r := range text {
		g.Send(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

// Shot is the screen in w×h cells without its colors.
func (g *Stage) Shot(w, h int) string {
	ls := strings.Split(ansi.Strip(g.ShotANSI(w, h)), "\n")
	for i := range ls {
		ls[i] = strings.TrimRight(ls[i], " ")
	}
	return strings.Join(ls, "\n") + "\n"
}

// ShotANSI is the screen in w×h cells.
func (g *Stage) ShotANSI(w, h int) string {
	g.Ctx.W, g.Ctx.H = w, h
	return Block(strings.Split(g.Screen.View(&g.Ctx, w, h), "\n"), w, h)
}

var keyCodes = map[string]rune{"enter": tea.KeyEnter, "esc": tea.KeyEscape, "tab": tea.KeyTab, "up": tea.KeyUp,
	"down": tea.KeyDown, "left": tea.KeyLeft, "right": tea.KeyRight, "home": tea.KeyHome, "end": tea.KeyEnd,
	"pgup": tea.KeyPgUp, "pgdown": tea.KeyPgDown, "backspace": tea.KeyBackspace, "space": tea.KeySpace}

// Key is the key press a terminal sends for a key's name.
func Key(name string) tea.KeyPressMsg {
	var m tea.KeyPressMsg
	for {
		if s, ok := strings.CutPrefix(name, "ctrl+"); ok {
			m.Mod, name = m.Mod|tea.ModCtrl, s
		} else if s, ok := strings.CutPrefix(name, "shift+"); ok {
			m.Mod, name = m.Mod|tea.ModShift, s
		} else {
			break
		}
	}
	if c, ok := keyCodes[name]; ok {
		m.Code = c
		if name == "space" {
			m.Text = " "
		}
		return m
	}
	r := []rune(name)
	if len(r) == 0 {
		return m
	}
	m.Code = r[0]
	if m.Mod == 0 {
		m.Text = name
	}
	return m
}
