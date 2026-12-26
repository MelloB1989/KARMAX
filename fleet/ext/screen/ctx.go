package screen

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/MelloB1989/karmax/fleet/internal/tui/motion"
)

// Theme is the terminal's colors, for a dark or a light background.
type Theme struct {
	Dark bool
	// Act asks for something, Bad is wrong, OK is well, Accent marks a place.
	Act, Bad, OK, Accent color.Color
	// Text is what is read, Dim what stands beside it, Line rules and rails.
	Text, Dim, Line, Ground color.Color
}

// Motion is values that ease to their target. At rest under NoAnim.
type Motion = motion.Set

// NewMotion is a Motion for tests and demos.
func NewMotion(on bool) *Motion { return motion.New(on) }

// Ctx is what a screen draws from and acts through. The program owns it.
type Ctx struct {
	Now    time.Time
	Frame  int // +1 with every animation frame; fixed under NoAnim
	NoAnim bool
	W, H   int // the size of the last View
	Theme  *Theme
	Motion *Motion
	Me     Me

	// Life ends when the program does or another fleet is followed.
	Life      context.Context
	Transport Transport
	// OpenURL, Exec and Later replace the browser, the programs and the
	// clock in tests.
	OpenURL func(url string) error
	Exec    func(ctx context.Context, stdin, name string, args ...string) (string, error)
	Later   func(d time.Duration, msg tea.Msg) tea.Cmd
}

// Messages a screen gets.
type (
	// ReplyMsg is the answer to Get, Watch and Post, under the caller's Key.
	ReplyMsg struct {
		Key    string
		Status int // 0 when there was no answer
		ETag   string
		Body   []byte
		Err    error // no answer, or a status other than 2xx and 304
	}
	// DoneMsg is the end of Run.
	DoneMsg struct {
		Key string
		Out string // what it printed, without the space around it
		Err error
	}
	// ToastMsg is a short notice in the footer.
	ToastMsg struct {
		Text string
		Err  bool
	}
	// FrameMsg comes with every animation frame.
	FrameMsg struct{}
	// WakeMsg is the end of After.
	WakeMsg struct{ Key string }
)

// StatusError is an answer that is not a success.
type StatusError struct {
	Status int
	Text   string
}

func (e *StatusError) Error() string {
	if e.Text != "" {
		return e.Text
	}
	return fmt.Sprintf("%d %s", e.Status, http.StatusText(e.Status))
}

// NoRight reports that err is fleetd refusing this person.
func NoRight(err error) bool {
	var s *StatusError
	return errors.As(err, &s) && (s.Status == http.StatusForbidden || s.Status == http.StatusUnauthorized)
}

const (
	callFor = 20 * time.Second
	watchOn = 70 * time.Second // longer than a route may hold a request
	bodyMax = 16 << 20
)

func (c *Ctx) life() context.Context {
	if c.Life != nil {
		return c.Life
	}
	return context.Background()
}

// Get reads a route of the extension in the background.
func (c *Ctx) Get(key, path string) tea.Cmd {
	return c.call(key, http.MethodGet, path, "", nil, callFor)
}

// Watch reads a route that holds the request until something differs from
// etag (a long poll). A 304 is a ReplyMsg without a Body: watch again.
func (c *Ctx) Watch(key, path, etag string) tea.Cmd {
	return c.call(key, http.MethodGet, path, etag, nil, watchOn)
}

// Post sends body as JSON (nil: nothing) to a route of the extension.
func (c *Ctx) Post(key, path string, body any) tea.Cmd {
	var b []byte
	if body != nil {
		var err error
		if b, err = json.Marshal(body); err != nil {
			return func() tea.Msg { return ReplyMsg{Key: key, Err: err} }
		}
	}
	return c.call(key, http.MethodPost, path, "", b, callFor)
}

