package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// The chat API (fleetapi/chat.go): Claude Code sessions on the desk, for the
// people Tailscale names. An admin device may do everything with every
// session; anyone else what the groups of customize.yaml they are in say.

// ChatDesk is the desk as the chat API drives it; *desk.Manager is the real one.
type ChatDesk interface {
	Changes(ctx context.Context, since string, wait time.Duration) (fleetapi.DeskList, error)
	Create(ctx context.Context, c fleetapi.DeskCreate) (fleetapi.DeskSession, error)
	End(ctx context.Context, name string) error
	// Say types text into a session as its person's plain words, desk.ErrNotTaking when it cannot be now.
	Say(ctx context.Context, name, text string) error
	// TranscriptFrom is a piece of a Claude Code session's transcript, os.ErrNotExist when there is none yet.
	TranscriptFrom(ctx context.Context, user, id string, from int64, limit int) ([]byte, error)
}

// chatCommand is what every chat session runs. The two tools it may not use
// open a dialog, which nobody could answer through this API: it asks in words.
const chatCommand = "claude --disallowedTools AskUserQuestion,ExitPlanMode"

// chatModel is a model's name or alias: one plain word that is no flag, as it goes into a command line.
var chatModel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

var (
	chatPoll = time.Second // how often an open poll looks for messages; twice as long when that takes a sudo
	chatLog  = log.Printf
)

const (
	chatPiece = 8 << 20 // bytes of a transcript read at a time
	chatMany  = 500     // messages in one answer, about
	toolRunes = 2000    // of a tool's input
)

// chatRights is what a caller may do here.
type chatRights struct {
	admin  bool
	login  string
	groups []Grant
}

func (c *Caller) chat() chatRights {
	return chatRights{admin: c.Role == string(fleetapi.RoleAdmin), login: c.Login, groups: c.Groups}
}

// says is the caller's groups and accesses for whoami.
func (c chatRights) says() (groups, access string) {
	var names, may []string
	for _, g := range c.groups {
		names = append(names, g.Name)
	}
	for _, a := range custom.Accesses {
		if c.has(a) {
			may = append(may, string(a))
		}
	}
	return strings.Join(names, ","), strings.Join(may, ",")
}

// has says some group of the caller's gives a.
func (c chatRights) has(a custom.Access) bool {
	return c.admin || slices.ContainsFunc(c.groups, func(g Grant) bool { return slices.Contains(g.Access, a) })
}

func (c chatRights) refuse(a custom.Access) error {
	return forbidden{fmt.Errorf("%s may not do this: no group of theirs has %s (customize.yaml on fleetd's host)", c.login, a)}
}

// may is nil when the caller may do a to s. A session none of their groups
// covers is not there for them; one is covered when they started it, or, for
// a group with sessions: all, when anyone did through this API. A message
// makes the session's OS user run commands, so it also takes a group that
// may act as that user.
func (c chatRights) may(a custom.Access, s fleetapi.DeskSession) error {
	if c.admin {
		return nil
	}
	covered, given := false, false
	for _, g := range c.groups {
		if s.Owner == "" || g.Sessions != "all" && !strings.EqualFold(s.Owner, c.login) {
			continue
		}
		covered = true
		if !slices.Contains(g.Access, a) {
			continue
		}
		given = true
		if a != custom.ChatSend || g.AsOperator || g.User != "" && g.User == s.User {
			return nil
		}
	}
	switch {
	case !covered:
		return noChat(s.Name)
	case given:
		return forbidden{fmt.Errorf("session %s runs as an OS user that no group of %s may act as", s.Name, c.login)}
	}
	return c.refuse(a)
}

func noChat(id string) error { return notFound{fmt.Errorf("no chat session %q", id)} }

