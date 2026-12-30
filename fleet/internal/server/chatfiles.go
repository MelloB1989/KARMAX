package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/allow"
	"github.com/MelloB1989/karmax/fleet/internal/attach"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/who"
)

// The files people attach (fleetapi/chatfiles.go, internal/attach). Who may
// write to a chat may attach to it, and who may read it may open its files: a
// file's id is never enough. Every request asks the rights to the chat anew.

// WithChatFiles is ops with a store for the files people attach.
func WithChatFiles(ops Ops, m *attach.Manager) Ops {
	return withChatFiles{layer: layer{ops}, m: m}
}

type withChatFiles struct {
	layer
	m *attach.Manager
}

func attachOf(ops Ops) *attach.Manager {
	w, _ := layerOf[withChatFiles](ops)
	return w.m
}

type unavailable struct{ error }
type unsupported struct{ error }

func (e unavailable) Unwrap() error { return e.error }
func (e unsupported) Unwrap() error { return e.error }

// attachErr is an error of internal/attach as the API answers it.
func attachErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, attach.ErrTooLarge), errors.Is(err, attach.ErrFull):
		return tooLarge{err}
	case errors.Is(err, attach.ErrType):
		return unsupported{err}
	case errors.Is(err, attach.ErrBad):
		return badRequest{err}
	case errors.Is(err, attach.ErrMany):
		return tooMany{err}
	case errors.Is(err, attach.ErrNotThere), errors.Is(err, attach.ErrDiffers):
		return conflict{err}
	case errors.Is(err, attach.ErrStore), errors.Is(err, attach.ErrNotLaid), errors.Is(err, attach.ErrDisk):
		return unavailable{err}
	case errors.Is(err, attach.ErrElsewhere):
		return forbidden{err}
	case errors.Is(err, ledger.ErrNoFile):
		return notFound{errors.New("no such file")}
	}
	return err
}

type chatFiles struct {
	ops   Ops
	m     *attach.Manager // nil: nothing can be attached
	chats agentChats
	watch *agentWatch
	open  *held
	onces onces // messages to sessions of the desk
	turns turns // into them
}

func newChatFiles(ops Ops) *chatFiles {
	return &chatFiles{ops: ops, m: attachOf(ops), chats: agentChats{ops: ops}, watch: &agentWatch{ops: ops, plans: &boardPlans{ops: ops}}, open: &held{}}
}

var errNoFiles = notFound{errors.New("nothing can be attached here (fleet.yaml files.store)")}

var attachID = regexp.MustCompile(`^f-[0-9a-f]{32}$`)

// attachPath says a request is about attached files, and not about the host's own.
func attachPath(r *http.Request) bool {
	p, ok := strings.CutPrefix(r.URL.Path, fleetapi.PathFiles+"/")
	switch {
	case ok:
		return attachID.MatchString(strings.TrimSuffix(p, fleetapi.PathFileDone))
	case r.URL.Path == fleetapi.PathFiles:
		return r.Method == http.MethodPost || r.Method == http.MethodGet && r.URL.Query().Has("chat")
	}
	return r.URL.Path == fleetapi.PathChatFiles || r.URL.Path == fleetapi.PathAbout
}

// chatFilesList has GET PathFiles + "?chat=" answered by its own route: the
// host's files have that path, for the Files tab. And whoever reads a
// transcript has m to know its files by.
func chatFilesList(m *attach.Manager, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == fleetapi.PathFiles && r.Method == http.MethodGet && r.URL.Query().Has("chat") {
			r = r.Clone(r.Context())
			r.URL.Path, r.URL.RawPath = fleetapi.PathChatFiles, ""
		}
		if m != nil {
			r = r.WithContext(context.WithValue(r.Context(), attachKey{}, m))
		}
		h.ServeHTTP(w, r)
	})
}

// deskAt is what the files of a session belong to: a lead's to its project's
// lead, whichever session that is now, any other's to this very session.
func deskAt(s fleetapi.DeskSession) attach.At {
	of := strconv.FormatInt(s.Created.UnixNano(), 10)
	if p := ledProject(s); p != "" {
		of = "lead " + p
	}
	return attach.At{Chat: s.Name, Of: of, Kind: attach.KindDesk, User: s.User}
}

func (v watched) at() attach.At {
	return attach.At{Chat: v.Agent, Of: v.seen, Kind: attach.KindAgent, Task: v.task}
}

// under is r as a route of another pattern has it, for the checks of that route.
func under(r *http.Request, name, value string) *http.Request {
	r = r.Clone(r.Context())
	r.SetPathValue(name, value)
	return r
}

