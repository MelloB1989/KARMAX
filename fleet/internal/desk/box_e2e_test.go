package desk

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// BoxDesk is a real desk on a tmux socket of its own with one session,
// lead-shop, whose claude has an input box: it takes any number of messages,
// and what a person types there stays. For the end-to-end test in desk_test:
// keys types at its terminal, screen is what one sees there.
func BoxDesk(t *testing.T) (m *Manager, keys func(...string), screen func() string) {
	d := newTestDesk(t)
	cdir := filepath.Join(d.home, ".claude")
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	testexec.WriteScript(t, d.Claude, `#!/bin/sh
stty raw -echo
mkdir -p '`+cdir+`/sessions' '`+cdir+`/projects/x'
printf '{"pid":%d,"sessionId":"%s","status":"idle","name":"x"}\n' $$ "$2" > '`+cdir+`/sessions/'$$.json
FAKE_BOX_LOG='`+cdir+`/projects/x/'$2.jsonl '`+bin+`' -test.run '^TestFakeTerminalBox$'
`)
	name := d.create(fleetapi.DeskCreate{Name: "lead-shop", Label: "lead shop", Dir: "~/code", Command: "claude"}).Name
	return d.Manager, func(k ...string) { d.tmux(append([]string{"send-keys", "-t", "=" + name + ":"}, k...)...) },
		func() string { return d.tmux("capture-pane", "-p", "-t", "="+name+":") }
}

// TestFakeTerminalBox is no test: it is BoxDesk's claude. Ctrl+U empties its box.
func TestFakeTerminalBox(t *testing.T) {
	log := os.Getenv("FAKE_BOX_LOG")
	if log == "" {
		t.Skip("the fake claude's, not a test")
	}
	box, n := "", 0
	draw := func() {
		fmt.Print("\x1b[?2004h\x1b[H\x1b[2J" + rule + "\r\n❯ " + strings.ReplaceAll(box, "\n", "\r\n  ") + "\r\n" + rule + "\r\n")
	}
	draw()
	in, paste := bufio.NewReader(os.Stdin), false
	for {
		r, _, err := in.ReadRune()
		if err != nil {
			return
		}
		switch {
		case r == '\x1b':
			s, err := in.ReadString('~') // a paste's beginning or end
			if err != nil {
				return
			}
			paste = s == "[200~"
		case r == '\r' && !paste:
			if strings.TrimSpace(box) == "" {
				continue
			}
			n++
			line, _ := json.Marshal(map[string]any{"type": "user", "uuid": fmt.Sprintf("u%d", n), "timestamp": time.Now().UTC(), "message": map[string]any{"content": strings.TrimSpace(box)}})
			f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			f.Write(append(line, '\n'))
			f.Close()
			box = ""
		case r == '\x15':
			box = ""
		case r == '\r':
			box += "\n"
		default:
			box += string(r)
		}
		if !paste && in.Buffered() == 0 {
			draw()
		}
	}
}
