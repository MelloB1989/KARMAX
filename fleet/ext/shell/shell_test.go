package shell

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/ext/kit"
	"github.com/MelloB1989/karmax/fleet/ext/kit/kittest"
	"github.com/MelloB1989/karmax/fleet/ext/screen"
)

// page is a screen that shows what it was told.
type page struct {
	title  string
	admin  bool // only admins see it
	count  int
	typing bool
	claims string
	start  func(c *screen.Ctx) tea.Cmd
	on     func(key string, c *screen.Ctx) tea.Cmd
	got    []string
	life   context.Context
}

func (p *page) Title() string             { return p.title }
func (p *page) Capturing() bool           { return p.typing }
func (p *page) Count() int                { return p.count }
func (p *page) Visible(me screen.Me) bool { return !p.admin || me.Admin }
func (p *page) Claims(k string) bool      { return k == p.claims }
func (p *page) Start(c *screen.Ctx) tea.Cmd {
	p.life = c.Life
	if p.start != nil {
		return p.start(c)
	}
	return nil
}
func (p *page) Help() []key.Binding {
	return []key.Binding{key.NewBinding(key.WithKeys("enter"), key.WithHelp("⏎", "open")),
		key.NewBinding(key.WithKeys("/"), key.WithHelp("/", "find")),
		key.NewBinding(key.WithKeys("x"), key.WithHelp("x", "gone"), key.WithDisabled())}
}
func (p *page) Update(msg tea.Msg, c *screen.Ctx) tea.Cmd {
	switch m := msg.(type) {
	case tea.KeyPressMsg:
		p.got = append(p.got, m.String())
		if p.on != nil {
			return p.on(m.String(), c)
		}
	case tea.FocusMsg:
		p.got = append(p.got, "focus")
	case tea.BlurMsg:
		p.got = append(p.got, "blur")
	case tea.PasteMsg:
		p.got = append(p.got, m.Content)
	case screen.ReplyMsg:
		if m.Err != nil {
			p.got = append(p.got, m.Err.Error())
		} else {
			p.got = append(p.got, string(m.Body))
		}
	case screen.WakeMsg:
		p.got = append(p.got, m.Key)
	}
	return nil
}
func (p *page) View(c *screen.Ctx, w, h int) string {
	return kit.Heading(c.Theme, p.title+" of "+c.Me.Name) + "\n\n" + strings.Join(p.got, "\n")
}

// stage runs an app by hand: its clock stands still and its commands run at once.
type stage struct {
	*app
	t   *testing.T
	at  time.Time
	see Seen
	err error
	n   int // asks
	bye bool
}

func as(login string, admin bool, has ...string) Seen {
	return Seen{Me: screen.Me{Login: login, Name: login, Admin: admin}, Has: has}
}

func newStage(t *testing.T, see Seen, err error, tabs ...Tab) *stage {
	s := &stage{t: t, at: time.Date(2026, 3, 4, 15, 4, 5, 0, time.UTC), see: see, err: err}
	o := Options{Name: "ship", Version: "v1.2.3", Tabs: tabs, NoAnim: true, Now: func() time.Time { return s.at },
		Ask: func(context.Context) (Seen, error) { s.n++; return s.see, s.err }}
	if err := o.check(); err != nil {
		t.Fatal(err)
	}
	s.app = newApp(t.Context(), o)
	s.clock = func() tea.Cmd { return nil }
	s.send(tea.WindowSizeMsg{Width: 80, Height: 24})
	s.run(s.start())
	s.run(s.ask())
	return s
}

func (s *stage) send(m tea.Msg) { _, cmd := s.Update(m); s.run(cmd) }

func (s *stage) run(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch m := cmd().(type) {
	case nil:
	case tea.QuitMsg:
		s.bye = true
	case tea.BatchMsg:
		for _, c := range m {
			s.run(c)
		}
	default:
		s.send(m)
	}
}

func (s *stage) press(keys ...string) {
	for _, k := range keys {
		s.send(kit.Key(k))
	}
}

// pass lets the clock go on by d.
func (s *stage) pass(d time.Duration) {
	for end := s.at.Add(d); s.at.Before(end); {
		s.at = s.at.Add(time.Second)
		s.send(clockMsg{})
	}
}

