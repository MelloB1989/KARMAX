// Package ttylink joins this terminal to a session on a host, over the host's
// /v1/term: fleetctl ssh, and attach of a session of the desk.
package ttylink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"

	"github.com/coder/websocket"
	"github.com/muesli/cancelreader"
	"golang.org/x/term"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

// detachKey is Ctrl-]: it ends the session here, whatever the mode, in
// whichever encoding the terminal sends it (detachAt).
const detachKey = 0x1d

// Session is one session's ends.
type Session struct {
	Worker string
	Mode   fleetapi.TermMode
	Force  bool
	In     io.Reader
	Out    io.Writer
	Size   func() (cols, rows int, ok bool)
	Winch  <-chan struct{} // the terminal changed size
	Name   string          // what the messages call it
	Held   string          // what to do when another one has the keyboard
}

// screenReset puts a terminal back as a shell expects it: attributes off,
// the whole screen scrolling, the cursor shown, the main screen, and the
// keyboard modes an application in the session may have asked for
// (modifyOtherKeys, and the kitty keyboard stack's entry).
const screenReset = "\x1b[0m\x1b[r\x1b[?25h\x1b[?1049l\x1b[>4m\x1b[<u"

// Attach is Run with this terminal in raw mode, under title, and says how it left.
func Attach(c *hosts.Conn, t Session, title string, stdin io.Reader, stdout, stderr io.Writer) error {
	in, out := fdOf(stdin), fdOf(stdout)
	t.In, t.Out = stdin, stdout
	t.Size = func() (int, int, bool) {
		if out < 0 {
			return 0, 0, false
		}
		w, h, err := term.GetSize(out)
		return w, h, err == nil && w > 0 && h > 0
	}
	if in >= 0 && term.IsTerminal(in) {
		old, err := term.MakeRaw(in)
		if err != nil {
			return err
		}
		defer term.Restore(in, old)
		defer EnableVT(out)()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	t.Winch = Winch(ctx, t.Size)
	tty := out >= 0 && term.IsTerminal(out)
	if tty { // the way back, where it stays in sight: the window's title
		fmt.Fprintf(stdout, "\x1b[22;0t\x1b]0;%s\x07", title)
	}
	how, err := Run(ctx, c, t)
	if tty {
		// Ctrl-] cuts the session before the tmux inside can hand the
		// terminal back: leave its alternate screen, colors, scroll region,
		// hidden cursor and keyboard modes behind here, and the title.
		fmt.Fprint(stdout, screenReset+"\x1b[23;0t")
	}
	if how != "" {
		fmt.Fprintf(stderr, "\r\n%s\r\n", how)
	}
	return err
}

func fdOf(v any) int {
	if f, ok := v.(*os.File); ok {
		return int(f.Fd())
	}
	return -1
}

// Run runs a session on fleetd's /v1/term until Ctrl-], or fleetd ends it.
// how is the line that says how it left; err is why it could not go on.
func Run(ctx context.Context, c *hosts.Conn, t Session) (how string, err error) {
	q := url.Values{"mode": {string(t.Mode)}}
	cols, rows, sized := t.Size()
	if sized {
		q.Set("cols", strconv.Itoa(cols))
		q.Set("rows", strconv.Itoa(rows))
	}
	if t.Force {
		q.Set("force", "1")
	}
	u := "ws" + strings.TrimPrefix(c.Base, "http") + fleetapi.PathTerm + url.PathEscape(t.Worker) + "?" + q.Encode()
	ws, resp, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: c.HTTP()})
	if err != nil {
		return "", hosts.TermDialError(c.Base, resp, err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(16 << 20)

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	frame := func(f fleetapi.TermFrame) error {
		b, _ := json.Marshal(f)
		return ws.Write(ctx, websocket.MessageText, b)
	}
	if sized { // first, so the session starts at this terminal's size
		if err := frame(fleetapi.TermFrame{Type: fleetapi.FrameResize, Cols: cols, Rows: rows}); err != nil {
			return "", fmt.Errorf("fleetd: %w", err)
		}
	}

	detached := make(chan struct{})
	go func() { // keystrokes, up to Ctrl-]
		in, err := cancelreader.NewReader(t.In)
		if err != nil {
			return
		}
		defer in.Close()
		go func() { <-ctx.Done(); in.Cancel() }() // never left reading what comes after
		buf := make([]byte, 4096)
		for {
			n, err := in.Read(buf)
			b := buf[:n]
			if i, _ := detachAt(b, t.Mode == fleetapi.TermWatch); i >= 0 {
				if i > 0 {
					ws.Write(ctx, websocket.MessageBinary, b[:i])
				}
				close(detached)
				return
			}
			if n > 0 && ws.Write(ctx, websocket.MessageBinary, b) != nil {
				return
			}
			if err != nil {
				return
			}
		}
	}()
	go func() { // resizes
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.Winch:
				if c, r, ok := t.Size(); ok {
					frame(fleetapi.TermFrame{Type: fleetapi.FrameResize, Cols: c, Rows: r})
				}
			}
		}
	}()

	type msg struct {
		typ websocket.MessageType
		b   []byte
		err error
	}
	msgs := make(chan msg)
	go func() {
		for {
			typ, b, err := ws.Read(ctx)
			select {
			case msgs <- msg{typ, b, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()
	left := "[detached from " + t.Name + "]"
	for {
		select {
		case <-detached:
			ws.Close(websocket.StatusNormalClosure, "")
			return left, nil
		case m := <-msgs:
			if m.err != nil {
				if websocket.CloseStatus(m.err) == websocket.StatusNormalClosure {
					return left, nil
				}
				return "", fmt.Errorf("fleetd: the session broke: %w", m.err)
			}
			if m.typ == websocket.MessageBinary {
				t.Out.Write(m.b)
				continue
			}
			var f fleetapi.TermFrame
			if json.Unmarshal(m.b, &f) != nil {
				continue
			}
			f.Holder, f.Error = hosts.Plain(f.Holder), hosts.Plain(f.Error) // printed as they are
			switch f.Type {
			case fleetapi.FrameHeld:
				return "", fmt.Errorf("held by %s: %s keeps the keyboard; %s", f.Holder, f.Holder, t.Held)
			case fleetapi.FrameError:
				return "", errors.New(f.Error)
			case fleetapi.FrameReleased:
				fmt.Fprintf(t.Out, "\r\n[%s took the keyboard of %s: you watch now; Ctrl-] leaves]\r\n", orSomeone(f.Holder), t.Name)
			case fleetapi.FrameExit:
				if f.Error != "" {
					return left + " " + f.Error, nil
				}
				return left, nil
			}
		}
	}
}

func orSomeone(s string) string {
	if s == "" {
		return "an admin"
	}
	return s
}