// at is what the chat of an id is now, for a caller who may write to it, or read it.
func (x *chatFiles) at(r *http.Request, id string, write bool) (attach.At, error) {
	c, err := chatCaller(r)
	if err != nil {
		return attach.At{}, err
	}
	if m := x.chats.manager(); m != nil {
		if _, there := m.Get(id); there {
			_, chat, err := x.chats.find(under(r, "id", id), m)
			if err != nil {
				return attach.At{}, err
			}
			if write && !chat.Ended.IsZero() {
				return attach.At{}, conflict{agentchat.ErrEnded}
			}
			return attach.At{Chat: chat.ID, Kind: attach.KindChat}, nil
		}
	}
	if x.watches() && x.ops.IsWorker(id) {
		look := x.watch.look
		if write {
			look = x.watch.steers
		}
		v, err := look(under(r, "slot", id))
		if err != nil {
			return attach.At{}, err
		}
		if v.task == "" {
			return attach.At{}, conflict{fmt.Errorf("%s has no open task that a file could go to", id)}
		}
		return v.at(), nil
	}
	d, _ := deskOf(x.ops).(ChatDesk)
	if d == nil {
		return attach.At{}, noChat(id)
	}
	a := custom.ChatView
	if write {
		a = custom.ChatSend
	}
	s, err := chatFind(under(r, "id", id), d, c, a)
	if err != nil {
		return attach.At{}, err
	}
	return deskAt(s), nil
}

func (x *chatFiles) watches() bool {
	o, err := opsAs[agentWatchOps](x.ops)
	return err == nil && o.AgentWatch() != nil
}

// over says that what a file went to is there no more: a session that ended,
// an agent's task that is done. Its uploader alone, and admins, open it then.
func (x *chatFiles) over(r *http.Request, f ledger.File, at attach.At, why error) bool {
	if m := x.chats.manager(); m != nil {
		if _, there := m.Get(f.Chat); there {
			return false
		}
	}
	if x.watches() && x.ops.IsWorker(f.Chat) {
		_, refused := why.(forbidden)
		return !refused && at.Of != f.Of
	}
	d, _ := deskOf(x.ops).(ChatDesk)
	if d == nil {
		return true
	}
	l, err := d.Changes(r.Context(), "", 0)
	return err == nil && !slices.ContainsFunc(l.Sessions, func(s fleetapi.DeskSession) bool {
		at := deskAt(s)
		return at.Chat == f.Chat && at.Of == f.Of
	})
}

// opens is nil when the caller may open a file at this moment.
func (x *chatFiles) opens(r *http.Request, f ledger.File) error {
	c, err := chatCaller(r)
	if err != nil {
		return err
	}
	no := forbidden{errors.New("this file is not yours to open")}
	mine := strings.EqualFold(f.Owner, c.login)
	switch {
	case f.State == ledger.FileGone:
		return ledger.ErrNoFile
	case !mine && !f.Sent:
		return no
	case mine && f.Chat == "", c.admin:
		return nil
	}
	at, err := x.at(r, f.Chat, false)
	if err == nil && at.Of == f.Of || mine && x.over(r, f, at, err) {
		return nil
	}
	return no
}

// session is the session or the slot that a request proves it is from: with
// the key fleetd gave it, on fleetd's own machine, or with its agent's key.
func (x *chatFiles) session(r *http.Request) (at attach.At, is bool, err error) {
	if h := r.Header.Get(fleetapi.FileSessionHeader); h != "" {
		at, ok := x.m.BySession(h)
		if !ok || callerOf(r) != nil {
			return at, true, forbidden{errors.New("this session's key is not good: fleetd gives a session a new one with the next file it is sent")}
		}
		return at, true, nil
	}
	slot, ok := verifiedAgent(r)
	if !ok || callerOf(r) != nil {
		return at, false, nil
	}
	for _, row := range x.watch.rows(time.Now()) {
		if row.Agent == slot && row.Task != "" {
			t, err := x.ops.TaskAgent(row.Task)
			if err != nil {
				return at, true, err
			}
			return attach.At{Chat: slot, Of: taskSeen(*t), Kind: attach.KindAgent, Task: t.ID}, true, nil
		}
	}
	return at, true, conflict{fmt.Errorf("%s has no open task, so no files", slot)}
}