func (s *stage) shot() string {
	ls := strings.Split(ansi.Strip(s.render()), "\n")
	for i := range ls {
		ls[i] = strings.TrimRight(ls[i], " ")
	}
	return strings.Join(ls, "\n") + "\n"
}

func (s *stage) has(want ...string) {
	s.t.Helper()
	for _, w := range want {
		if !strings.Contains(s.shot(), w) {
			s.t.Errorf("want %q in\n%s", w, s.shot())
		}
	}
}

func (s *stage) lacks(want ...string) {
	s.t.Helper()
	for _, w := range want {
		if strings.Contains(s.shot(), w) {
			s.t.Errorf("want no %q in\n%s", w, s.shot())
		}
	}
}

func tabOf(p *page) Tab { return Tab{New: func() screen.Screen { return p }} }

func needs(what string, p *page) Tab { t := tabOf(p); t.Needs = what; return t }

func TestGolden(t *testing.T) {
	sizes := []struct {
		name string
		w, h int
	}{{"80x24", 80, 24}, {"100x30", 100, 30}, {"120x40", 120, 40}}
	set := func(see Seen, err error) *stage {
		return newStage(t, see, err,
			tabOf(&page{title: "Home"}), needs("releases", &page{title: "Releases", count: 3}), needs("chat", &page{title: "Conversations", count: 120}),
			needs("fleet", &page{title: "Fleet"}), tabOf(&page{title: "Access", admin: true}), needs("secret", &page{title: "Hidden"}), tabOf(&page{title: "Settings"}))
	}
	all := as("ram", true, "releases", "chat", "fleet")
	shots := map[string]func() *stage{
		"home":    func() *stage { return set(all, nil) },
		"help":    func() *stage { s := set(all, nil); s.press("2", "?"); return s },
		"offline": func() *stage { return set(Seen{}, errors.New("dial tcp 192.0.2.1:443: connect: connection refused")) },
		"notice": func() *stage {
			s := set(all, nil)
			s.press("2")
			s.send(tabMsg{s.tabs[1], s.tabs[1].gen, screen.ToastMsg{Text: "v1.3 is out"}})
			return s
		},
	}
	for name, shot := range shots {
		for _, z := range sizes {
			s := shot()
			s.send(tea.WindowSizeMsg{Width: z.w, Height: z.h})
			kittest.Fits(t, s.render(), z.w, z.h)
			kittest.Golden(t, name+"-"+z.name, s.shot())
		}
	}
	s := set(all, nil)
	for w := 1; w < 130; w++ { // no size breaks the frame
		for _, h := range []int{1, 7, 8, 9, 24} {
			for _, k := range []string{"1", "3"} {
				s.press(k)
				s.send(tea.WindowSizeMsg{Width: w, Height: h})
				kittest.Fits(t, s.render(), w, h)
			}
		}
	}
}

func TestATabWithoutTheRightIsHidden(t *testing.T) {
	home, rel, adm := &page{title: "Home"}, &page{title: "Releases"}, &page{title: "Access", admin: true}
	started := 0
	rel.start = func(*screen.Ctx) tea.Cmd { started++; return nil }
	s := newStage(t, as("ram", false), nil, tabOf(home), needs("releases", rel), tabOf(adm))
	s.lacks("Releases", "Access")
	if started != 0 {
		t.Error("a hidden screen was started")
	}
	s.press("2")
	s.has("Home of ram")
	s.see = as("ram", true, "releases")
	s.pass(time.Minute)
	s.has("2 Releases", "3 Access")
	if started != 1 {
		t.Errorf("started %d times, want 1", started)
	}
	s.press("2", "a")
	s.has("Releases of ram")

	// The right goes while the tab is open: nothing lands on another tab.
	s.see = as("ram", false)
	s.pass(time.Minute)
	s.has("Releases is not open to you any more")
	s.press("b")
	if len(home.got)+len(adm.got) != 0 || !slices.Equal(rel.got, []string{"a"}) {
		t.Errorf("keys went to home %q, access %q, releases %q", home.got, adm.got, rel.got)
	}
	s.press("tab")
	s.has("Home of ram")
}

