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
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/agentwatch"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/attach"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// The chat API (fleetapi/chat.go): Claude Code sessions on the desk, for the
// people Tailscale names. An admin device may do everything with every
// session; anyone else what the groups of customize.yaml they are in say.

// ChatDesk is the desk as the chat API drives it; *desk.Manager is the real one.
type ChatDesk interface {
	Changes(ctx context.Context, since string, wait time.Duration) (fleetapi.DeskList, error)
	Create(ctx context.Context, c fleetapi.DeskCreate) (fleetapi.DeskSession, error)
	End(ctx context.Context, name string) error
	// Say types text into a session as its person's plain words, desk.ErrNotTaking when it cannot be now; may is asked last.
	Say(ctx context.Context, name, text string, may func() error) error
	// TranscriptFrom is a piece of a Claude Code session's transcript, os.ErrNotExist when there is none yet.
	TranscriptFrom(ctx context.Context, user, id string, from int64, limit int) ([]byte, error)
	// TranscriptBefore is one that ends at byte to, at its end when that is below 0 or beyond it, and where it begins.
	TranscriptBefore(ctx context.Context, user, id string, to int64, limit int) ([]byte, int64, error)
	// Question is what a Claude Code session asked last and has no answer to, nil when there is nothing.
	Question(ctx context.Context, user, id string) (*fleetapi.ChatQuestion, error)
	// Answer types the answers to question id into its dialog, desk.ErrNotAsked when it is over; may is asked last.
	Answer(ctx context.Context, name, id string, in []fleetapi.ChatAnswerPart, may func() error) error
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
	who    who.Person // who they are to a session
}

