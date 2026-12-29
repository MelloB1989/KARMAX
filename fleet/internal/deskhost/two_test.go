//go:build unix

package deskhost

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/coder/websocket"

	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// viewer is one client at a session's terminal.
type viewer struct {
	ws     *websocket.Conn
	mu     sync.Mutex
	screen bytes.Buffer
	frames []fleetapi.TermFrame
}

func (r *rig) look(from string, mode fleetapi.TermMode, force bool) *viewer {
	r.t.Helper()
	q := url.Values{"mode": {string(mode)}, "cols": {"80"}, "rows": {"24"}}
	if force {
		q.Set("force", "1")
	}
	c, base, head := http.DefaultClient, "ws://"+r.loopback, http.Header{"Authorization": {"Bearer " + r.token}}
	if from != "" {
		if r.lp == nil {
			r.lp = <-r.tail
		}
		p := r.lp
		c = &http.Client{Transport: &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) { return p.dial(from) }}}
		base, head = "ws://"+p.addr.String(), nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.t.Cleanup(cancel)
	ws, _, err := websocket.Dial(ctx, base+fleetapi.PathTerm+url.PathEscape(fleetapi.DeskWorker("docs"))+"?"+q.Encode(), &websocket.DialOptions{HTTPClient: c, HTTPHeader: head})
	if err != nil {
		r.t.Fatal(err)
	}
	ws.SetReadLimit(1 << 22)
	v := &viewer{ws: ws}
	go func() {
		for {
			kind, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			v.mu.Lock()
			if kind == websocket.MessageText {
				var f fleetapi.TermFrame
				_ = json.Unmarshal(b, &f)
				v.frames = append(v.frames, f)
			} else {
				v.screen.Write(b)
			}
			v.mu.Unlock()
		}
	}()
	return v
}

func (v *viewer) types(t *testing.T, s string) {
	t.Helper()
	if err := v.ws.Write(context.Background(), websocket.MessageBinary, []byte(s)); err != nil {
		t.Fatal(err)
	}
}

func (v *viewer) sees(text string) func() bool {
	return func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		return strings.Contains(ansi.Strip(v.screen.String()), text)
	}
}

func (v *viewer) told(kind string) func() bool {
	return func() bool {
		v.mu.Lock()
		defer v.mu.Unlock()
		for _, f := range v.frames {
			if f.Type == kind {
				return true
			}
		}
		return false
	}
}

// Two clients at one session of one host, on a real tmux and a made-up
// claude: one types, the other watches, and force changes them over. Both
// see the same screen all the while.
func TestTwoClientsAtOneSession(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("no tmux here")
	}
	socket := fmt.Sprintf("fleetdesk-test-%d", time.Now().UnixNano())
	t.Cleanup(func() {
		at, _ := exec.Command("tmux", "-L", socket, "display-message", "-p", "#{socket_path}").Output()
		_ = exec.Command("tmux", "-L", socket, "kill-server").Run()
		if p := strings.TrimSpace(string(at)); filepath.Base(p) == socket {
			_ = os.Remove(p) // tmux leaves it
		}
	})
	home := t.TempDir()
	claude := filepath.Join(home, "claude")
	testexec.WriteScript(t, claude, "#!/bin/sh\necho made-up claude is up\nwhile read -r l; do echo \"heard <$l>\"; done\n")
	r := start(t, adasTailnet(), func(o *Options) {
		set := o.desk
		o.desk = func(m *desk.Manager) {
			set(m)
			m.Tmux, m.Shell, m.Socket, m.Claude, m.Home = "tmux", "/bin/sh", socket, claude, home
		}
	})
	if code, b := r.owner("POST", "/v1/desk", fmt.Sprintf(`{"name":"docs","dir":%q,"command":"claude"}`, home)); code != 200 {
		t.Fatalf("%d %s", code, b)
	}
	one := r.look(laptopIP, fleetapi.TermType, false)
	until(t, "the first sees the session", one.sees("made-up claude is up"))
	one.types(t, "alpha\r")
	until(t, "the first is heard", one.sees("heard <alpha>"))

	refused := r.look("", fleetapi.TermType, false)
	until(t, "the second is told that another one types", refused.told(fleetapi.FrameHeld))
	watch := r.look("", fleetapi.TermWatch, false)
	until(t, "the second sees what is there", watch.sees("heard <alpha>"))
	watch.types(t, "nobody\r")
	one.types(t, "beta\r")
	until(t, "the second sees the first type", watch.sees("heard <beta>"))
	if one.sees("nobody")() || watch.sees("nobody")() {
		t.Error("who watches was heard")
	}

	two := r.look("", fleetapi.TermType, true)
	until(t, "the first is told that it lost the keyboard", one.told(fleetapi.FrameReleased))
	two.types(t, "gamma\r")
	until(t, "the second is heard", two.sees("heard <gamma>"))
	until(t, "the first sees the second type", one.sees("heard <gamma>"))
	one.types(t, "nobody\r")
	two.types(t, "delta\r")
	until(t, "both see the same", func() bool { return one.sees("heard <delta>")() && two.sees("heard <delta>")() })
	if one.sees("nobody")() || two.sees("nobody")() {
		t.Error("the first is heard after it lost the keyboard")
	}
}