func TestATextInAClosedTabGoesNowhere(t *testing.T) {
	home, chat := &page{title: "Home"}, &page{title: "Chat", typing: true}
	s := newStage(t, as("ram", false, "chat"), nil, tabOf(home), needs("chat", chat))
	s.press("2")
	s.see = as("ram", false)
	s.pass(time.Minute)
	s.press("1", "q", "?", "x")
	if s.bye || s.help || len(home.got) != 0 || s.cur.s != chat {
		t.Error("a letter of the text did something")
	}
	s.press("tab")
	s.has("Home of ram")
}

func TestKeys(t *testing.T) {
	a, b := &page{title: "One"}, &page{title: "Two", claims: "tab"}
	bt := tabOf(b)
	bt.Key = "T"
	s := newStage(t, as("ram", false), nil, tabOf(a), bt)
	s.press("T")
	s.has("Two of ram", " T Two ")
	s.press("tab", "1")
	if !slices.Equal(b.got, []string{"tab"}) {
		t.Errorf("a claimed key did not reach the screen: %q", b.got)
	}
	s.has("One of ram")
	s.press("shift+tab")
	s.has("Two of ram")
	s.press("1", "?")
	s.has("Everywhere", "switch tabs", "⏎")
	s.lacks("gone")
	s.press("q") // closes the help, and no more
	if s.bye || s.help {
		t.Error("a key in the help did more than close it")
	}
	a.typing = true
	a.got = nil
	s.press("q", "?", "2", "T", "tab")
	s.send(tea.PasteMsg{Content: "pasted"})
	if s.bye || s.help || !slices.Equal(a.got, []string{"q", "?", "2", "T", "tab", "pasted"}) {
		t.Errorf("a text field got %q", a.got)
	}
	s.lacks("q quit")
	s.press("ctrl+c")
	if !s.bye {
		t.Error("ctrl+c did not quit")
	}
	a.typing, s.bye = false, false
	s.press("q")
	if !s.bye {
		t.Error("q did not quit")
	}
}

func TestTheFirstTabStaysPutOnceSomebodyTypes(t *testing.T) {
	tools, home := &page{title: "Tools"}, &page{title: "Home"}
	for _, typed := range []bool{false, true} {
		s := newStage(t, Seen{}, errors.New("no route"), needs("home", home), tabOf(tools))
		s.has("Tools of", "cannot reach the fleet", "offline")
		if typed {
			s.press("x")
		}
		s.err, s.see = nil, as("ram", false, "home")
		s.pass(time.Minute)
		s.lacks("cannot reach")
		if typed {
			s.has("Tools of ram")
		} else {
			s.has("Home of ram")
		}
	}
}

func TestEveryStartedScreenHearsOfTheFocus(t *testing.T) {
	a, b, hidden := &page{title: "One"}, &page{title: "Two"}, &page{title: "Three", admin: true}
	s := newStage(t, as("ram", false), nil, tabOf(a), tabOf(b), tabOf(hidden))
	if !s.View().ReportFocus {
		t.Error("the terminal is not asked for its focus")
	}
	s.press("?")
	s.send(tea.BlurMsg{})
	s.send(tea.FocusMsg{})
	want := []string{"blur", "focus"}
	if !slices.Equal(a.got, want) || !slices.Equal(b.got, want) || len(hidden.got) != 0 {
		t.Errorf("got %q, %q and %q", a.got, b.got, hidden.got)
	}
}

// list is a page that can go to one of its things.
type list struct {
	page
	c *screen.Ctx
}

func (l *list) Start(c *screen.Ctx) tea.Cmd { l.c = c; return nil }
func (l *list) Open(ref string) tea.Cmd {
	l.got = append(l.got, "open "+ref)
	return l.c.After("read "+ref, 0)
}

