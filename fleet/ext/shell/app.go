package shell

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/internal/tui"
	"github.com/MelloB1989/karmax/fleet/internal/tui/motion"
)

const (
	clockEvery = time.Second
	askEvery   = time.Minute      // a right given or taken shows after this
	askFor     = 20 * time.Second // then the fleet counts as away
	askGap     = 2 * time.Second  // between two asks because a request failed
	minBack    = time.Second
	maxBack    = 15 * time.Second
	toastFor   = 4 * time.Second
)

type (
	clockMsg struct{}
	seenMsg  struct {
		seen Seen
		err  error
	}
	// tabMsg is a message for one tab's screen, as it was made the gen-th time.
	tabMsg struct {
		to  *tab
		gen int
		msg tea.Msg
	}
)

type app struct {
	o     Options
	ctx   context.Context
	life  context.Context // of the person who looks
	end   context.CancelFunc
	theme *tui.Theme
	now   time.Time
	w, h  int
	tabs  []*tab
	cur   *tab // nil until a key is pressed: the first visible tab
	help  bool

	toast    screen.ToastMsg
	toastEnd time.Time

	seen    Seen
	known   bool  // Ask has answered once
	err     error // the last Ask's
	asking  bool
	asked   time.Time      // the last Ask's start
	next    time.Time      // the next Ask's
	back    time.Duration  // the wait after a failure
	suspect atomic.Bool    // a tab's request got no answer
	clock   func() tea.Cmd // sends the next clockMsg; tests have their own

	own      Link // of the asks; Sent is left to asking and asked
	track    track
	reported bool      // a visible screen reports its link
	slow     bool      // an answer is late, or the last one was
	since    time.Time // something cannot be reached; zero: all can
	failing  []*tab    // when only these screens cannot reach it
}

// tab is a Tab with its screen.
type tab struct {
	Tab
	s       screen.Screen
	c       screen.Ctx
	gen     int
	started bool
	ticking bool
	track   track
}

func newApp(ctx context.Context, o Options) *app {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Fleet == "" {
		o.Fleet = "the fleet"
	}
	a := &app{o: o, ctx: ctx, theme: tui.NewTheme(true), now: o.Now(), clock: clock}
	for _, t := range o.Tabs {
		a.tabs = append(a.tabs, &tab{Tab: t})
	}
	a.fresh()
	return a
}

// fresh makes every screen anew and ends what the old ones had running.
func (a *app) fresh() {
	if a.end != nil {
		a.end()
	}
	a.life, a.end = context.WithCancel(a.ctx)
	for _, t := range a.tabs {
		t.s, t.gen, t.started, t.ticking, t.track = t.New(), t.gen+1, false, false, track{}
		t.c = screen.Ctx{NoAnim: a.o.NoAnim, Motion: motion.New(!a.o.NoAnim), Life: a.life}
		if t.Transport != nil {
			t.c.Transport = watched{t.Transport, &a.suspect}
		}
	}
	a.cur, a.toast = nil, screen.ToastMsg{}
}

// watched notes a request that got no answer, for the app to ask the fleet.
type watched struct {
	screen.Transport
	suspect *atomic.Bool
}

func (w watched) Do(ctx context.Context, method, path string, header http.Header, body []byte) (*http.Response, error) {
	res, err := w.Transport.Do(ctx, method, path, header, body)
	if err != nil && !errors.Is(ctx.Err(), context.Canceled) {
		w.suspect.Store(true)
	}
	return res, err
}

func (a *app) Init() tea.Cmd {
	return tea.Batch(tea.RequestBackgroundColor, a.clock(), a.ask(), a.start())
}

func clock() tea.Cmd { return tea.Tick(clockEvery, func(time.Time) tea.Msg { return clockMsg{} }) }

func (a *app) ask() tea.Cmd {
	a.asking, a.asked = true, a.now
	return func() tea.Msg {
		ctx, stop := context.WithTimeout(a.ctx, askFor)
		defer stop()
		s, err := a.o.Ask(ctx)
		return seenMsg{s, err}
	}
}

// refused: the fleet answered, and not with who looks.
func refused(err error) *screen.StatusError {
	var s *screen.StatusError
	errors.As(err, &s)
	return s
}