func (c *Ctx) call(key, method, path, etag string, body []byte, limit time.Duration) tea.Cmd {
	life, tr := c.life(), c.Transport
	return func() tea.Msg {
		if tr == nil {
			return ReplyMsg{Key: key, Err: errors.New("no connection to fleetd")}
		}
		ctx, stop := context.WithTimeout(life, limit)
		defer stop()
		h := http.Header{}
		if etag != "" {
			h.Set("If-None-Match", etag)
		}
		if body != nil {
			h.Set("Content-Type", "application/json")
		}
		res, err := tr.Do(ctx, method, path, h, body)
		if err != nil {
			return ReplyMsg{Key: key, Err: err}
		}
		defer res.Body.Close()
		b, err := io.ReadAll(io.LimitReader(res.Body, bodyMax))
		m := ReplyMsg{Key: key, Status: res.StatusCode, ETag: res.Header.Get("ETag"), Body: b, Err: err}
		if err == nil && res.StatusCode != http.StatusNotModified && res.StatusCode/100 != 2 {
			m.Err = &StatusError{Status: res.StatusCode, Text: errorText(b)}
		}
		return m
	}
}

// errorText is the "error" of a JSON answer, else its first line.
func errorText(b []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		return e.Error
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	return line
}

// After sends WakeMsg{key} once d is over.
func (c *Ctx) After(key string, d time.Duration) tea.Cmd {
	if c.Later != nil {
		return c.Later(d, WakeMsg{key})
	}
	return tea.Tick(d, func(time.Time) tea.Msg { return WakeMsg{key} })
}

// Toast shows a short notice in the footer.
func (c *Ctx) Toast(text string, isErr bool) tea.Cmd {
	return func() tea.Msg { return ToastMsg{Text: text, Err: isErr} }
}

// Copy puts text on the terminal's clipboard and says so.
func (c *Ctx) Copy(text, said string) tea.Cmd {
	return tea.Batch(tea.SetClipboard(text), c.Toast(said, false))
}

// Open shows an http(s) address in the person's browser.
func (c *Ctx) Open(url string) tea.Cmd {
	open := c.OpenURL
	if open == nil {
		open = openURL
	}
	return func() tea.Msg {
		if !strings.HasPrefix(url, "https://") && !strings.HasPrefix(url, "http://") {
			return ToastMsg{Text: "not a web address: " + url, Err: true}
		}
		if err := open(url); err != nil {
			return ToastMsg{Text: "no browser here. The address: " + url, Err: true}
		}
		host, _, _ := strings.Cut(url[strings.Index(url, "//")+2:], "/")
		return ToastMsg{Text: "opened " + host + " in the browser"}
	}
}

func openURL(url string) error {
	name, args := "xdg-open", []string{url}
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	}
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go cmd.Wait()
	return nil
}

// Task is a program to run in the background, with nothing of the terminal.
type Task struct {
	Key   string // of the DoneMsg
	Name  string
	Args  []string
	Stdin string
	For   time.Duration // the limit; 0: one minute
}

// Run runs t and answers with DoneMsg.
func (c *Ctx) Run(t Task) tea.Cmd {
	life, run := c.life(), c.Exec
	if run == nil {
		run = Exec
	}
	return func() tea.Msg {
		limit := t.For
		if limit == 0 {
			limit = time.Minute
		}
		ctx, stop := context.WithTimeout(life, limit)
		defer stop()
		out, err := run(ctx, t.Stdin, t.Name, t.Args...)
		return DoneMsg{Key: t.Key, Out: strings.TrimSpace(out), Err: err}
	}
}

// Exec runs a program and returns what it printed. Its error is what the
// program said on stderr, when it said something.
func Exec(ctx context.Context, stdin, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "NO_COLOR=1", "GH_PROMPT_DISABLED=1", "GIT_TERMINAL_PROMPT=0")
	cmd.Stdin = strings.NewReader(stdin)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	if ctx.Err() != nil {
		return out.String(), fmt.Errorf("%s took too long", name)
	}
	if err != nil {
		if s := strings.TrimSpace(errs.String()); s != "" {
			return out.String(), errors.New(s)
		}
	}
	return out.String(), err
}