// mayStart says that the caller can start a chat of any kind.
func (x *chatFiles) mayStart(r *http.Request, c chatRights) error {
	if c.admin || c.has(custom.ChatCreate) || c.given(allow.DeskCreate) {
		return nil
	}
	if m := x.chats.manager(); m != nil && len(x.chats.rights(callerOf(r), m)) > 0 {
		return nil
	}
	return c.refuse(custom.ChatCreate)
}

// take is the files of a message to at, with the caller's right to them. The
// message's own right is its route's to ask.
func (x *chatFiles) take(r *http.Request, at attach.At, ids []string) ([]ledger.File, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	if x.m == nil {
		return nil, errNoFiles
	}
	c, err := chatCaller(r)
	if err != nil {
		return nil, err
	}
	out, err := x.m.Take(c.login, at, ids)
	return out, attachErr(err)
}

// lay has the files of a message where the session reads them, and is the
// message as its writer is to say it: what they wrote, and what the session is
// told of the files. It is not signed yet: the note is inside what is signed.
// Files of other chats that the writer named in wrote are the session's too,
// when the writer may open them.
func (x *chatFiles) lay(r *http.Request, at attach.At, wrote string, files []ledger.File) (string, error) {
	if x.m == nil {
		return wrote, nil
	}
	if named := x.named(r, at, wrote); len(named) > 0 {
		x.m.Name(r.Context(), at, named)
	}
	said, err := x.m.Lay(r.Context(), at, wrote, files)
	return said, attachErr(err)
}

// give types a message with its files into a session of the desk, one message at a time.
func (x *chatFiles) give(r *http.Request, d ChatDesk, s fleetapi.DeskSession, by who.Person, wrote string, files []ledger.File, still func() error) error {
	leave, err := x.turns.enter(r.Context(), s.Name) // messages go in as they came, though one waits for its files
	if err != nil {
		return err
	}
	defer leave()
	text, err := x.lay(r, deskAt(s), wrote, files)
	if err != nil {
		return err
	}
	return x.going(deskAt(s), files, func() error {
		deskMemoryOf(x.ops).writes(r.Context(), s.Name, by.Sign(text))
		return d.Say(r.Context(), s.Name, by.Sign(text), still)
	})
}

// going binds files to the chat before their message goes, so that a stop of
// fleetd in between loses none, and takes it back when the message did not go.
func (x *chatFiles) going(at attach.At, files []ledger.File, send func() error) error {
	if x.m == nil || len(files) == 0 {
		return send()
	}
	back, err := x.m.Sending(at, files)
	if err != nil {
		return err
	}
	if err = send(); err != nil && !errors.Is(err, desk.ErrUnsure) {
		back()
	}
	return err
}

func (x *chatFiles) named(r *http.Request, at attach.At, wrote string) (out []ledger.File) {
	if x.m == nil {
		return nil
	}
	for _, id := range attach.NamedIn(wrote) {
		f, err := x.m.DB.File(id)
		if err == nil && f.State == ledger.FileReady && (f.Chat != at.Chat || f.Of != at.Of) && x.opens(r, f) == nil {
			out = append(out, f)
		}
	}
	return out
}

// forChat are a message's files as a chat with an agent keeps them, those that
// its writer named too: that chat has no command to ask for one.
func (x *chatFiles) forChat(r *http.Request, m *agentchat.Manager, profile string, at attach.At, wrote string, ids []string) (files []ledger.File, facts []fleetapi.ChatFile, err error) {
	if files, err = x.take(r, at, ids); err != nil {
		return nil, nil, err
	}
	if len(files) > 0 && !slices.Contains(m.Config().Profiles[profile].ToolsOf(), "Read") {
		return nil, nil, conflict{errors.New("this kind of chat cannot read files")}
	}
	all := files
	if x.m != nil && len(files) < x.m.Conf.Limits.MaxPerMessage {
		named := slices.DeleteFunc(x.named(r, at, wrote), func(f ledger.File) bool {
			return slices.ContainsFunc(files, func(have ledger.File) bool { return have.ID == f.ID })
		})
		all = append(slices.Clone(files), named[:min(len(named), x.m.Conf.Limits.MaxPerMessage-len(files))]...)
	}
	for _, f := range all {
		facts = append(facts, attach.Facts(f, false))
	}
	return files, facts, nil
}

// shown is a file of an agent's task as the caller may see it: as in the
// messages there, its owner's email address is for admins and the owner.
func (x *chatFiles) shown(c chatRights, f ledger.File) ledger.File {
	if c.admin || strings.EqualFold(f.Owner, c.login) || !x.ops.IsWorker(f.Chat) {
		return f
	}
	f.Name = attach.Without(f.Name, f.Owner)
	f.Owner, _, _ = strings.Cut(f.Owner, "@")
	return f
}