// start is where and as whom the caller may start a session: dir with its
// symlinks resolved, below a folder of a group with chat.create.
func (c chatRights) start(dir string) (resolved, user string, err error) {
	if c.admin {
		return dir, "", nil // the desk's own rules
	}
	if !c.has(custom.ChatCreate) {
		return "", "", c.refuse(custom.ChatCreate)
	}
	// One answer for a folder outside, one that is not there and one that only looks inside: it tells nothing of the host.
	outside := forbidden{fmt.Errorf("dir %q: want the absolute path of a folder in one of your groups' dirs", dir)}
	if !filepath.IsAbs(dir) || slices.Contains(strings.Split(dir, "/"), "..") {
		return "", "", outside
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", "", outside
	}
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
		return "", "", outside
	}
	var users, names []string
	for _, g := range c.groups {
		if !slices.Contains(g.Access, custom.ChatCreate) || g.User == "" && !g.AsOperator || !slices.ContainsFunc(g.Dirs, func(d string) bool { return within(real, d) }) {
			continue
		}
		names = append(names, g.Name)
		if !slices.Contains(users, g.User) {
			users = append(users, g.User)
		}
	}
	switch len(users) {
	case 0:
		return "", "", outside
	case 1:
		return real, users[0], nil
	}
	return "", "", conflict{fmt.Errorf("dir %q is in several of your groups (%s), which run sessions as different OS users: fleetd's operator must take it out of all but one", dir, strings.Join(names, ", "))}
}

// within says real, already resolved, is folder or below it.
func within(real, folder string) bool {
	f, err := filepath.EvalSymlinks(folder)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(f, real)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, "../")
}

// chatCaller is the caller's rights now, for one Tailscale named; a token,
// whichever, is nobody here.
func chatCaller(r *http.Request) (chatRights, error) {
	c := callerOf(r)
	if c == nil {
		return chatRights{}, forbidden{errors.New("the chat API knows its callers from Tailscale alone: no token opens it, on loopback either; call fleetd's tailnet address")}
	}
	rights := c.chat()
	if !rights.admin && len(rights.groups) == 0 {
		return chatRights{}, forbidden{fmt.Errorf("%s is in no group of customize.yaml: the chat API is for those and for admins", c.Login)}
	}
	return rights, nil
}

