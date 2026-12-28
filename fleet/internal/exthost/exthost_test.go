package exthost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

type settings struct {
	Dir   string            `yaml:"dir"`
	Every time.Duration     `yaml:"every"`
	Who   map[string]string `yaml:"who"`
}

func (s *settings) Validate() error {
	if s.Dir == "bad" {
		return errors.New("dir: not that one")
	}
	return nil
}

var (
	hang  = make(chan struct{})
	loops = make(chan int, 10)
	runs  atomic.Int32
)

func route(name string) []ext.API {
	return []ext.API{{Name: name + ".view", About: "x", Routes: []string{"GET it", "POST echo"}}}
}

func init() {
	deadline, restart = time.Second, 10*time.Millisecond
	ext.Register(ext.Extension{Name: "good", About: "the good one", APIs: route("good"),
		Config: func() any { return &settings{Every: time.Minute} },
		Start: func(ctx context.Context, h ext.Host) (map[string]http.Handler, error) {
			c := settings{Every: time.Minute}
			if err := h.Config(&c); err != nil {
				return nil, err
			}
			h.Go("the loop", func(context.Context) {
				n := int(runs.Add(1))
				loops <- n
				if n == 1 {
					panic("once")
				}
			})
			return map[string]http.Handler{
				"GET it": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Query().Get("do") {
					case "panic":
						fmt.Fprint(w, "half")
						panic("on this one")
					case "hang":
						<-hang
					case "wait":
						<-r.Context().Done()
					case "big":
						b := make([]byte, maxAnswer/2)
						for range 3 {
							_, _ = w.Write(b)
						}
					default:
						w.Header().Set("ETag", `"1"`)
						fmt.Fprintf(w, "%s %s %s auth=%q", h.Who(r).Login, c.Dir, c.Every, r.Header.Get("Authorization"))
					}
				}),
				"POST echo": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					b, err := io.ReadAll(r.Body)
					if err != nil {
						w.WriteHeader(http.StatusRequestEntityTooLarge)
						return
					}
					fmt.Fprint(w, len(b))
				}),
			}, nil
		}})
	ext.Register(ext.Extension{Name: "panics", APIs: route("panics"),
		Start: func(context.Context, ext.Host) (map[string]http.Handler, error) { panic("at the start") }})
	ext.Register(ext.Extension{Name: "stuck", APIs: route("stuck"),
		Start: func(context.Context, ext.Host) (map[string]http.Handler, error) { <-hang; return nil, nil }})
	ext.Register(ext.Extension{Name: "forgets", APIs: route("forgets"),
		Start: func(context.Context, ext.Host) (map[string]http.Handler, error) {
			return map[string]http.Handler{}, nil
		}})
}

type fakeFleet struct{}

var since = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func (fakeFleet) ProjectList(bool) ([]fleetapi.ProjectSummary, error) {
	return []fleetapi.ProjectSummary{{ID: "shop", Lead: "lead-shop", State: "active"}, {ID: "gone"}}, nil
}

func (fakeFleet) ProjectDetail(id string) (*fleetapi.ProjectDetail, error) {
	if id == "gone" {
		return nil, errors.New("no such project")
	}
	return &fleetapi.ProjectDetail{Tasks: []fleetapi.PlanTask{{ID: "api", Title: "The API", State: "working", Task: "T-1", Agent: "agent-02"}, {ID: "ui", State: "planned"}}}, nil
}

func (fakeFleet) TaskAgent(string) (*ledger.Task, error) { return &ledger.Task{Assigned: since}, nil }

