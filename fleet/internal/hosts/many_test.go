package hosts

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func fast(t *testing.T) {
	was := checkWait
	checkWait = 700 * time.Millisecond
	old := []time.Duration{lookEvery, pollWait, pollGrace, pollGap, pauseFirst, pauseMost}
	lookEvery, pollWait, pollGrace, pollGap, pauseFirst, pauseMost = 20*time.Millisecond, 2*time.Second, time.Second, 5*time.Millisecond, 10*time.Millisecond, 50*time.Millisecond
	t.Cleanup(func() {
		checkWait = was
		lookEvery, pollWait, pollGrace, pollGap, pauseFirst, pauseMost = old[0], old[1], old[2], old[3], old[4], old[5]
	})
}

// liveDesk is a host whose list the test changes; it waits as fleetd does.
type liveDesk struct {
	*box
	mu      sync.Mutex
	version int
	news    chan struct{}
	open    atomic.Int32 // connections
}

func newLiveDesk(t *testing.T, token string) *liveDesk {
	d := &liveDesk{version: 1, news: make(chan struct{})}
	plain := desk(token, "")
	d.box = &box{}
	d.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.box.mu.Lock()
		d.heads, d.paths = append(d.heads, r.Header.Clone()), append(d.paths, r.URL.Path)
		d.box.mu.Unlock()
		if r.URL.Path != fleetapi.PathDesk || r.Header.Get("Authorization") != "Bearer "+token {
			plain(w, r)
			return
		}
		d.mu.Lock()
		v, news := d.version, d.news
		d.mu.Unlock()
		if r.URL.Query().Get("since") == fmt.Sprint(v) {
			select {
			case <-news:
			case <-r.Context().Done():
				return
			case <-time.After(time.Second):
			}
			d.mu.Lock()
			v = d.version
			d.mu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(fleetapi.DeskList{Version: fmt.Sprint(v), Sessions: []fleetapi.DeskSession{{Name: fmt.Sprintf("s%d", v)}}})
	}))
	d.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		switch s {
		case http.StateNew:
			d.open.Add(1)
		case http.StateClosed, http.StateHijacked:
			d.open.Add(-1)
		}
	}
	d.Start()
	t.Cleanup(d.Close)
	return d
}

func (d *liveDesk) change() {
	d.mu.Lock()
	d.version++
	close(d.news)
	d.news = make(chan struct{})
	d.mu.Unlock()
}

func addLocal(t *testing.T, b *Book, name, base, token string) string {
	t.Helper()
	put(t, filepath.Join(os.Getenv("HOME"), fleetdToken), token)
	st, err := b.Add(soon(t), Host{Name: name, URL: base})
	if err != nil {
		t.Fatal(err)
	}
	return st.ID
}

// until waits for ok of what Many shows, woken by its changes alone.
func until(t *testing.T, m *Many, what string, ok func(map[string]HostDesk) bool) map[string]HostDesk {
	t.Helper()
	ctx := soon(t)
	for {
		ch := m.Changed()
		got := map[string]HostDesk{}
		for _, d := range m.Hosts() {
			got[d.Name] = d
		}
		if ok(got) {
			return got
		}
		select {
		case <-ch:
		case <-ctx.Done():
			t.Fatalf("%s: never; now %+v", what, got)
		}
	}
}

func has(d HostDesk, session string) bool {
	return d.State == StateUp && d.Desk != nil && len(d.Desk.Sessions) == 1 && d.Desk.Sessions[0].Name == session
}