// chatRoutes registers the chat API.
func chatRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope),
	long func(func(http.ResponseWriter, *http.Request) (any, error)) func(http.ResponseWriter, *http.Request) (any, error), ops Ops) {
	d, _ := deskOf(ops).(ChatDesk)
	handle := func(pattern string, h func(r *http.Request, c chatRights) (any, error)) {
		route(pattern, long(live(func(_ http.ResponseWriter, r *http.Request) (any, error) {
			c, err := chatCaller(r)
			if err != nil {
				return nil, err
			}
			if d == nil {
				return nil, notFound{errors.New("there are no chat sessions: the desk is off (fleet.yaml desk.enabled)")}
			}
			v, err := h(r, c)
			if errors.Is(err, desk.ErrNotTaking) {
				err = conflict{err}
			}
			return v, deskErr(err)
		})), tailscale)
	}
	var creating sync.Mutex // the count and the start it allows are one
	one := fleetapi.PathChat + "/{id}"

	handle("GET "+fleetapi.PathChat, func(r *http.Request, c chatRights) (any, error) {
		if !c.has(custom.ChatView) {
			return nil, c.refuse(custom.ChatView)
		}
		l, err := d.Changes(r.Context(), "", 0)
		if err != nil {
			return nil, err
		}
		out := fleetapi.ChatList{Sessions: []fleetapi.ChatSession{}}
		for _, s := range l.Sessions {
			if isChat(s) && c.may(custom.ChatView, s) == nil {
				out.Sessions = append(out.Sessions, chatView(s))
			}
		}
		return out, nil
	})
	handle("GET "+one, func(r *http.Request, c chatRights) (any, error) {
		s, err := chatFind(r, d, c, custom.ChatView)
		if err != nil {
			return nil, err
		}
		return chatView(s), nil
	})
	handle("POST "+fleetapi.PathChat, func(r *http.Request, c chatRights) (any, error) {
		if !c.has(custom.ChatCreate) {
			return nil, c.refuse(custom.ChatCreate)
		}
		var in fleetapi.ChatCreate
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if err := chatText(in.Text); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Dir) == "" {
			return nil, badRequest{errors.New("dir is required: the folder Claude Code starts in")}
		}
		command := chatCommand
		if in.Model != "" {
			if !chatModel.MatchString(in.Model) {
				return nil, badRequest{fmt.Errorf("model %q: want a model's name or alias: letters, digits, . _ and -", in.Model)}
			}
			command += " --model " + in.Model
		}
		dir, user, err := c.start(in.Dir)
		if err != nil {
			return nil, err
		}
		s, err := func() (fleetapi.DeskSession, error) {
			creating.Lock()
			defer creating.Unlock()
			if !c.admin {
				l, err := d.Changes(r.Context(), "", 0)
				if err != nil {
					return fleetapi.DeskSession{}, err
				}
				open := 0
				for _, s := range l.Sessions {
					if strings.EqualFold(s.Owner, c.login) {
						open++
					}
				}
				if open >= fleetapi.ChatMaxOpen {
					return fleetapi.DeskSession{}, tooMany{fmt.Errorf("%s has %d chat sessions, the most there may be: delete one first", c.login, open)}
				}
			}
			// A name of its own, never used again, is the id: a folder's name would pass to the next session there.
			return d.Create(context.WithoutCancel(r.Context()), fleetapi.DeskCreate{Name: "chat-" + chatID(), Dir: dir, Command: command,
				Label: in.Title, User: user, Owner: c.login})
		}()
		if err != nil {
			return nil, err
		}
		chatLog("chat: %q started session %s", c.login, s.Name)
		s.Owner = c.login
		out := chatView(s)
		if strings.TrimSpace(in.Text) != "" {
			if err := d.Say(r.Context(), s.Name, in.Text); err != nil {
				out.Warning = "the session runs, but its first message was not delivered: " + err.Error()
				chatLog("chat: %q's first message to session %s was not delivered: %v", c.login, s.Name, err)
			} else {
				out.Status = fleetapi.ChatWorking
			}
		}
		return out, nil
	})
	handle("GET "+one+fleetapi.PathChatMessages, func(r *http.Request, c chatRights) (any, error) {
		wait, err := intParam(r, "wait")
		if err != nil {
			return nil, err
		}
		return chatRead(r, d, r.URL.Query().Get("after"), time.Duration(min(wait, fleetapi.ChatMaxWait))*time.Second)
	})
	handle("POST "+one+fleetapi.PathChatMessages, func(r *http.Request, c chatRights) (any, error) {
		s, err := chatFind(r, d, c, custom.ChatSend)
		if err != nil {
			return nil, err
		}
		var in fleetapi.ChatSend
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if err := chatText(in.Text); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Text) == "" {
			return nil, badRequest{errors.New("text is required")}
		}
		if err := d.Say(r.Context(), s.Name, in.Text); err != nil {
			return nil, err
		}
		chatLog("chat: %q sent a message to session %s", c.login, s.Name)
		return map[string]bool{"ok": true}, nil
	})
	handle("DELETE "+one, func(r *http.Request, c chatRights) (any, error) {
		s, err := chatFind(r, d, c, custom.ChatDelete)
		if err != nil {
			return nil, err
		}
		if err := d.End(r.Context(), s.Name); err != nil {
			return nil, err
		}
		chatLog("chat: %q ended session %s", c.login, s.Name)
		return map[string]bool{"ok": true}, nil
	})
}

func chatID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func chatText(text string) error {
	if len(text) > fleetapi.ChatMaxText {
		return tooLarge{fmt.Errorf("a message of %d bytes: the most is %d", len(text), fleetapi.ChatMaxText)}
	}
	return nil
}

// isChat is a session of Claude Code's: the desk has shells and others too.
func isChat(s fleetapi.DeskSession) bool {
	return s.Owner != "" || s.Claude != "" || s.Command == "claude" || strings.HasPrefix(s.Command, "claude ")
}