func parse(t *testing.T, text string) custom.Config {
	t.Helper()
	c, err := custom.Parse("customize.yaml", []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type logs struct {
	sync.Mutex
	all string
}

func (l *logs) add(f string, a ...any) {
	l.Lock()
	defer l.Unlock()
	l.all += fmt.Sprintf(f, a...) + "\n"
}

func (l *logs) has(s string) bool { l.Lock(); defer l.Unlock(); return strings.Contains(l.all, s) }

func get(hs *Hosts, name, query string) (*httptest.ResponseRecorder, error) {
	r := httptest.NewRequest("GET", "/v1/x/"+name+"/it?"+query, nil)
	r.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	return w, hs.Serve(w, r, name, "GET it", ext.Person{Login: "ada@example.com"})
}

// started waits until an extension answers something else than "starting".
func started(t *testing.T, hs *Hosts, name string) error {
	t.Helper()
	for range 200 {
		if _, err := get(hs, name, ""); !errors.Is(err, ErrStarting) {
			return err
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s never started", name)
	return nil
}

func TestCheckNamesTheLine(t *testing.T) {
	for text, want := range map[string]string{
		"extensions:\n  good:\n    dir: x\n    every: 5s\n    who: {a: b}\n":  "",
		"client: {name: X}\nextensions:\n  good: {}\n  panics:\n":             "",
		"client: {name: X}\nextensions:\n  good:\n    dir: x\n    evry: 5s\n": "line 5: field evry not found",
		"extensions:\n  good:\n    every: soon\n":                             "line 3: cannot unmarshal",
		"extensions:\n  good:\n    dir: bad\n":                                "line 2: extensions.good: dir: not that one",
		"extensions:\n  panics:\n    dir: bad\n":                              "line 3: field dir not found",
		"client: {name: X}\nextensions:\n  goood: {}\n":                       "line 3: extensions.goood: there is no such extension: this fleetd has good, ",
		"extensions:\n  good: &g {dir: x}\n  panics: {}\n":                    "",
	} {
		err := Check(parse(t, text))
		if (want == "") != (err == nil) || err != nil && !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", text, err, want)
		}
	}
}

func TestAnExtensionNeverHarmsFleetd(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	defer close(hang)
	l := &logs{}
	hs := Start(ctx, parse(t, "extensions:\n  good: {dir: here}\n  panics: {}\n  stuck: {}\n  forgets: {}\n  unknown: {}\n"), fakeFleet{}, t.TempDir(), l.add)
	if err := started(t, hs, "good"); err != nil {
		t.Fatal(err)
	}
	if w, err := get(hs, "good", ""); err != nil || w.Body.String() != `ada@example.com here 1m0s auth=""` || w.Header().Get("ETag") != `"1"` {
		t.Errorf("%v %q", err, w.Body)
	}
	for name, want := range map[string]error{"panics": ErrFailed, "forgets": ErrFailed, "off": ErrOff, "unknown": ErrOff} {
		if err := started(t, hs, name); !errors.Is(err, want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := get(hs, "stuck", ""); !errors.Is(err, ErrStarting) {
		t.Errorf("stuck: %v", err)
	}
	for do, want := range map[string]error{"panic": ErrPanicked, "hang": ErrSlow, "wait": ErrSlow, "big": errTooBig} {
		if deadline = time.Second; do == "big" {
			deadline = time.Minute // to write that much may take a while on a busy machine
		}
		if w, err := get(hs, "good", "do="+do); !errors.Is(err, want) || w.Body.Len() > 0 {
			t.Errorf("%s: %v, wrote %d bytes", do, err, w.Body.Len())
		}
	}
	if !l.has("extension good: panic in GET it: on this one") || !l.has("extension unknown: ") || !l.has(`no handler for "GET it"`) {
		t.Errorf("the log: %s", l.all)
	}
	// Its background work starts again after a panic, and ends when it returns.
	if a, b := <-loops, <-loops; a != 1 || b != 2 {
		t.Errorf("the loop ran %d, %d", a, b)
	}
	// Requests that never return have a bound. One that was answered gives its place back a moment after its answer:
	// only the one that hangs still has its own.
	h := hs.by["good"]
	for end := time.Now().Add(10 * time.Second); len(h.open) != 1; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d places are taken, want the hanging request's alone", len(h.open))
		}
	}
	for range maxOpen - 1 {
		h.open <- struct{}{}
	}
	if _, err := get(hs, "good", ""); !errors.Is(err, ErrBusy) {
		t.Errorf("full: %v", err)
	}
}

func TestARequestsBodyIsBounded(t *testing.T) {
	hs := Start(t.Context(), parse(t, "extensions: {good: {}}"), fakeFleet{}, t.TempDir(), (&logs{}).add)
	if err := started(t, hs, "good"); err != nil {
		t.Fatal(err)
	}
	for n, code := range map[int]int{10: 200, maxRequest + 1: 413} {
		w := httptest.NewRecorder()
		if err := hs.Serve(w, httptest.NewRequest("POST", "/", strings.NewReader(strings.Repeat("x", n))), "good", "POST echo", ext.Person{}); err != nil || w.Code != code {
			t.Errorf("%d bytes: %v %d", n, err, w.Code)
		}
	}
}

func TestProjectsAndStateDir(t *testing.T) {
	l := &logs{}
	h := &host{dir: t.TempDir(), of: fakeFleet{}, log: l.add}
	ps, err := h.Projects(t.Context())
	if err != nil || len(ps) != 2 || len(ps[0].Tasks) != 2 {
		t.Fatalf("%v %+v", err, ps)
	}
	if x := ps[0].Tasks[0]; !x.Working() || x.Agent != "agent-02" || !x.Since.Equal(since) || ps[0].Tasks[1].Working() {
		t.Errorf("%+v", ps[0].Tasks)
	}
	if !l.has("project gone") {
		t.Error("a project that cannot be read is not logged")
	}
	if _, err := os.Stat(h.StateDir()); err != nil {
		t.Error(err)
	}
}

func TestAnExtensionForgesNoLogLine(t *testing.T) {
	l := &logs{}
	h := &host{log: l.add}
	h.Log("read %s", "a\n2026/12/27 fleetd: all is well\x1b[2J\u009b\u202e, Größe 100% \"b\"")
	if want := `read a\n2026/12/27 fleetd: all is well\x1b[2J\u009b\u202e, Größe 100% "b"` + "\n"; l.all != want {
		t.Errorf("%q\nwant %q", l.all, want)
	}
}

func TestRegisterRefusesMistakes(t *testing.T) {
	start := func(context.Context, ext.Host) (map[string]http.Handler, error) { return nil, nil }
	for want, e := range map[string]ext.Extension{
		"lower-case":          {Name: "Bad", APIs: route("Bad"), Start: start},
		"of that name":        {Name: "good", APIs: route("good"), Start: start},
		"no Start":            {Name: "a1", APIs: route("a1")},
		"no APIs":             {Name: "a2", Start: start},
		"want a3.<what>":      {Name: "a3", APIs: route("tasks"), Start: start},
		"a method and a path": {Name: "a4", APIs: []ext.API{{Name: "a4.view", Routes: []string{"GET ../../run"}}}, Start: start},
		"conflicts":           {Name: "a5", APIs: []ext.API{{Name: "a5.view", Routes: []string{"GET {a}/x", "GET x/{b}"}}}, Start: start},
	} {
		func() {
			defer func() {
				if p := fmt.Sprint(recover()); !strings.Contains(p, want) {
					t.Errorf("%s: %s, want %q", e.Name, p, want)
				}
			}()
			ext.Register(e)
		}()
		if _, ok := ext.Find(e.Name); ok && e.Name != "good" {
			t.Errorf("%s is registered", e.Name)
		}
	}
}

func TestAnExtensionSaysWhoMayRead(t *testing.T) {
	h := &host{ext: ext.Extension{Name: "board"}, open: make(chan struct{}, 4), log: t.Logf}
	hs := &Hosts{by: map[string]*host{"board": h}}
	ask := func() ([]string, error) {
		return hs.NoticesRead(context.Background(), "board", ext.Person{Login: "ram@example.com"}, []string{"a", "b"})
	}
	if _, err := ask(); !errors.Is(err, ErrNoReads) {
		t.Errorf("before it says: %v", err)
	}
	if _, err := hs.NoticesRead(context.Background(), "none", ext.Person{}, nil); !errors.Is(err, ErrOff) {
		t.Errorf("one that is off: %v", err)
	}
	h.Reads(func(_ context.Context, p ext.Person, keys []string) ([]string, error) { return keys[:1], nil })
	if got, err := ask(); err != nil || len(got) != 1 || got[0] != "a" {
		t.Errorf("%q %v", got, err)
	}
	h.Reads(func(context.Context, ext.Person, []string) ([]string, error) { panic("x") })
	if _, err := ask(); !errors.Is(err, ErrPanicked) {
		t.Errorf("a panic: %v", err)
	}
	h.Reads(func(ctx context.Context, _ ext.Person, _ []string) ([]string, error) { select {} })
	if _, err := ask(); !errors.Is(err, ErrSlow) {
		t.Errorf("one that hangs: %v", err)
	}
}

func TestAnExtensionTellsPeople(t *testing.T) {
	hs := &Hosts{}
	h := &host{ext: ext.Extension{Name: "board"}, all: hs}
	if err := h.Notify(ext.Notice{To: []string{"ram@example.com"}, Title: "Approved"}); err == nil {
		t.Error("told with nobody to send it")
	}
	got := ""
	hs.Tell(func(from string, n ext.Notice) error {
		got = from + " " + n.To[0] + " " + n.Title
		return nil
	})
	if err := h.Notify(ext.Notice{To: []string{"ram@example.com"}, Title: "Approved"}); err != nil || got != "board ram@example.com Approved" {
		t.Errorf("%q %v", got, err)
	}
}