func TestOneTabOpensAnother(t *testing.T) {
	inbox, orders, plain := &page{title: "Inbox"}, &list{page: page{title: "Orders"}}, &page{title: "Plain"}
	secret := &list{page: page{title: "Secret"}}
	to := map[string]Open{"o": {"Orders", "42"}, "p": {"Plain", "1"}, "s": {"Secret", "7"}, "u": {"Nowhere", "7"}}
	inbox.on = func(k string, _ *screen.Ctx) tea.Cmd { return func() tea.Msg { return to[k] } }
	of := func(l *list) Tab { return Tab{New: func() screen.Screen { return l }} }
	hidden := of(secret)
	hidden.Needs = "secret"
	s := newStage(t, as("ram", false), nil, tabOf(inbox), of(orders), tabOf(plain), hidden)
	s.press("o")
	s.has("Orders of ram")
	if !slices.Equal(orders.got, []string{"open 42", "read 42"}) {
		t.Errorf("the orders got %q", orders.got)
	}
	s.press("1", "p") // a screen that is no Opener just opens
	s.has("Plain of ram")
	if len(plain.got) != 0 {
		t.Errorf("the plain screen got %q", plain.got)
	}
	for k, name := range map[string]string{"s": "Secret", "u": "Nowhere"} {
		s.press("1", k)
		s.has("Inbox of ram", "✕ you have no tab "+name)
		s.pass(5 * time.Second)
		s.lacks("you have no tab")
	}
	if len(secret.got) != 0 {
		t.Errorf("a hidden screen got %q", secret.got)
	}
	// Too late: the person is on another tab, perhaps in the middle of a text.
	s.press("3")
	s.send(tabMsg{s.tabs[0], s.tabs[0].gen, to["o"]})
	s.has("Plain of ram")
}

func TestNotices(t *testing.T) {
	a, b := &page{title: "One"}, &page{title: "Two"}
	b.on = func(k string, c *screen.Ctx) tea.Cmd {
		return tea.Sequence(c.Toast("saved\x1b[2J\nmore", k == "x"), func() tea.Msg { return screen.WakeMsg{Key: "then"} })
	}
	s := newStage(t, as("ram", false, "two"), nil, tabOf(a), needs("two", b))
	s.press("2")
	_, cmd := s.Update(kit.Key("s"))
	s.press("1")
	// bubbletea runs a sequence itself; here its parts must be this tab's.
	seq := cmd()
	for _, c := range *asCmds(t, seq) {
		s.run(c)
	}
	s.has("✓ saved")
	s.lacks("more")
	if !slices.Contains(b.got, "then") || slices.Contains(a.got, "then") {
		t.Errorf("the end of a sequence went to %q and %q", a.got, b.got)
	}
	s.pass(5 * time.Second)
	s.lacks("saved")
	s.see = as("ram", false)
	s.pass(time.Minute)
	s.send(tabMsg{s.tabs[1], s.tabs[1].gen, screen.ToastMsg{Text: "secret"}})
	s.lacks("secret")
}

func TestTheLineAboutTheFleet(t *testing.T) {
	p := &page{title: "One"}
	s := newStage(t, as("ram", false, "one"), nil, needs("one", p))
	s.has("● live")
	s.suspect.Store(true) // a request got no answer, and the fleet does answer
	n := s.n
	s.pass(3 * time.Second)
	if s.n != n+1 {
		t.Errorf("asked %d times after a failed request, want 1", s.n-n)
	}
	s.lacks("cannot reach")

	s.suspect.Store(true)
	s.err = errors.New("dial tcp: connection refused\x1b[2J")
	s.pass(3 * time.Second)
	s.has("▲ cannot reach the fleet", "trying again in", "connection refused", "offline", "One of ram")
	n = s.n
	s.pass(5 * time.Minute)
	if d := s.n - n; d < 15 || d > 30 {
		t.Errorf("asked %d times in 5 minutes away", d)
	}
	s.err = &screen.StatusError{Status: 401, Text: "token expired"}
	s.pass(20 * time.Second)
	s.has("sign in again", "token e", "refused", "One of ram")
	s.err = &screen.StatusError{Status: 403, Text: "not a member"}
	s.pass(20 * time.Second)
	s.has("the fleet refuses you", "not a member")
	s.lacks("One of ram")
	s.err = nil
	s.pass(20 * time.Second)
	s.has("● live", "One of ram")
	s.lacks("▲")
}