// chatFind is the session a request names, when the caller may do a to it.
func chatFind(r *http.Request, d ChatDesk, c chatRights, a custom.Access) (fleetapi.DeskSession, error) {
	id := r.PathValue("id")
	l, err := d.Changes(r.Context(), "", 0)
	if err != nil {
		return fleetapi.DeskSession{}, err
	}
	for _, s := range l.Sessions {
		if s.Name == id && isChat(s) {
			return s, c.may(a, s)
		}
	}
	return fleetapi.DeskSession{}, noChat(id)
}

func chatView(s fleetapi.DeskSession) fleetapi.ChatSession {
	out := fleetapi.ChatSession{ID: s.Name, Title: cmp.Or(s.Label, s.Title, s.Name), Dir: s.Dir, Status: chatStatus(s), Created: s.Created, Owner: cmp.Or(s.Owner, "operator")}
	f := strings.Fields(s.Command)
	for i, w := range f {
		if m, ok := strings.CutPrefix(w, "--model="); ok {
			out.Model = m
		} else if w == "--model" && i+1 < len(f) {
			out.Model = f[i+1]
		}
	}
	return out
}

func chatStatus(s fleetapi.DeskSession) string {
	switch {
	case !s.Running:
		return fleetapi.ChatEnded
	case s.Status == fleetapi.StatusWorking:
		return fleetapi.ChatWorking
	case s.Status == fleetapi.StatusWaiting:
		return fleetapi.ChatAsking
	case s.Status != "":
		return fleetapi.ChatIdle
	case s.Run == "claude" || s.Run == "": // it has the terminal, and has not said it is up
		return fleetapi.ChatStarting
	}
	return fleetapi.ChatEnded
}

// chatRead answers with the messages after cursor, once there are any, the
// session has ended, or wait is over. The caller's rights are asked again at
// every look: one taken away ends it.
func chatRead(r *http.Request, d ChatDesk, after string, wait time.Duration) (any, error) {
	ctx, deadline := r.Context(), time.Now().Add(wait)
	for {
		renewed := standingOf(r).renewal() // before the rights are read
		look := func() (fleetapi.DeskSession, error) {
			if err := standingOf(r).check(); err != nil {
				return fleetapi.DeskSession{}, forbidden{err}
			}
			c, err := chatCaller(r)
			if err != nil {
				return fleetapi.DeskSession{}, err
			}
			return chatFind(r, d, c, custom.ChatView)
		}
		s, err := look()
		if err != nil {
			return nil, err
		}
		out, err := chatAfter(ctx, d, s, after)
		if err != nil {
			return nil, because(ctx, err)
		}
		if _, err := look(); err != nil { // the read took a while
			return nil, err
		}
		after = out.Cursor
		left := time.Until(deadline)
		if len(out.Messages) > 0 || out.More || out.Status == fleetapi.ChatEnded || left <= 0 || ctx.Err() != nil {
			return out, nil
		}
		every := chatPoll
		if s.User != "" {
			every *= 2
		}
		t := time.NewTimer(min(every, left))
		select {
		case <-ctx.Done():
		case <-renewed:
		case <-t.C:
		}
		t.Stop()
	}
}

// chatAfter is a session's messages after cursor ("<Claude Code session>.<byte>";
// "" is its beginning). One of an earlier Claude Code session, before a
// /clear, is the new one's beginning.
func chatAfter(ctx context.Context, d ChatDesk, s fleetapi.DeskSession, cursor string) (fleetapi.ChatMessages, error) {
	out := fleetapi.ChatMessages{Messages: []fleetapi.ChatMessage{}, Cursor: cursor, Status: chatStatus(s)}
	var from int64
	if cursor != "" {
		id, at, ok := strings.Cut(cursor, ".")
		n, err := strconv.ParseInt(at, 10, 64)
		if !ok || err != nil || n < 0 {
			return out, badRequest{fmt.Errorf("after %q: want a cursor an earlier answer gave", cursor)}
		}
		if id == s.Claude {
			from = n
		}
	}
	if s.Claude == "" {
		return out, nil
	}
	b, err := d.TranscriptFrom(ctx, s.User, s.Claude, from, chatPiece)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return out, err
	}
	var used int
	out.Messages, used = chatMessages(b, from)
	if used == 0 && len(b) == chatPiece {
		used = len(b) // one line longer than a piece (an image): passed over
	}
	out.Cursor = s.Claude + "." + strconv.FormatInt(from+int64(used), 10)
	out.More = len(b) == chatPiece || bytes.IndexByte(b[used:], '\n') >= 0
	return out, nil
}