func (a *app) take(m seenMsg) tea.Cmd {
	a.asking, a.err = false, m.err
	if m.err != nil && refused(m.err) == nil {
		a.own.Failed = a.now
	} else {
		a.own.OK, a.own.Took = a.now, a.now.Sub(a.asked)
	}
	if m.err != nil {
		a.back = min(max(a.back*2, minBack), maxBack)
		a.next = a.now.Add(a.back)
		// Only a clear no takes tabs away: a sign-in that ran out must not
		// pull the screen from under somebody who is typing.
		if s := refused(m.err); s != nil && s.Status == http.StatusForbidden {
			a.seen.Has, a.seen.Me.Admin = nil, false
		}
		return nil
	}
	a.back, a.next = 0, a.now.Add(askEvery)
	if a.known && a.seen.Me.Login != m.seen.Me.Login {
		a.fresh()
	}
	a.known, a.seen = true, m.seen
	return a.start()
}

func (a *app) sees(t *tab) bool {
	if t.Needs != "" && !slices.Contains(a.seen.Has, t.Needs) {
		return false
	}
	l, ok := t.s.(screen.Limited)
	return !ok || l.Visible(a.seen.Me)
}

func (a *app) visible() []*tab {
	var out []*tab
	for _, t := range a.tabs {
		if a.sees(t) {
			out = append(out, t)
		}
	}
	return out
}

// shown is the open tab, nil when there is none to see. One that was opened
// stays when its right is taken: no key may land on another by surprise.
func (a *app) shown() *tab {
	if a.cur != nil {
		return a.cur
	}
	if v := a.visible(); len(v) > 0 {
		return v[0]
	}
	return nil
}

// start starts the visible screens that are not yet.
func (a *app) start() tea.Cmd {
	var cmds []tea.Cmd
	for _, t := range a.visible() {
		if t.started {
			continue
		}
		t.started = true
		if s, ok := t.s.(screen.Starter); ok {
			a.sync(t)
			cmds = append(cmds, t.wrap(s.Start(&t.c)))
		}
	}
	return tea.Batch(cmds...)
}

func (a *app) sync(t *tab) {
	if t.c.Theme == nil || t.c.Theme.Dark != a.theme.Dark {
		t.c.Theme = tui.ScreenTheme(a.theme)
	}
	t.c.Now, t.c.Me = a.now, a.seen.Me
	t.c.Motion.At(a.now)
}

func (a *app) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	a.now = a.o.Now()
	defer a.weigh()
	switch m := msg.(type) {
	case clockMsg:
		cmds := []tea.Cmd{a.clock()}
		if a.now.After(a.toastEnd) {
			a.toast = screen.ToastMsg{}
		}
		if a.suspect.Swap(false) && a.err == nil {
			if soon := a.asked.Add(askGap); soon.Before(a.next) {
				a.next = soon
			}
		}
		if !a.asking && !a.now.Before(a.next) {
			cmds = append(cmds, a.ask())
		}
		return a, tea.Batch(cmds...)
	case seenMsg:
		return a, a.take(m)
	case tea.WindowSizeMsg:
		a.w, a.h = m.Width, m.Height
		return a, nil
	case tea.BackgroundColorMsg:
		a.theme = tui.NewTheme(m.IsDark())
		return a, nil
	case tabMsg:
		if m.gen != m.to.gen {
			return a, nil // of the person before
		}
		if t, ok := m.msg.(screen.ToastMsg); ok {
			if a.sees(m.to) {
				a.toast, a.toastEnd = t, a.now.Add(toastFor)
			}
			return a, nil
		}
		if o, ok := m.msg.(Open); ok {
			return a, a.open(m.to, o)
		}
		return a, a.send(m.to, m.msg)
	case tea.KeyPressMsg:
		return a, a.key(m)
	case tea.FocusMsg, tea.BlurMsg: // for every screen, open or not
		var cmds []tea.Cmd
		for _, t := range a.tabs {
			if t.started {
				cmds = append(cmds, a.send(t, msg))
			}
		}
		return a, tea.Batch(cmds...)
	case tea.PasteMsg:
		a.cur = a.shown() // as a key does
	}
	if t := a.shown(); t != nil && a.sees(t) && !a.help {
		return a, a.send(t, msg)
	}
	return a, nil
}