func (c *Caller) chat() chatRights {
	if c.Own {
		return chatRights{login: c.Login}
	}
	return chatRights{admin: c.Role == string(fleetapi.RoleAdmin), login: c.Login, groups: c.Groups, who: c.Person}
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
	for _, api := range allow.Names(false) {
		if slices.ContainsFunc(c.groups, func(g Grant) bool {
			return slices.ContainsFunc(g.Allow, func(r allow.Rule) bool { return r.API == api })
		}) {
			may = append(may, api)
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
// a group with sessions: all, when anyone did by that same group. An admin's
// is covered by none, whoever asks. A message
// makes the session's OS user run commands, so it also takes a group that
// may act as that user.
func (c chatRights) may(a custom.Access, s fleetapi.DeskSession) error {
	_, err := c.by(a, s)
	return err
}

// chats is may for the rights to chat sessions, access: in customize.yaml.
func (c chatRights) chats(a custom.Access, s fleetapi.DeskSession) error {
	covered, given := false, false
	for _, g := range c.groups {
		if len(s.Groups) == 0 || !strings.EqualFold(s.Owner, c.login) && (g.Sessions != "all" || !slices.Contains(s.Groups, g.Name)) {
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

// oddDir refuses a folder whose name tmux or a log could take for more than a name.
func oddDir(dir string) error {
	if strings.ContainsFunc(dir, func(r rune) bool { return r == '#' || unicode.IsControl(r) }) {
		return badRequest{errors.New("dir: a chat session starts in no folder with # or a control character in its path")}
	}
	return nil
}

// realDir is dir with its symlinks resolved, "" when a group may start nothing
// there; outside is what to answer for it. One answer for a folder outside, one
// that is not there and one that only looks inside: it tells nothing of the host.
func realDir(dir string) (real string, outside error) {
	outside = forbidden{fmt.Errorf("dir %q: want the absolute path of a folder in one of your groups' dirs", dir)}
	if !filepath.IsAbs(dir) || slices.Contains(strings.Split(dir, "/"), "..") {
		return "", outside
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", outside
	}
	if fi, err := os.Stat(real); err != nil || !fi.IsDir() {
		return "", outside
	}
	return real, outside
}

// start is where, as whom and by which groups the caller may start a session:
// dir with its symlinks resolved, below a folder of a group with chat.create.
func (c chatRights) start(dir string) (resolved, user string, by []string, err error) {
	if err := oddDir(dir); err != nil {
		return "", "", nil, err
	}
	if c.admin {
		return dir, "", nil, nil // the desk's own rules
	}
	if !c.has(custom.ChatCreate) {
		return "", "", nil, c.refuse(custom.ChatCreate)
	}
	real, outside := realDir(dir)
	if real == "" {
		return "", "", nil, outside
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
		return "", "", nil, outside
	case 1:
		return real, users[0], names, oddDir(real)
	}
	return "", "", nil, conflict{fmt.Errorf("dir %q is in several of your groups (%s), which run sessions as different OS users: fleetd's operator must take it out of all but one", dir, strings.Join(names, ", "))}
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
	if c.Own {
		return chatRights{}, forbidden{errOwnHost}
	}
	rights := c.chat()
	if !rights.admin && len(rights.groups) == 0 {
		return chatRights{}, forbidden{fmt.Errorf("%s is in no group of customize.yaml: the chat API is for those and for admins", c.Login)}
	}
	return rights, nil
}

// chatNow is the caller's rights at this moment, for something about to be done with them.
func chatNow(r *http.Request) (chatRights, error) {
	switch err := standingOf(r).now(); {
	case isUnreadable(err) && !isAdmin(r):
		return chatRights{}, unavailable{errors.New("fleetd cannot read its access list now: try again")}
	case err != nil && !isUnreadable(err):
		return chatRights{}, forbidden{err}
	}
	return chatCaller(r)
}

// chatBodyWait is how long a request's body may take.
const chatBodyWait = 10 * time.Second

func chatBody(w http.ResponseWriter, r *http.Request, v any) error {
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(chatBodyWait))
	if err := body(r, v); err != nil {
		return err // the deadline stays: what is left of the body is not waited for
	}
	_ = rc.SetReadDeadline(time.Time{})
	return nil
}

// held counts each login's open requests of one kind.
type held struct {
	mu sync.Mutex
	n  map[string]int
}

func (h *held) enter(login, what string) (leave func(), err error) {
	login = strings.ToLower(login)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.n[login] >= fleetapi.ChatMaxHeld {
		return nil, tooMany{fmt.Errorf("%s has %d %s open, the most there may be", login, h.n[login], what)}
	}
	if h.n == nil {
		h.n = map[string]int{}
	}
	h.n[login]++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.n[login]--; h.n[login] == 0 {
			delete(h.n, login)
		}
	}, nil
}

// errChatFailed is all a caller is told of a failure that is fleetd's: the rest is its log's.
var errChatFailed = errors.New("fleetd could not do this; its log says why")

// chatErr is err as the chat API answers it.
func chatErr(r *http.Request, err error) error {
	if errors.Is(err, desk.ErrNotTaking) || errors.Is(err, desk.ErrNotAsked) {
		err = conflict{err}
	}
	if errors.Is(err, desk.ErrUnsure) {
		chatLog("chat: %s %q: %v", r.Method, r.URL.Path, err)
		return unavailable{desk.ErrUnsure}
	}
	switch err = deskErr(attachErr(err)); err.(type) {
	case nil, badRequest, forbidden, notFound, conflict, namedConflict, tooMany, tooLarge, unavailable, unsupported:
		return err
	}
	if r.Context().Err() == nil {
		chatLog("chat: %s %q: %v", r.Method, r.URL.Path, err)
	} else if errors.Is(err, context.Canceled) {
		return chatFailed{err} // says no more, and still is a cancellation: markLeft
	}
	return errChatFailed
}

// chatFailed is errChatFailed for a request whose caller hung up: what it says is the same, and it is still err.
type chatFailed struct{ err error }

func (e chatFailed) Error() string   { return errChatFailed.Error() }
func (e chatFailed) Unwrap() []error { return []error{errChatFailed, e.err} }

// firstUnsaid is the warning of a session that runs, and whose first message did not go for certain.
func firstUnsaid(r *http.Request, err error) string {
	if errors.Is(err, desk.ErrUnsure) {
		return "the session runs, but of its first message " + desk.ErrUnsure.Error()
	}
	return "the session runs, but its first message was not delivered: " + chatErr(r, err).Error()
}

// chatRoutes registers the chat API.
func chatRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope),
	long func(func(http.ResponseWriter, *http.Request) (any, error)) func(http.ResponseWriter, *http.Request) (any, error), ops Ops) {
	d, _ := deskOf(ops).(ChatDesk)
	memory := deskMemoryOf(ops)
	files := newChatFiles(ops)
	queue := queueOf(ops)
	if queue != nil {
		queue.d, queue.files = d, files
	}
	ac := agentChats{ops: ops, last: &lastSaid{}, streams: &held{}, files: files}
	handle := func(pattern string, h func(w http.ResponseWriter, r *http.Request, c chatRights) (any, error)) {
		route(pattern, long(live(func(w http.ResponseWriter, r *http.Request) (any, error) {
			c, err := chatCaller(r)
			if err != nil {
				return nil, err
			}
			usedAPI(r, chatAPI(r))
			if queue != nil {
				r = r.WithContext(context.WithValue(r.Context(), queueKey{}, queue))
			}
			r = withBlank(r, ops)
			if v, done, err := ac.serve(w, r, c); done {
				return v, chatErr(r, err)
			}
			if d == nil {
				return nil, notFound{errors.New("there are no chat sessions: the desk is off (fleet.yaml desk.enabled)")}
			}
			v, err := h(w, r, c)
			return v, chatErr(r, err)
		})), tailscale)
	}
	var reads, writes held
	var creating sync.Map // login → chan: a login's count and the start it allows are one, and nobody else waits for them
	one := fleetapi.PathChat + "/{id}"

	handle("GET "+fleetapi.PathChatProfiles, func(http.ResponseWriter, *http.Request, chatRights) (any, error) {
		return nil, notFound{errors.New("this fleet has no chat with agents")}
	})
	handle("GET "+fleetapi.PathChatFolders, func(_ http.ResponseWriter, _ *http.Request, c chatRights) (any, error) {
		return c.folders(d)
	})
	handle("GET "+fleetapi.PathChat, func(_ http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		if !c.lists() {
			return nil, c.refuse(custom.ChatView)
		}
		l, err := d.Changes(r.Context(), "", 0)
		if err != nil {
			return nil, err
		}
		undone, err := queue.undone(c.login)
		if err != nil {
			return nil, err
		}
		out := fleetapi.ChatList{Sessions: ac.sessions(r.Context(), d, c, chatSeen(c, l.Sessions)...), Undone: undone}
		return out, listOrder(r, out.Sessions)
	})
	handle("GET "+one, func(_ http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		s, err := chatFind(r, d, c, custom.ChatView)
		if err != nil {
			return nil, err
		}
		q, err := chatQuestion(r.Context(), d, s)
		return fleetapi.ChatSessionOne{ChatSession: ac.sessions(r.Context(), d, c, s)[0], Question: q}, err
	})
	handle("GET "+one+fleetapi.PathChatStream, func(w http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		return chatStream(w, r, d, c, ac.streams, ac.last)
	})
	handle("POST "+fleetapi.PathChat, func(w http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		if !c.has(custom.ChatCreate) && !c.given(allow.DeskCreate) { // before anything is read
			return nil, c.refuse(custom.ChatCreate)
		}
		leave, err := writes.enter(c.login, "writes")
		if err != nil {
			return nil, err
		}
		defer leave()
		var in fleetapi.ChatCreate
		if err := chatBody(w, r, &in); err != nil {
			return nil, err
		}
		return startOnce(r, d, files, c, in, func(r *http.Request, id string) (any, error) {
			if err := chatText(in.Text); err != nil {
				return nil, err
			}
			if strings.TrimSpace(in.Dir) == "" && in.Folder == "" {
				return nil, badRequest{errors.New("dir is required, the folder Claude Code starts in; or profile, for a chat with a fleet agent")}
			}
			if (in.Name != "" || in.Folder != "") && (c.admin || c.given(allow.DeskCreate)) { // to anybody else it says nothing
				return deskStart(r, d, in, files)
			}
			command := chatCommand
			if in.Model != "" {
				if !chatModel.MatchString(in.Model) {
					return nil, badRequest{fmt.Errorf("model %q: want a model's name or alias: letters, digits, . _ and -", in.Model)}
				}
				command += " --model " + in.Model
			}
			// The body took its time: who may do what is read again, here and right before the start and the message.
			if c, err = chatNow(r); err != nil {
				return nil, err
			}
			dir, user, by, err := c.start(in.Dir)
			if err != nil {
				return nil, err
			}
			with, err := files.take(r, attach.At{}, in.Files)
			if err != nil {
				return nil, err
			}
			still := func() error {
				now, err := chatNow(r)
				if err != nil {
					return err
				}
				d, u, _, err := now.start(in.Dir)
				if err == nil && (d != dir || u != user || now.admin != c.admin) {
					err = conflict{errors.New("dir, or what your groups say of it, changed meanwhile: try again")}
				}
				return err
			}
			s, err := func() (fleetapi.DeskSession, error) {
				turn, _ := creating.LoadOrStore(strings.ToLower(c.login), make(chan struct{}, 1))
				select {
				case turn.(chan struct{}) <- struct{}{}:
					defer func() { <-turn.(chan struct{}) }()
				case <-r.Context().Done():
					return fleetapi.DeskSession{}, because(r.Context(), r.Context().Err())
				}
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
				return d.Create(context.WithoutCancel(r.Context()), fleetapi.DeskCreate{Name: "chat-" + id, Dir: dir, Command: command,
					Label: in.Title, User: user, Owner: c.login, Device: callerOf(r).StableID, Groups: by, Ready: still})
			}()
			if err != nil {
				return nil, err
			}
			chatLog("chat: %q started session %s", c.login, s.Name)
			s.Owner = c.login
			out := chatView(s)
			out.Can = c.can(s)
			if strings.TrimSpace(in.Text) != "" || len(with) > 0 {
				if err := files.give(r, d, s, c.who, in.Text, with, still); err != nil {
					chatLog("chat: %q's first message to session %s was not delivered: %v", c.login, s.Name, err)
					out.Warning = firstUnsaid(r, err)
				} else {
					out.Status, out.State = fleetapi.ChatWorking, fleetapi.ChatWorking
				}
			}
			return out, nil
		})
	})
	for _, p := range []string{"GET " + one + devpods.PathAccess, "PUT " + one + devpods.PathAccess, "DELETE " + one + devpods.PathAccess, "POST " + one + devpods.PathAccess + "/{ask}",
		"GET " + one + devpods.PathBackup, "PUT " + one + devpods.PathBackup} {
		handle(p, func(_ http.ResponseWriter, r *http.Request, _ chatRights) (any, error) {
			return nil, noChat(r.PathValue("id")) // only a chat with an agent may have a devpod: agentChats.serve
		})
	}
	handle("GET "+one+fleetapi.PathChatMessages, func(_ http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		wait, err := intParam(r, "wait")
		if err != nil {
			return nil, err
		}
		leave, err := reads.enter(c.login, "reads")
		if err != nil {
			return nil, err
		}
		defer leave()
		page, err := pageOf(r)
		if err != nil {
			return nil, err
		}
		return chatRead(r, d, r.URL.Query().Get("after"), page, time.Duration(min(wait, fleetapi.ChatMaxWait))*time.Second)
	})
	handle("POST "+one+fleetapi.PathChatMessages, func(w http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		if _, err := chatFind(r, d, c, custom.ChatSend); err != nil { // before anything is read
			return nil, err
		}
		leave, err := writes.enter(c.login, "writes")
		if err != nil {
			return nil, err
		}
		defer leave()
		var in fleetapi.ChatSend
		if err := chatBody(w, r, &in); err != nil {
			return nil, err
		}
		if err := askID(in.ID); err != nil {
			return nil, err
		}
		if err := chatText(in.Text); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Text) == "" && len(in.Files) == 0 {
			return nil, badRequest{errors.New("text is required")}
		}
		// The body took its time: who may do what is read again, here and right before the paste.
		if c, err = chatNow(r); err != nil {
			return nil, err
		}
		s, err := chatFind(r, d, c, custom.ChatSend)
		if err != nil {
			return nil, err
		}
		if queue != nil {
			return queue.post(r, c, s, in)
		}
		return files.onces.once(r, c.login, in.ID, s.Name, []any{in.Text, in.Files}, func(r *http.Request) (any, error) {
			still := func() error {
				c, err := chatNow(r)
				if err != nil {
					return err
				}
				return c.may(custom.ChatSend, s)
			}
			with, err := files.take(r, deskAt(s), in.Files)
			if err != nil {
				return nil, err
			}
			if err := files.give(r, d, s, c.who, in.Text, with, still); err != nil {
				return nil, err
			}
			chatLog("chat: %q sent a message to session %s", c.login, s.Name)
			return map[string]bool{"ok": true}, nil
		})
	})
	chatAnswerRoute(handle, d, memory, &writes, queue)
	chatSettingsRoute(handle, d, &writes, ac.last.forget)
	chatSubjectRoute(handle)
	chatStopRoute(handle, d, &writes, queue)
	chatCallRoute(handle, d)
	chatQueueRoute(route, d, queue)
	watchedRoutes(route, long, ops)
	handle("DELETE "+one, func(_ http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		s, err := chatFind(r, d, c, custom.ChatDelete)
		if err != nil {
			return nil, err
		}
		if r.URL.Query().Has("remove") { // it would end one that runs
			return nil, badRequest{errors.New("only a chat with an agent is removed: this session is gone from the list once it ends")}
		}
		if err := d.End(r.Context(), s.Name); err != nil {
			return nil, err
		}
		memory.ended(s.Name)
		queue.forget(s.Name)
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
// A terminal is never one, though Claude Code may run in it now: the chat
// API would type into a login shell, which only the terminal gate lets
// anybody do (terminals.go).
func isChat(s fleetapi.DeskSession) bool {
	if isTerminal(s) {
		return false
	}
	if s.Owner != "" || s.Command == "claude" || strings.HasPrefix(s.Command, "claude ") {
		return true
	}
	// In a shell only while Claude Code has its terminal: Claude stays set after it has gone.
	return s.Claude != "" && s.Running && (s.Run == "" || s.Run == "claude")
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
			api, err := c.by(a, s)
			if err == nil {
				usedAPI(r, api)
			}
			return s, err
		}
	}
	return fleetapi.DeskSession{}, noChat(id)
}

func chatView(s fleetapi.DeskSession) fleetapi.ChatSession {
	out := fleetapi.ChatSession{ID: s.Name, Title: cmp.Or(s.Label, s.Title, s.Name), Dir: s.Dir, Status: chatStatus(s), Created: s.Created, Owner: cmp.Or(s.Owner, "operator"), Can: []string{}}
	f := strings.Fields(s.Command)
	for i, w := range f {
		if m, ok := strings.CutPrefix(w, "--model="); ok {
			out.Model = m
		} else if w == "--model" && i+1 < len(f) {
			out.Model = f[i+1]
		}
	}
	out.State = fleetapi.StateOf(out.Status)
	return out
}

func chatStatus(s fleetapi.DeskSession) string {
	switch {
	case s.Unseen: // a session nobody could look at has not ended
		return fleetapi.ChatIdle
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
func chatRead(r *http.Request, d ChatDesk, after string, page chatPage, wait time.Duration) (any, error) {
	ctx, deadline := r.Context(), time.Now().Add(wait)
	var queued []fleetapi.QueuedMessage
	for first := true; ; first = false {
		renewed := standingOf(r).renewal() // before the rights are read
		var c chatRights
		look := func() (fleetapi.DeskSession, error) {
			if err := standingOf(r).check(); err != nil {
				return fleetapi.DeskSession{}, forbidden{err}
			}
			var err error
			if c, err = chatCaller(r); err != nil {
				return fleetapi.DeskSession{}, err
			}
			return chatFind(r, d, c, custom.ChatView)
		}
		s, err := look()
		if err != nil {
			return nil, err
		}
		var out fleetapi.ChatMessages
		if page.back() {
			out, err = chatPageOf(ctx, d, s, page)
		} else {
			out, err = chatAfter(ctx, d, s, after, first)
		}
		if err != nil {
			return nil, because(ctx, err)
		}
		if _, err := look(); err != nil { // the read took a while
			return nil, err
		}
		q := queueIn(ctx)
		moves := q.moves()
		if out.Queue, err = q.shown(s, c); err != nil {
			return nil, err
		}
		after = out.Cursor
		left := time.Until(deadline)
		if first {
			queued = out.Queue
		}
		if !reflect.DeepEqual(queued, out.Queue) || page.back() || out.Anew || len(out.Messages) > 0 || len(out.Ended) > 0 || out.More || out.Status == fleetapi.ChatEnded || left <= 0 || ctx.Err() != nil {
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
		case <-moves:
		case <-t.C:
		}
		t.Stop()
	}
}

// chatAfter is a session's messages after cursor ("<Claude Code session>.<byte>";
// "" is its beginning). One of an earlier Claude Code session, before a
// /clear, or a byte that is no line's beginning any more, is its beginning,
// and Anew says so. theirs: the cursor is a client's, not one made just now.
func chatAfter(ctx context.Context, d ChatDesk, s fleetapi.DeskSession, cursor string, theirs bool) (fleetapi.ChatMessages, error) {
	out := fleetapi.ChatMessages{Messages: []fleetapi.ChatMessage{}, Cursor: cursor, Status: chatStatus(s)}
	pos, err := parseDeskPos(cursor)
	if err != nil {
		return out, err
	}
	if s.Claude == "" {
		return out, nil
	}
	good := pos.claude == s.Claude
	if good && theirs && pos.at > 0 {
		if good, err = isPlace(transcriptOf(ctx, d, s), pos.at); errors.Is(err, os.ErrNotExist) {
			return out, nil
		} else if err != nil {
			return out, err
		}
		if good {
			wrong, err := gaveWrong(ctx, d, s, pos)
			if err != nil {
				return out, err
			}
			good = !wrong
		}
	}
	if !good {
		out.Anew, pos = cursor != "", deskPos{}
	}
	from := pos.at
	b, err := d.TranscriptFrom(ctx, s.User, s.Claude, from, chatPiece)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return out, err
	}
	var used int
	seen := deskSeen(ctx, d, s)
	seen.ends = map[string]callEnd{}
	out.Messages, used = chatMessagesAs(b, from, seen)
	out.Messages = pos.after(b, out.Messages)
	out.Ended = endedCalls(ctx, d, s, from, out.Messages, seen)
	if used == 0 && len(b) == chatPiece {
		used = len(b) // one line longer than a piece (an image): passed over
	}
	out.Cursor = deskPos{claude: s.Claude, at: from + int64(used)}.String()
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
	Compact   bool        `json:"isCompactSummary"` // what a compacted session goes on from: all of it, tools' output too
	Origin    *chatOrigin `json:"origin"`
	Source    string      `json:"promptSource"`
	Message   *struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
	// A message that came while a turn ran is kept as an attachment.
	Attachment *struct {
		Type   string          `json:"type"`
		Mode   string          `json:"commandMode"`
		Meta   bool            `json:"isMeta"`
		Prompt json.RawMessage `json:"prompt"`
		Origin *chatOrigin     `json:"origin"`
	} `json:"attachment"`
}

type chatOrigin struct {
	Kind string `json:"kind"`
	Body string `json:"body"` // of a peer's message: its words
}

// relayedTag is what fleetd puts before a message to an agent.
var relayedTag = regexp.MustCompile(`^\s*\[relayed from (?:the )?([^\s,\]]+)[^\]\n]*\]\s*`)

// peerWords is a line that is a message of the fleet's to an agent, a brief or
// a follow-up: the desk's sessions are not shown those, who watches an agent is.
func (l chatLine) peerWords() (from, words string) {
	o := l.Origin
	if l.Attachment != nil && l.Attachment.Type == "queued_command" {
		o = l.Attachment.Origin
	}
	if o == nil || o.Kind != "peer" || l.Side {
		return "", ""
	}
	if m := relayedTag.FindStringSubmatchIndex(o.Body); m != nil {
		return o.Body[m[2]:m[3]], strings.TrimSpace(o.Body[m[1]:])
	}
	return "", strings.TrimSpace(o.Body)
}

// chatBy is a person as the API names them.
func chatBy(p *who.Person) *fleetapi.ChatBy {
	if p == nil {
		return nil
	}
	name, email := p.Shown()
	return &fleetapi.ChatBy{Name: name, Email: email}
}

// wroteBy is the desk's record of who wrote a transcript's message, nil when fleetd did not send it. The text alone
// proves nothing: somebody may have typed a line like fleetd's.
type wroteBy func(id, text string, at time.Time) *who.Person

func (w wroteBy) of(id, text string, at time.Time) *who.Person {
	if w == nil {
		return nil
	}
	return w(id, text, at)
}

func wroteIn(d any) wroteBy {
	if x, ok := d.(interface {
		Wrote(id, text string, at time.Time) *who.Person
	}); ok {
		return x.Wrote
	}
	return nil
}

// pastedTag is what Claude Code puts around a long paste: every long message is one here.
var pastedTag = desk.PastedTag

// deskMemoryUse is a session's own search: what it looked for is not for whoever reads along.
var deskMemoryUse = regexp.MustCompile(`fleetctl\s+memory\s`)

// shellTag is in a line of what was run at the prompt itself (!command, /command), and what it put out.
var shellTag = regexp.MustCompile(`</?(?:bash-(?:input|stdout|stderr)|local-command-(?:stdout|stderr))>`)

// What Claude Code writes in its person's place, with no flag that says so: what a command or a key of theirs did.
// It ends with a closing tag: words after that are the person's, who pasted what is before them.
var (
	commandTag = regexp.MustCompile(`(?s)^\s*<command-(?:name|message)>.*</(?:command-(?:name|message|args)|local-command-(?:stdout|stderr))>\s*$`)
	commandIs  = regexp.MustCompile(`<command-name>\s*([^<]*?)\s*</command-name>`)
	commandHas = regexp.MustCompile(`(?s)<command-args>(.*)</command-args>`)
	shellInput = regexp.MustCompile(`(?s)^\s*<bash-input>(.*)</bash-input>\s*$`)
	wasStopped = regexp.MustCompile(`^\s*\[Request interrupted by user(?: for tool use)?\]\s*$`)
	notTyped   = regexp.MustCompile(`(?s)^\s*(?:<(?:local-command|bash)-(?:stdout|stderr)>.*</(?:local-command|bash)-(?:stdout|stderr)>|\[Request interrupted by user(?: for tool use)?\])\s*$`)
)

// typed is what the person typed of a user's line: a command as they gave it, "" when Claude Code wrote all of it. A line
// that says where it came from has their own words, whatever those look like.
func (l chatLine) typed(text string) string {
	switch {
	case l.Origin != nil || l.Source != "":
		return text
	case notTyped.MatchString(text):
		return ""
	case commandTag.MatchString(text):
		name := commandIs.FindStringSubmatch(text)
		if name == nil {
			return text
		}
		if args := commandHas.FindStringSubmatch(text); args != nil {
			return strings.TrimSpace(name[1] + " " + args[1])
		}
		return name[1]
	}
	if in := shellInput.FindStringSubmatch(text); in != nil {
		return "!" + in[1]
	}
	return text
}

// chatMessages is the messages of b's whole lines, b starting at byte from,
// and how much of b they are.
func chatMessages(b []byte, from int64, wrote wroteBy) ([]fleetapi.ChatMessage, int) {
	return chatMessagesAs(b, from, chatReader{wrote: wrote})
}

// chatShow is what is shown of a text; tool is "" for words, else text is that tool's whole input.
type chatShow func(tool, text string) string

// chatReader is how a transcript is read: show for who watches an agent, wrote
// and files for what fleetd itself put into it. Each may be nil.
type chatReader struct {
	show    chatShow
	wrote   wroteBy
	files   chatFileOf
	named   func(id, text string, at time.Time) (string, *who.Person) // the id that a message had while it waited, and its writer
	blank   func(string) string                                       // takes secrets out of a call
	ends    map[string]callEnd                                        // the calls that ended in what was read, nil when nobody asks
	stopped func(at time.Time) *fleetapi.ChatStopped                  // who stopped an answer over this API, nil for nobody
	// peer is a message of the fleet's to an agent, as the viewer may see it. cut takes the note of files off its whole text.
	peer func(from, words string, at time.Time, m *fleetapi.ChatMessage, cut func(string) string) (*fleetapi.ChatBy, string)
}

func deskSeen(ctx context.Context, d ChatDesk, s fleetapi.DeskSession) chatReader {
	seen := chatReader{wrote: wroteIn(d), files: filesIn(ctx, s.Name), blank: blankIn(ctx)}
	if q := queueIn(ctx); q != nil {
		seen.named = func(id, text string, at time.Time) (string, *who.Person) { return q.named(s.Name, id, text, at) }
		seen.stopped = func(at time.Time) *fleetapi.ChatStopped { return q.stopper(s, at) }
	}
	return seen
}

func chatMessagesAs(b []byte, from int64, seen chatReader) ([]fleetapi.ChatMessage, int) {
	show := seen.show
	out, used := []fleetapi.ChatMessage{}, 0
	for len(out) < chatMany {
		end := bytes.IndexByte(b[used:], '\n')
		if end < 0 {
			break
		}
		raw, at := b[used:used+end], from+int64(used)
		used += end + 1
		var l chatLine
		if json.Unmarshal(raw, &l) != nil {
			continue
		}
		if show != nil {
			if sender, s := l.peerWords(); s != "" {
				m := fleetapi.ChatMessage{ID: cmp.Or(l.UUID, strconv.FormatInt(at, 10)) + "-0", Role: fleetapi.TurnUser, Time: l.Timestamp}
				if seen.peer != nil {
					m.By, m.Text = seen.peer(sender, s, l.Timestamp, &m, cutFiles(&m, seen))
				} else if m.Text = s; sender != "" {
					m.Text = "[from " + sender + "] " + s
				}
				m.Text = show("", m.Text)
				out = append(out, m)
				continue
			}
		}
		if l.Meta || l.Side || l.Compact || l.Origin != nil && l.Origin.Kind != "human" {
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
			was := ""
			if m.Role == fleetapi.TurnUser {
				m.Text = pastedTag.ReplaceAllString(m.Text, "")
			}
			if show != nil && m.Role == fleetapi.TurnUser && shellTag.MatchString(m.Text) {
				return
			}
			if seen.stopped != nil && l.Type == fleetapi.TurnUser && wasStopped.MatchString(m.Text) {
				if by := seen.stopped(l.Timestamp); by != nil {
					out = append(out, fleetapi.ChatMessage{ID: id + "-" + strconv.Itoa(n), Role: fleetapi.TurnAssistant, Text: fleetapi.ChatStoppedText, Time: l.Timestamp, Stopped: by})
				}
				return
			}
			if l.Type == fleetapi.TurnUser {
				if m.Text = l.typed(m.Text); m.Text == "" {
					return
				}
			}
			if m.Text = strings.TrimSpace(m.Text); m.Role == fleetapi.TurnUser {
				by := seen.wrote.of(id+"-"+strconv.Itoa(n), m.Text, l.Timestamp)
				if seen.named != nil { // the desk may not know one that was sent at the terminal
					var writer *who.Person
					was, writer = seen.named(id+"-"+strconv.Itoa(n), m.Text, l.Timestamp)
					by = cmp.Or(by, writer)
				}
				if by != nil {
					_, m.Text = who.Read(m.Text)
					m.By = chatBy(by)
				}
				if m.By == nil && seen.peer != nil { // typed at the agent's own screen
					_, m.Text = seen.peer("", m.Text, l.Timestamp, &m, cutFiles(&m, seen))
				} else {
					splitFiles(&m, seen)
				}
			}
			if show != nil && m.Role != fleetapi.TurnTool {
				m.Text = show("", m.Text)
			}
			if m.Text = strings.TrimSpace(m.Text); m.Text == "" && m.Tool == "" && len(m.Files) == 0 {
				return
			}
			m.ID, m.Time = cmp.Or(was, id+"-"+strconv.Itoa(n)), l.Timestamp
			out = append(out, m)
		}
		var s string
		if json.Unmarshal(content, &s) == nil {
			add(0, fleetapi.ChatMessage{Role: role, Text: s})
			continue
		}
		var blocks []struct {
			Type, Text, Name, ID string
			Of                   string `json:"tool_use_id"`
			Failed               bool   `json:"is_error"`
			Input                json.RawMessage
		}
		if json.Unmarshal(content, &blocks) != nil {
			continue
		}
		for n, bl := range blocks {
			switch bl.Type {
			case "text":
				add(n, fleetapi.ChatMessage{Role: role, Text: bl.Text})
			case "tool_use":
				whole := string(bl.Input)
				if show != nil {
					whole = show(cmp.Or(bl.Name, "?"), whole)
				} else {
					whole = agentwatch.Input(bl.Name, whole, seen.blanks())
				}
				in := []rune(whole)
				if len(in) > toolRunes {
					in = append(in[:toolRunes], '…')
				}
				text := string(in)
				if deskMemoryUse.Match(bl.Input) {
					text = agentchat.LookedInto
				}
				m := fleetapi.ChatMessage{Role: fleetapi.TurnTool, Tool: bl.Name, Text: text}
				if show == nil && bl.ID != "" { // who watches an agent has what show lets through
					m.Call = &deskCall(bl.ID, bl.Name, bl.Input, l.Timestamp, seen.blank).ToolCall
				}
				add(n, m)
			case "tool_result":
				if seen.ends != nil && bl.Of != "" {
					seen.ends[bl.Of] = callEnd{at: l.Timestamp, failed: bl.Failed}
				}
			}
		}
	}
	return out, used
}
