package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// DevpodOps is the daemon's devpods (docs/DEVPODS.md); Devpods is nil when the fleet has none.
type DevpodOps interface {
	Devpods() *devpods.Manager
	// DevpodRecord is what a chat's devpods asked for, the newest first.
	DevpodRecord(chat string) ([]api.Record, error)
	// DevpodSpool is a new file for a backup on its way to a devpod.
	DevpodSpool() (*os.File, error)
}

func (a agentChats) devpodOps() (DevpodOps, *devpods.Manager) {
	o, err := opsAs[DevpodOps](a.ops)
	if err != nil {
		return nil, nil
	}
	return o, o.Devpods()
}

// ownPod says whether a caller is the chat's owner, on a device of their own.
// No other right counts here, not an admin's either: what is handed over is a person's own.
func ownPod(c *Caller, x agentchat.Chat) bool {
	return c != nil && c.Login != "" && strings.EqualFold(c.Login, x.Owner)
}

// maySteer is nil when a caller who may use a chat may also write in it,
// answer, stop an answer and change it. In a devpod only its owner may, and no
// other right counts: what runs there can read the owner's logins. Others see
// the chat, and end it. m's lock may be held (Send, Answer), so nothing here may take it.
func (a agentChats) maySteer(c *Caller, m *agentchat.Manager, x agentchat.Chat) error {
	if ownPod(c, x) || x.Pod == nil && !m.Config().Profiles[x.Profile].Devpod {
		return nil
	}
	return forbidden{errors.New("only its owner writes in this chat or changes it: it runs in their devpod. You may see it and end it")}
}

var errSharedDevice = errors.New("a device that is shared from another tailnet has no part in a devpod's access and backups")

// devpod answers the routes of docs/DEVPODS.md; done is false for any other.
func (a agentChats) devpod(w http.ResponseWriter, r *http.Request, m *agentchat.Manager) (v any, done bool, err error) {
	id := r.PathValue("id")
	ask := r.PathValue("ask")
	isAccess := ask != "" || strings.HasSuffix(r.URL.Path, api.PathAccess)
	if !isAccess && !strings.HasSuffix(r.URL.Path, api.PathBackup) {
		return nil, false, nil
	}
	c, err := a.now(r)
	if err != nil {
		return nil, true, err
	}
	x, ok := m.Get(id)
	o, pods := a.devpodOps()
	own := ok && ownPod(c, x) && a.may(c, m, x)
	reads := isAccess && r.Method == http.MethodGet && c.Role == string(fleetapi.RoleAdmin) && a.may(c, m, x) // the record has names alone
	if !ok || pods == nil || m.PodState(id) == nil || !own && !reads {
		return nil, true, noChat(id)
	}
	if c.Shared {
		return nil, true, forbidden{errSharedDevice}
	}
	switch {
	case ask != "":
		v, err = a.answerAccess(w, r, pods, c, x, ask)
	case isAccess && r.Method == http.MethodPut:
		var in api.Offer
		if err := chatBody(w, r, &in); err != nil {
			return nil, true, err
		}
		if err := pods.Broker.Offer(id, strings.ToLower(c.Login), in.Access); errors.Is(err, access.ErrNoClient) {
			return nil, true, conflict{errors.New("no stream with access=1 is open on this chat")}
		} else if err != nil {
			return nil, true, accessErr(err)
		}
		v, err = podAccess(o, pods, id)
	case isAccess && r.Method == http.MethodDelete:
		how := pods.Broker.Wipe(id)
		chatLog("chat: %q wiped the access of %s: %s", c.Login, id, how)
		v = map[string]string{"how": how}
	case isAccess:
		v, err = podAccess(o, pods, id)
	case r.Method == http.MethodPut:
		v, err = a.putBackup(w, r, m, o, c, x)
	default:
		v, err = getBackup(w, r, m, pods, x)
	}
	return v, true, err
}

func podAccess(o DevpodOps, pods *devpods.Manager, id string) (any, error) {
	out := pods.Broker.Access(id)
	filed, err := o.DevpodRecord(id)
	if err != nil {
		return nil, err
	}
	// The ledger has the chat's own entries, from before fleetd started too. What
	// the broker knows beyond them is what another chat of the person was given
	// and this one may use.
	type entry struct {
		at                             int64
		login, device, kind, name, how string
	}
	of := func(r api.Record) entry {
		return entry{r.Time.UnixMilli(), r.Login, r.Device, r.Kind, r.Name, r.How}
	}
	own := map[entry]bool{}
	for _, r := range filed {
		own[of(r)] = true
	}
	for _, r := range out.Record {
		if own[of(r)] {
			continue
		}
		at := slices.IndexFunc(filed, func(x api.Record) bool { return x.Time.Before(r.Time) })
		if at < 0 {
			at = len(filed)
		}
		filed = slices.Insert(filed, at, r)
	}
	out.Record = filed[:min(len(filed), 200)]
	return out, nil
}

func (a agentChats) answerAccess(w http.ResponseWriter, r *http.Request, pods *devpods.Manager, c *Caller, x agentchat.Chat, ask string) (any, error) {
	var in api.Answer
	if err := chatBody(w, r, &in); err != nil {
		return nil, badRequest{errors.New("the answer cannot be read: want values and expires, or refuse")} // the body may have a value in it
	}
	if err := pods.Broker.AnswerFrom(x.ID, strings.ToLower(c.Login), c.StableID, ask, in); err != nil {
		return nil, accessErr(err)
	}
	return map[string]bool{"ok": true}, nil
}