// chatFileRoutes registers PathFiles for attached files, and PathAbout.
func chatFileRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope),
	long func(func(http.ResponseWriter, *http.Request) (any, error)) func(http.ResponseWriter, *http.Request) (any, error), ops Ops, tok Tokens) {
	x := newChatFiles(ops)
	handle := func(pattern string, h func(w http.ResponseWriter, r *http.Request, c chatRights) (any, error), session func(r *http.Request, at attach.At) (any, error)) {
		route(pattern, long(live(func(w http.ResponseWriter, r *http.Request) (any, error) {
			if x.m == nil || tok.isSandbox(r) { // a guest's sandbox asks for no files
				if _, err := chatCaller(r); err != nil {
					return nil, err
				}
				return nil, errNoFiles
			}
			if at, is, err := x.session(r); is {
				if err == nil && session == nil {
					err = forbidden{errors.New("a session reads its files: it attaches none")}
				}
				if err != nil {
					return nil, chatErr(r, err)
				}
				v, err := session(r, at)
				return v, chatErr(r, err)
			}
			c, err := chatCaller(r)
			if err != nil {
				return nil, err
			}
			usedAPI(r, "files of a chat")
			leave, err := x.open.enter(c.login, "requests for files")
			if err != nil {
				return nil, err
			}
			defer leave()
			v, err := h(w, r, c)
			return v, chatErr(r, err)
		})), tailscale)
	}
	handle("POST "+fleetapi.PathFiles, func(w http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		var in fleetapi.FileNew
		if err := chatBody(w, r, &in); err != nil {
			return nil, err
		}
		if _, err := chatNow(r); err != nil { // the body took its time
			return nil, err
		}
		at, err := attach.At{}, error(nil)
		if in.Chat == "" {
			err = x.mayStart(r, c)
		} else {
			at, err = x.at(r, in.Chat, true)
		}
		if err != nil {
			return nil, err
		}
		put, err := x.m.New(r.Context(), c.login, at, in)
		if err != nil {
			return nil, err
		}
		chatLog("files: %q attaches %s to %q (%d bytes)", c.login, put.ID, in.Chat, in.Size)
		return created{put}, nil
	}, nil)
	one := func(r *http.Request) (ledger.File, error) {
		id := r.PathValue("id")
		if !attachID.MatchString(id) {
			return ledger.File{}, ledger.ErrNoFile
		}
		return x.m.DB.File(id)
	}
	handle("POST "+fleetapi.PathFiles+"/{id}"+fleetapi.PathFileDone, func(_ http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		f, err := one(r)
		if err != nil {
			return nil, err
		}
		if !strings.EqualFold(f.Owner, c.login) {
			return nil, attach.ErrElsewhere
		}
		if f.State == ledger.FileGone {
			return nil, ledger.ErrNoFile
		}
		if f.Chat != "" { // who may write to the chat, though not read it, may attach
			at, err := x.at(r, f.Chat, true)
			if err != nil {
				return nil, err
			}
			if at.Of != f.Of {
				return nil, attach.ErrElsewhere
			}
		}
		return x.m.Done(r.Context(), f)
	}, nil)
	handle("GET "+fleetapi.PathFiles+"/{id}", func(_ http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		f, err := one(r)
		if err != nil {
			return nil, err
		}
		if err := x.opens(r, f); err != nil {
			return nil, err
		}
		return x.m.Open(r.Context(), x.shown(c, f))
	}, func(r *http.Request, at attach.At) (any, error) {
		f, err := one(r)
		if err != nil {
			return nil, err
		}
		if !x.m.Has(at, f) {
			return nil, forbidden{errors.New("this file is not one of this session's: somebody who may open it must name it, by its id, in a message here")}
		}
		return x.m.Open(r.Context(), f)
	})
	list := func(at attach.At, as func(ledger.File) (ledger.File, bool)) (any, error) {
		all, err := x.m.DB.Files(at.Chat, at.Of, 200)
		if err != nil {
			return nil, err
		}
		out := fleetapi.AttachList{Files: []fleetapi.AttachInfo{}}
		for _, f := range all {
			if f, ok := as(f); ok {
				out.Files = append(out.Files, attach.Info(f))
			}
		}
		return out, nil
	}
	handle("GET "+fleetapi.PathChatFiles, func(_ http.ResponseWriter, r *http.Request, c chatRights) (any, error) {
		id := r.URL.Query().Get("chat")
		if id == "" {
			return nil, badRequest{errors.New("chat is required: whose files")}
		}
		at, err := x.at(r, id, false)
		if err != nil {
			return nil, err
		}
		return list(at, func(f ledger.File) (ledger.File, bool) { // what was named to a session is in its own chat's list
			return x.shown(c, f), f.Chat == at.Chat && f.Of == at.Of && (f.Sent || strings.EqualFold(f.Owner, c.login))
		})
	}, func(r *http.Request, at attach.At) (any, error) {
		return list(at, func(f ledger.File) (ledger.File, bool) { return f, true })
	})
	route("GET "+fleetapi.PathAbout, live(func(_ http.ResponseWriter, r *http.Request) (any, error) {
		if _, err := chatCaller(r); err != nil {
			return nil, err
		}
		out := fleetapi.About{Version: Version}
		if x.m != nil {
			out.Files = x.m.Limits()
		}
		if deskOf(x.ops) != nil && mayTerminal(r, x.ops) == nil {
			out.Terminals = 1
		}
		if _, err := tailscaleAdmin(r); err == nil && localNetOf(x.ops) != nil {
			out.LAN = 1
		}
		if c := callerOf(r); c != nil && c.Via == wayLAN && c.Role == string(fleetapi.RoleAdmin) {
			out.Device = selfID(r) // which host this is, as Tailscale names it: the device checks it before it uses the address
		}
		return out, nil
	}), tailscale)
}