func TestABadHostHoldsUpNoOther(t *testing.T) {
	endless := func(served *atomic.Int64, part string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			chunk := []byte(strings.Repeat(part, 4096))
			_, _ = io.WriteString(w, `{"scope":"full","routes":[],"sessions":[`)
			for r.Context().Err() == nil {
				n, err := w.Write(chunk)
				served.Add(int64(n))
				if err != nil {
					return
				}
			}
		}
	}
	onlyDesk := func(h http.HandlerFunc) http.HandlerFunc { // it is well until its list is asked for
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != fleetapi.PathDesk {
				desk("", "")(w, r)
				return
			}
			h(w, r)
		}
	}
	var served atomic.Int64
	silent := func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
	drip := func(w http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			_, _ = io.WriteString(w, " ")
			_ = http.NewResponseController(w).Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	for name, bad := range map[string]http.HandlerFunc{
		"refuses": nil, "silent": silent, "silent at its list": onlyDesk(silent), "drips": drip, "drips its list": onlyDesk(drip),
		"endless": endless(&served, " "), "endless list": onlyDesk(endless(&served, "{},")),
		"many small parts": onlyDesk(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"version":"1","sessions":[`+strings.Repeat("{},", 1<<20)+`{}]}`)
		}),
		"rubbish": onlyDesk(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "<html>") }),
	} {
		t.Run(name, func(t *testing.T) {
			fast(t)
			served.Store(0)
			b := emptyBook(t)
			x, y := newLiveDesk(t, "made-up-token-x"), newLiveDesk(t, "made-up-token-y")
			var turned atomic.Bool
			good := desk("made-up-token-z", "")
			z := newBox(t, func(w http.ResponseWriter, r *http.Request) {
				if turned.Load() {
					bad(w, r)
					return
				}
				good(w, r)
			})
			for n, h := range map[string]string{"x": x.URL, "y": y.URL, "z": z.URL} {
				addLocal(t, b, n, h, "made-up-token-"+n)
			}
			if bad == nil {
				z.Close()
			}
			turned.Store(true)
			before := runtime.NumGoroutine()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			m := b.Watch(ctx)
			until(t, m, "the first lists", func(d map[string]HostDesk) bool { return has(d["x"], "s1") && has(d["y"], "s1") })
			// The good ones' news comes at once while the bad one is still asked.
			for i := 2; i < 5; i++ {
				began := time.Now()
				x.change()
				y.change()
				want := fmt.Sprintf("s%d", i)
				got := until(t, m, "news", func(d map[string]HostDesk) bool { return has(d["x"], want) && has(d["y"], want) })
				if d := time.Since(began); d > 900*time.Millisecond { // less than any limit the bad host runs into
					t.Errorf("news took %s", d)
				}
				if got["z"].Desk != nil {
					t.Fatalf("%+v", got["z"])
				}
			}
			got := until(t, m, "the bad one is off", func(d map[string]HostDesk) bool { return d["z"].State == StateOff })
			if got["z"].Why == "" || got["z"].Seen.IsZero() || name == "many small parts" && !strings.Contains(got["z"].Why, "too many parts") {
				t.Errorf("%+v", got["z"])
			}
			cancel()
			m.wg.Wait()
			if strings.HasPrefix(name, "endless") {
				z.Close()
				// Each time it is asked, no more than the limit and what the sockets hold.
				if most := int64(z.requests()+1) * (maxList + 8<<20); served.Load() > most {
					t.Errorf("%d bytes were taken, in %d requests", served.Load(), z.requests())
				}
			}
			end := time.Now().Add(5 * time.Second)
			for (x.open.Load() > 0 || y.open.Load() > 0 || runtime.NumGoroutine() > before) && time.Now().Before(end) {
				time.Sleep(5 * time.Millisecond)
			}
			if x.open.Load() > 0 || y.open.Load() > 0 || runtime.NumGoroutine() > before {
				buf := make([]byte, 1<<16)
				t.Errorf("left over: %d and %d connections, %d goroutines before and %d after\n%s", x.open.Load(), y.open.Load(), before, runtime.NumGoroutine(), buf[:runtime.Stack(buf, true)])
			}
			for _, s := range []string{"made-up-token-x", "made-up-token-y"} {
				if z.saw(s) {
					t.Errorf("the bad host got %s", s)
				}
			}
		})
	}
}

// A host that goes off keeps its last list and says when it was seen; when it is back, its news comes.
func TestAHostGoesOffAndComesBack(t *testing.T) {
	fast(t)
	b := emptyBook(t)
	var off atomic.Bool
	good := desk("", "")
	x := newBox(t, func(w http.ResponseWriter, r *http.Request) {
		if off.Load() {
			c, _, _ := http.NewResponseController(w).Hijack()
			c.Close()
			return
		}
		good(w, r)
	})
	addLocal(t, b, "x", x.URL, tokA)
	ctx, cancel := context.WithCancel(context.Background())
	m := b.Watch(ctx)
	defer func() { cancel(); m.wg.Wait() }()
	until(t, m, "up", func(d map[string]HostDesk) bool { return has(d["x"], "s") })
	off.Store(true)
	d := until(t, m, "off", func(d map[string]HostDesk) bool { return d["x"].State == StateOff })["x"]
	if d.Desk == nil || d.At.IsZero() || d.Seen.IsZero() || strings.Contains(d.Why, tokA) {
		t.Fatalf("%+v", d)
	}
	off.Store(false)
	until(t, m, "back", func(d map[string]HostDesk) bool { return has(d["x"], "s") && d["x"].Why == "" })
}

func TestWatchFollowsTheBook(t *testing.T) {
	fast(t)
	b := emptyBook(t)
	x, y := newLiveDesk(t, "made-up-token-x"), newLiveDesk(t, "made-up-token-y")
	idX := addLocal(t, b, "x", x.URL, "made-up-token-x")
	ctx, cancel := context.WithCancel(context.Background())
	m := b.Watch(ctx)
	defer func() { cancel(); m.wg.Wait() }()
	if d := m.Hosts(); len(d) != 1 || d[0].Name != "x" {
		t.Fatalf("at once: %+v", d)
	}
	other := open(t) // as another process
	idY := addLocal(t, other, "y", y.URL, "made-up-token-y")
	until(t, m, "added", func(d map[string]HostDesk) bool { return has(d["y"], "s1") })
	if err := other.Rename(idY, "yy"); err != nil {
		t.Fatal(err)
	}
	until(t, m, "renamed", func(d map[string]HostDesk) bool { return has(d["yy"], "s1") && len(d) == 2 })
	if err := other.Remove(idX); err != nil {
		t.Fatal(err)
	}
	until(t, m, "removed", func(d map[string]HostDesk) bool { return len(d) == 1 })
	for end := time.Now().Add(5 * time.Second); x.open.Load() > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("a removed host is still connected")
		}
	}
}

func TestWatchHoldsBackOnAnotherTailnet(t *testing.T) {
	fast(t)
	b := emptyBook(t)
	ts := newTailscale(t, netA, map[string][]device{netA: {{id: "n1", name: "box-a", ip: "100.64.0.1"}}, netB: {}})
	pollWait = 15 * time.Second
	polled := make(chan struct{}, 100)
	x := newBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("since") != "" { // nothing new: it waits
			polled <- struct{}{}
			<-r.Context().Done()
			return
		}
		desk("", "")(w, r)
	})
	onTailnetAs(t, map[string]*box{"box-a." + netA + ":7878": x})
	if _, err := b.Add(soon(t), Host{URL: atA, Name: "x"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := b.Watch(ctx)
	defer func() { cancel(); m.wg.Wait() }()
	until(t, m, "up", func(d map[string]HostDesk) bool { return has(d["x"], "s") })
	<-polled // it is being asked, and would be for a long time
	began := time.Now()
	ts.set(netB)
	d := until(t, m, "another tailnet", func(d map[string]HostDesk) bool { return d["x"].State == StateNeedsSwitch })["x"]
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("it was asked for %s more", took)
	}
	if d.Desk == nil || !strings.Contains(d.Why, netB) {
		t.Fatalf("%+v", d)
	}
	ts.set(netA)
	until(t, m, "back", func(d map[string]HostDesk) bool { return has(d["x"], "s") })
}
