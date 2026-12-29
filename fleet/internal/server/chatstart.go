package server

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// deskAsks is the scope of a request that starts a session on this host, in the ledger.
const deskAsks = "desk"

var errOtherStart = conflict{errors.New("this id was used for another request: make a new one for each")}

// startOnce has start make a session on this host, whose own name is made of
// id. With a client's own id of the request it is made once, whatever becomes
// of the connection or of fleetd: asked again, the answer is that session.
func startOnce(r *http.Request, d ChatDesk, files *chatFiles, c chatRights, in fleetapi.ChatCreate, start func(r *http.Request, id string) (any, error)) (any, error) {
	if in.ID == "" {
		return start(r, chatID())
	}
	if err := askID(in.ID); err != nil {
		return nil, err
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(b)
	ask := ledger.ChatAsk{Login: c.login, Scope: deskAsks, ID: in.ID, Sum: hex.EncodeToString(sum[:])}
	return files.onces.once(r, c.login, in.ID, deskAsks, in, func(r *http.Request) (any, error) {
		id := sha256.Sum256([]byte(strings.ToLower(c.login) + "\n" + in.ID))
		name, q := hex.EncodeToString(id[:8]), queueIn(r.Context())
		if q != nil {
			had, err := q.DB.ChatAsked(c.login, deskAsks, in.ID)
			switch {
			case err != nil:
				return nil, err
			case had != nil && had.Sum != ask.Sum:
				return nil, errOtherStart
			case had != nil:
				return startedAs(r, d, c, had.Chat)
			}
		}
		if in.Name == "" && in.Folder == "" { // fleetd may have stopped before it noted it
			if v, err := startedAs(r, d, c, "chat-"+name); err == nil {
				v.Warning = "the session was there already; whether its first message was delivered is not known"
				return v, nil
			}
		}
		v, err := start(r, name)
		if s, ok := v.(fleetapi.ChatSession); ok && err == nil && q != nil {
			ask.Chat = s.ID
			if err := q.DB.NoteAsk(ask); err != nil { // it runs all the same
				chatLog("chat: the request that started %s: %v", s.ID, err)
			}
		}
		return v, err
	})
}

// startedAs is the session that a request of c's started before.
func startedAs(r *http.Request, d ChatDesk, c chatRights, name string) (fleetapi.ChatSession, error) {
	gone := conflict{errors.New("the session that this request started has ended: make a new id for another")}
	l, err := d.Changes(r.Context(), "", 0)
	if err != nil {
		return fleetapi.ChatSession{}, err
	}
	i := slices.IndexFunc(l.Sessions, func(s fleetapi.DeskSession) bool { return s.Name == name })
	if i < 0 {
		return fleetapi.ChatSession{}, gone
	}
	s := l.Sessions[i]
	if !strings.EqualFold(cmp.Or(s.Owner, c.login), c.login) && c.may(custom.ChatView, s) != nil {
		return fleetapi.ChatSession{}, gone
	}
	out := chatView(s)
	out.Can = c.can(s)
	return out, nil
}