func TestAnotherPersonSeesNothingOfTheOneBefore(t *testing.T) {
	var made []*page
	tab := Tab{New: func() screen.Screen { p := &page{title: "Chat"}; made = append(made, p); return p }}
	s := newStage(t, as("ram", false), nil, tab)
	s.press("a")
	old := s.tabs[0].gen
	s.err = &screen.StatusError{Status: 401}
	s.pass(time.Minute)
	s.err, s.see = nil, as("sita", false)
	s.pass(time.Minute)
	if len(made) != 2 || made[0].life.Err() == nil || made[1].life.Err() != nil {
		t.Fatalf("%d screens made; the old one's requests must end, the new one's not", len(made))
	}
	s.send(tabMsg{s.tabs[0], old, screen.WakeMsg{Key: "ram's answer"}})
	s.send(tabMsg{s.tabs[0], old, screen.ToastMsg{Text: "ram's notice"}})
	s.has("Chat of sita")
	s.lacks("ram")
	if len(made[1].got) != 0 {
		t.Errorf("the new screen got %q", made[1].got)
	}
}

func TestHTTP(t *testing.T) {
	var auth atomic.Value
	auth.Store("Bearer one")
	changed := make(chan struct{})
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the token went elsewhere") }))
	defer elsewhere.Close()
	held := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != auth.Load() {
			t.Errorf("%s: Authorization %q", r.URL, r.Header.Get("Authorization"))
		}
		switch r.URL.RequestURI() {
		case "/v1/x/releases/board?wait=50s":
			w.Header().Set("ETag", `"2"`)
			switch r.Header.Get("If-None-Match") {
			case `"1"`: // held until there is news
				held <- struct{}{}
				<-changed
			case `"2"`:
				w.WriteHeader(http.StatusNotModified)
				return
			}
			_, _ = io.WriteString(w, "news")
		case "/v1/x/releases/gone":
			http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
		case "/v1/x/releases/ship":
			b, _ := io.ReadAll(r.Body)
			_, _ = io.WriteString(w, r.Method+" "+r.Header.Get("Content-Type")+" "+string(b))
		case "/v1/x/releases/hang":
			held <- struct{}{}
			<-r.Context().Done()
		}
	}))
	defer srv.Close()
	var bad atomic.Bool
	life, end := context.WithCancel(t.Context())
	c := screen.Ctx{Life: life, Transport: watched{HTTP{Base: srv.URL + "/v1/x/releases/", Header: func(context.Context) (http.Header, error) {
		return http.Header{"Authorization": {auth.Load().(string)}}, nil
	}}, &bad}}
	got := make(chan screen.ReplyMsg, 1)
	go func() { got <- c.Watch("w", "board?wait=50s", `"1"`)().(screen.ReplyMsg) }()
	<-held
	select {
	case m := <-got:
		t.Fatalf("the held request came back: %+v", m)
	case <-time.After(50 * time.Millisecond):
	}
	close(changed)
	if m := <-got; m.Err != nil || string(m.Body) != "news" || m.ETag != `"2"` {
		t.Errorf("a held request: %+v", m)
	}
	auth.Store("Bearer two")
	if m := c.Watch("w", "/board?wait=50s", `"2"`)().(screen.ReplyMsg); m.Err != nil || m.Status != http.StatusNotModified {
		t.Errorf("nothing new: %+v", m)
	}
	if m := c.Post("p", "ship", map[string]int{"n": 1})().(screen.ReplyMsg); string(m.Body) != `POST application/json {"n":1}` {
		t.Errorf("a post: %+v", m)
	}
	if m := c.Get("g", "gone")().(screen.ReplyMsg); m.Status != http.StatusTemporaryRedirect || m.Err == nil {
		t.Errorf("a redirect: %+v", m)
	}
	root := screen.Ctx{Transport: HTTP{Base: srv.URL, Header: c.Transport.(watched).Transport.(HTTP).Header}}
	if m := root.Post("p", "/v1/x/releases/ship", 1)().(screen.ReplyMsg); m.Err != nil || string(m.Body) != "POST application/json 1" {
		t.Errorf("a whole path: %+v", m)
	}
	go func() { got <- c.Get("h", "hang")().(screen.ReplyMsg) }()
	<-held
	end()
	if m := <-got; m.Err == nil || bad.Load() {
		t.Errorf("a request given up: %+v, counted as a failure: %v", m, bad.Load())
	}
	c.Life = t.Context()
	srv.Close()
	if m := c.Get("g", "ship")().(screen.ReplyMsg); m.Err == nil || !bad.Load() {
		t.Errorf("no server: %+v, counted as a failure: %v", m, bad.Load())
	}
}