// open goes to the tab that a screen asks for, unless the person has left
// that screen since.
func (a *app) open(from *tab, o Open) tea.Cmd {
	if from != a.shown() || !a.sees(from) {
		return nil
	}
	for _, t := range a.visible() {
		if t.s.Title() == o.Tab {
			a.cur, a.help = t, false
			return tea.Batch(a.start(), a.send(t, o))
		}
	}
	a.toast, a.toastEnd = screen.ToastMsg{Text: "you have no tab " + line(o.Tab), Err: true}, a.now.Add(toastFor)
	return nil
}

// send gives a tab's screen a message, and keeps its animation going.
func (a *app) send(t *tab, msg tea.Msg) tea.Cmd {
	a.sync(t)
	_, frame := msg.(screen.FrameMsg)
	if frame {
		t.ticking = false
		t.c.Frame++
	}
	var cmd tea.Cmd
	if o, ok := msg.(Open); !ok {
		cmd = t.wrap(t.s.Update(msg, &t.c))
	} else if s, ok := t.s.(Opener); ok {
		cmd = t.wrap(s.Open(o.Ref))
	}
	// A drawing after this message may set something off: look once more.
	if !t.ticking && t.c.Motion.On() && (!frame || t.c.Motion.Wait() > 0) {
		t.ticking = true
		gen := t.gen
		cmd = tea.Batch(cmd, tea.Tick(max(motion.FrameEvery, t.c.Motion.Wait()), func(time.Time) tea.Msg {
			return tabMsg{t, gen, screen.FrameMsg{}}
		}))
	}
	return cmd
}

var cmds = reflect.TypeFor[tea.Cmd]()

// wrap sends what cmd answers to this tab, and lets through what is for the
// program itself.
func (t *tab) wrap(cmd tea.Cmd) tea.Cmd {
	if cmd == nil {
		return nil
	}
	gen := t.gen
	return func() tea.Msg {
		m := cmd()
		if m == nil {
			return nil
		}
		typ := reflect.TypeOf(m)
		if !strings.HasPrefix(typ.PkgPath(), "charm.land/bubbletea") {
			return tabMsg{t, gen, m}
		}
		if typ.Kind() != reflect.Slice || typ.Elem() != cmds {
			return m
		}
		// A batch or a sequence: each of its commands is this tab's.
		in := reflect.ValueOf(m)
		out := reflect.MakeSlice(typ, in.Len(), in.Len())
		for i := range in.Len() {
			out.Index(i).Set(reflect.ValueOf(t.wrap(in.Index(i).Interface().(tea.Cmd))))
		}
		return out.Interface()
	}
}

// key handles a key: the program's own unless the screen has a field
// focused, then the screen's.
func (a *app) key(m tea.KeyPressMsg) tea.Cmd {
	k := m.String()
	if k == "ctrl+c" {
		return tea.Quit
	}
	if a.help {
		a.help = false
		return nil
	}
	t := a.shown()
	open := t != nil && a.sees(t)
	// On a tab that closed under a text, the rest of the text goes nowhere.
	if t == nil || !t.s.Capturing() || !open && (k == "tab" || k == "shift+tab") {
		v := a.visible()
		if len(k) == 1 && k >= "A" && k <= "Z" {
			for i, x := range v {
				if letter(i, x) == k {
					a.cur = x
					return nil
				}
			}
		}
		if open {
			a.sync(t)
			if cl, ok := t.s.(screen.Claimer); ok && cl.Claims(k) {
				a.cur = t
				return a.send(t, m)
			}
		}
		at := slices.Index(v, t)
		switch {
		case k == "q":
			return tea.Quit
		case k == "?":
			a.help = true
			return nil
		case k == "tab" && len(v) > 0:
			a.cur = v[(at+1)%len(v)]
			return nil
		case k == "shift+tab" && len(v) > 0:
			a.cur = v[(max(at, 0)+len(v)-1)%len(v)]
			return nil
		case len(k) == 1 && k >= "0" && k <= "9":
			for i, x := range v[:min(len(v), 10)] {
				if number(i) == k {
					a.cur = x
				}
			}
			return nil
		}
	}
	if !open {
		return nil
	}
	a.cur = t
	return a.send(t, m)
}