func accessErr(err error) error {
	switch {
	case errors.Is(err, access.ErrNoClient):
		return forbidden{err}
	case errors.Is(err, access.ErrOver):
		return conflict{err}
	case errors.Is(err, access.ErrBad):
		return badRequest{err}
	}
	return err
}

func getBackup(w http.ResponseWriter, r *http.Request, m *agentchat.Manager, pods *devpods.Manager, x agentchat.Chat) (any, error) {
	state := m.PodState(x.ID)
	switch {
	case state.State != api.Running:
		return nil, conflict{errors.New("the chat's devpod does not run, and its backup is nowhere else")}
	case x.Turn != nil:
		return nil, conflict{errors.New("a turn runs: there is a new backup after it")}
	case x.Pod == nil || x.Pod.Backup == "":
		return nil, conflict{errors.New("there is no backup yet")}
	}
	tag := `"` + x.Pod.Backup + `"`
	if r.Header.Get("If-None-Match") == tag {
		w.Header().Set("ETag", tag)
		w.WriteHeader(http.StatusNotModified)
		return streamed{}, nil
	}
	w.Header().Set("ETag", tag)
	w.Header().Set("Content-Length", strconv.FormatInt(x.Pod.Size, 10)) // one that is cut short is an error for the client
	sw := &startWriter{w: w, contentType: "application/gzip"}
	if err := pods.Backup(r.Context(), x.ID, x.Pod.Backup, sw); err != nil && !sw.started {
		w.Header().Del("ETag")
		w.Header().Del("Content-Length")
		return nil, conflict{fmt.Errorf("the backup could not be read: %w", err)}
	}
	return streamed{}, nil
}

func (a agentChats) putBackup(w http.ResponseWriter, r *http.Request, m *agentchat.Manager, o DevpodOps, c *Caller, x agentchat.Chat) (any, error) {
	if m.PodState(x.ID).State != api.Lost { // before the whole of it is read
		return nil, conflict{agentchat.ErrNotGone}
	}
	leave, err := agentWrites.enter(c.Login, "writes")
	if err != nil {
		return nil, err
	}
	defer leave()
	f, err := o.DevpodSpool()
	if err != nil {
		return nil, err
	}
	taken := false
	defer func() {
		f.Close()
		if !taken {
			os.Remove(f.Name())
		}
	}()
	if _, err := io.Copy(f, http.MaxBytesReader(w, r.Body, api.MostBackup)); errors.As(err, new(*http.MaxBytesError)) {
		return nil, badRequest{fmt.Errorf("a backup has at most %d MB", api.MostBackup>>20)}
	} else if err != nil {
		return nil, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	is, err := devpods.ReadManifest(f)
	if err != nil {
		return nil, badRequest{fmt.Errorf("this is no backup of a chat: %w", err)}
	}
	if is.Chat != x.ID {
		return nil, badRequest{errors.New("this is the backup of another chat")}
	}
	if err := m.PodRestore(x.ID, is.Session, f.Name(), time.Now()); errors.Is(err, agentchat.ErrNotGone) || errors.Is(err, devpods.ErrThere) {
		return nil, conflict{err}
	} else if err != nil {
		return nil, err
	}
	taken = true
	chatLog("chat: %q gave %s its backup", c.Login, x.ID)
	return map[string]bool{"ok": true}, nil
}

func samePod(a, b *api.State) bool { return a == b || a != nil && b != nil && *a == *b }

// podStream is what a stream with access=1 is told beside the chat itself. Its
// zero value, of any other stream, tells nothing.
type podStream struct {
	stop   func()
	more   <-chan struct{}
	sub    *devpods.Sub
	open   []api.Ask
	backup string // the last one told
}

func (a agentChats) podStream(r *http.Request, c *Caller, x agentchat.Chat) *podStream {
	p := &podStream{stop: func() {}}
	_, pods := a.devpodOps()
	if pods == nil || r.URL.Query().Get("access") != "1" || !ownPod(c, x) || c.Shared {
		return p
	}
	sub, stop := pods.Watch(x.ID)
	gone := pods.Broker.Connect(x.ID, strings.ToLower(c.Login), c.StableID)
	p.sub, p.more, p.open = sub, sub.More, pods.Broker.Access(x.ID).Open
	p.stop = func() { gone(); stop() }
	return p
}

func (p *podStream) tell(e *events, x agentchat.Chat) error {
	if p.sub == nil {
		return nil
	}
	told := map[string]bool{}
	for _, ask := range p.open {
		told[ask.ID] = true
		if err := e.send(api.EventAccess, "", ask); err != nil {
			return err
		}
	}
	p.open = nil
	for _, ev := range p.sub.Take() {
		if ask, ok := ev.Data.(api.Ask); ok && told[ask.ID] {
			continue
		}
		if err := e.send(ev.Name, "", ev.Data); err != nil {
			return err
		}
	}
	if x.Pod != nil && x.Pod.Backup != "" && x.Pod.Backup != p.backup {
		p.backup = x.Pod.Backup
		return e.send(api.EventBackup, "", api.Backup{Sum: x.Pod.Backup, Time: x.Pod.At})
	}
	return nil
}