// chatLine is one line of a Claude Code transcript, as far as a chat shows it.
type chatLine struct {
	Type      string      `json:"type"`
	UUID      string      `json:"uuid"`
	Timestamp time.Time   `json:"timestamp"`
	Meta      bool        `json:"isMeta"`
	Side      bool        `json:"isSidechain"`
	Origin    *chatOrigin `json:"origin"`
	Message   *struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	// A message that came while a turn ran is kept as an attachment.
	Attachment *struct {
		Type   string          `json:"type"`
		Mode   string          `json:"commandMode"`
		Meta   bool            `json:"isMeta"`
		Prompt json.RawMessage `json:"prompt"`
	} `json:"attachment"`
}

type chatOrigin struct {
	Kind string `json:"kind"`
}

// pastedTag is what Claude Code puts around a long paste: every long message is one here.
var pastedTag = regexp.MustCompile(`</?pasted_content[^>]*>\n?`)

// chatMessages is the messages of b's whole lines, b starting at byte from,
// and how much of b they are.
func chatMessages(b []byte, from int64) ([]fleetapi.ChatMessage, int) {
	out, used := []fleetapi.ChatMessage{}, 0
	for len(out) < chatMany {
		end := bytes.IndexByte(b[used:], '\n')
		if end < 0 {
			break
		}
		raw, at := b[used:used+end], from+int64(used)
		used += end + 1
		var l chatLine
		if json.Unmarshal(raw, &l) != nil || l.Meta || l.Side || l.Origin != nil && l.Origin.Kind != "human" {
			continue
		}
		role, content := l.Type, json.RawMessage(nil)
		switch {
		case l.Type == "attachment" && l.Attachment != nil && l.Attachment.Type == "queued_command" && l.Attachment.Mode == "prompt" && !l.Attachment.Meta:
			role, content = fleetapi.TurnUser, l.Attachment.Prompt
		case (l.Type == fleetapi.TurnUser || l.Type == fleetapi.TurnAssistant) && l.Message != nil:
			content = l.Message.Content
		default:
			continue
		}
		id := cmp.Or(l.UUID, strconv.FormatInt(at, 10))
		add := func(n int, m fleetapi.ChatMessage) {
			if m.Role == fleetapi.TurnUser {
				m.Text = pastedTag.ReplaceAllString(m.Text, "")
			}
			if m.Text = strings.TrimSpace(m.Text); m.Text == "" && m.Tool == "" {
				return
			}
			m.ID, m.Time = id+"-"+strconv.Itoa(n), l.Timestamp
			out = append(out, m)
		}
		var s string
		if json.Unmarshal(content, &s) == nil {
			add(0, fleetapi.ChatMessage{Role: role, Text: s})
			continue
		}
		var blocks []struct {
			Type, Text, Name string
			Input            json.RawMessage
		}
		if json.Unmarshal(content, &blocks) != nil {
			continue
		}
		for n, bl := range blocks {
			switch bl.Type {
			case "text":
				add(n, fleetapi.ChatMessage{Role: role, Text: bl.Text})
			case "tool_use":
				in := []rune(string(bl.Input))
				if len(in) > toolRunes {
					in = append(in[:toolRunes], '…')
				}
				add(n, fleetapi.ChatMessage{Role: fleetapi.TurnTool, Tool: bl.Name, Text: string(in)})
			}
		}
	}
	return out, used
}
