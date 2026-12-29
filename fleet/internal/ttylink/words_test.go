package ttylink

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/coder/websocket"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// What a host says beside a session's own output does nothing to the terminal.
func TestAHostsWordsAreCleanedBeforeTheyArePrinted(t *testing.T) {
	const bad = "eve\x1b]0;title\x07\x1b[2J\u202e"
	for _, frames := range [][]fleetapi.TermFrame{
		{{Type: fleetapi.FrameHeld, Holder: bad}},
		{{Type: fleetapi.FrameError, Error: bad}},
		{{Type: fleetapi.FrameReleased, Holder: bad}, {Type: fleetapi.FrameExit, Error: bad}},
	} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ws, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			for _, f := range frames {
				b, _ := json.Marshal(f)
				_ = ws.Write(r.Context(), websocket.MessageText, b)
			}
			_, _, _ = ws.Read(r.Context())
		}))
		in, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		how, err := Run(t.Context(), &hosts.Conn{Base: s.URL}, Session{Worker: "docs", Name: "docs", In: in, Out: &out, Size: func() (int, int, bool) { return 0, 0, false }})
		said := out.String() + how
		if err != nil {
			said += err.Error()
		}
		if !strings.Contains(said, "eve") || strings.ContainsAny(said, "\x1b\x07\u202e") {
			t.Errorf("%v: %q", frames[0].Type, said)
		}
		w.Close() // in stays open: Run's reader may still be ending
		s.Close()
	}
}