func TestOptions(t *testing.T) {
	ok := tabOf(&page{})
	ask := func(context.Context) (Seen, error) { return Seen{}, nil }
	k := func(s string) Tab { x := ok; x.Key = s; return x }
	for _, o := range []Options{{}, {Name: "x", Tabs: []Tab{ok}}, {Name: "x", Ask: ask}, {Name: "x", Ask: ask, Tabs: []Tab{{}}},
		{Name: "x", Ask: ask, Tabs: []Tab{k("a")}}, {Name: "x", Ask: ask, Tabs: []Tab{k("A"), k("A")}}} {
		if Run(t.Context(), o) == nil {
			t.Errorf("%+v was taken", o)
		}
	}
}

// The whole program, on made-up terminal pipes.
func TestRun(t *testing.T) {
	in, keys := io.Pipe()
	out := &seenText{want: "Home of ram", hit: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		done <- Run(t.Context(), Options{Name: "ship", Tabs: []Tab{tabOf(&page{title: "Home"})}, in: in, out: out,
			Ask: func(context.Context) (Seen, error) { return as("ram", false), nil }})
	}()
	select {
	case <-out.hit:
	case <-time.After(20 * time.Second):
		t.Fatal("the screen was not drawn")
	}
	_, _ = io.WriteString(keys, "q")
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("q did not end it")
	}
}

type seenText struct {
	want string
	all  strings.Builder
	hit  chan struct{}
	once bool
}

func (s *seenText) Write(b []byte) (int, error) {
	s.all.Write(b)
	if !s.once && strings.Contains(ansi.Strip(s.all.String()), s.want) {
		s.once = true
		close(s.hit)
	}
	return len(b), nil
}

// A module that is not this one, without a workspace, builds a program for
// each system.
func TestAnotherModuleBuildsIt(t *testing.T) {
	if testing.Short() {
		t.Skip("builds three programs")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	// What go get writes for an importer: this module, and what it requires.
	text := regexp.MustCompile(`(?m)^(module|replace) .*$|^.*JuliusBrussee.*$`).ReplaceAllString(string(mod), "")
	text = "module example.com/ship\n" + text + "\nrequire github.com/MelloB1989/karmax/fleet v0.0.0\nreplace github.com/MelloB1989/karmax/fleet => " + root + "\n"
	sum, err := os.ReadFile(filepath.Join(root, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{"go.mod": []byte(text), "go.sum": sum, "main.go": []byte(foreign)} {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, sys := range []string{"linux/amd64", "darwin/arm64", "windows/amd64"} {
		t.Run(strings.ReplaceAll(sys, "/", "-"), func(t *testing.T) {
			t.Parallel()
			goos, arch, _ := strings.Cut(sys, "/")
			c := exec.Command("go", "build", "-o", filepath.Join(t.TempDir(), "ship"), ".")
			c.Dir = dir
			c.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=", "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+arch)
			if out, err := c.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}

const foreign = `package main

import (
	"context"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/ext/screen"
	"github.com/MelloB1989/karmax/fleet/ext/shell"
)

type home struct{}

func (home) Title() string                          { return "Home" }
func (home) Update(tea.Msg, *screen.Ctx) tea.Cmd    { return nil }
func (home) View(c *screen.Ctx, w, h int) string    { return "hello " + c.Me.Name }
func (home) Help() []key.Binding                    { return nil }
func (home) Capturing() bool                        { return false }
func (home) Count() int                             { return 2 }

func main() {
	err := shell.Run(context.Background(), shell.Options{Name: "ship", Version: "v1", Tabs: []shell.Tab{
		{Transport: shell.HTTP{Base: "http://127.0.0.1:1/v1/x/home"}, New: func() screen.Screen { return home{} }},
	}, Ask: func(context.Context) (shell.Seen, error) { return shell.Seen{Me: screen.Me{Name: "ram"}}, nil }})
	if err != nil {
		panic(err)
	}
}
`

// asCmds is the commands of a sequence, whose type bubbletea keeps to itself.
func asCmds(t *testing.T, m tea.Msg) *[]tea.Cmd {
	t.Helper()
	v := reflect.ValueOf(m)
	if v.Kind() != reflect.Slice {
		t.Fatalf("%T is no sequence", m)
	}
	out := make([]tea.Cmd, v.Len())
	for i := range out {
		out[i] = v.Index(i).Interface().(tea.Cmd)
	}
	return &out
}