func (t Tokens) isSandbox(r *http.Request) bool {
	_, is := t.sandboxOf(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	return is
}

// created is an answer with status 201.
type created struct{ v any }

// chatFilesOver is attach.Manager.Over: whether a session or a task is closed.
func chatFilesOver(ctx context.Context, ops Ops, p ledger.FilePlace) (over, stopped bool, err error) {
	if p.Kind == attach.KindAgent {
		t, err := ops.TaskAgent(p.Task)
		if err != nil {
			return false, false, err
		}
		return !t.Closed.IsZero() || taskSeen(*t) != p.Of, false, nil
	}
	d, _ := deskOf(ops).(ChatDesk)
	if d == nil {
		return false, false, errors.New("the desk is off")
	}
	l, err := d.Changes(ctx, "", 0)
	if err != nil {
		return false, false, err
	}
	for _, s := range l.Sessions {
		if at := deskAt(s); at.Chat == p.Chat && at.Of == p.Of {
			return false, !s.Running, nil
		}
	}
	return true, false, nil
}

// ChatFilesOver is chatFilesOver for fleetd's start.
func ChatFilesOver(ops Ops) func(context.Context, ledger.FilePlace) (over, stopped bool, err error) {
	return func(ctx context.Context, p ledger.FilePlace) (bool, bool, error) { return chatFilesOver(ctx, ops, p) }
}

// chatFileOf is a file of one chat by its id, as fleetd knows it.
type chatFileOf func(id string) (fleetapi.ChatFile, bool)

type attachKey struct{}

// filesIn are the files that a chat, whichever session it is at, was sent.
func filesIn(ctx context.Context, chat string) chatFileOf {
	m, _ := ctx.Value(attachKey{}).(*attach.Manager)
	if m == nil {
		return nil
	}
	return func(id string) (fleetapi.ChatFile, bool) {
		f, err := m.DB.File(id)
		return attach.Facts(f, false), err == nil && f.Chat == chat && f.Sent
	}
}

// splitFiles takes what a session was told of files off a person's message:
// only what is word for word what fleetd says of files of this very chat. All
// else that looks like it is somebody's words, and stays for all to read.
func splitFiles(m *fleetapi.ChatMessage, seen chatReader) {
	if m.Role != fleetapi.TurnUser || seen.files == nil {
		return
	}
	text, files := attach.SplitNote(m.Text)
	for _, f := range files {
		if is, ok := seen.files(f.ID); !ok || is != f {
			return
		}
	}
	if m.Text, m.Files = text, files; seen.show != nil {
		for i := range m.Files {
			m.Files[i].Name = seen.show("", m.Files[i].Name)
		}
	}
}

// cutFiles is splitFiles for a text that is not yet m's.
func cutFiles(m *fleetapi.ChatMessage, seen chatReader) func(string) string {
	return func(text string) string {
		m.Text = text
		splitFiles(m, seen)
		return m.Text
	}
}

// fileNames stand for the words of a message that has none.
func fileNames(files []fleetapi.ChatFile) string {
	var names []string
	for _, f := range files {
		names = append(names, f.Name)
	}
	return strings.Join(names, ", ")
}
