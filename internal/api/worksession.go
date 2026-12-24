package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/MelloB1989/karmax/internal/work"
)

// A session KARMAX started may use the record of live work under its own name:
// the one signed into its token. Who acts, for which session and what may be
// seen come from that name and the turn it is on, and a request that says
// otherwise is refused, not corrected. The handlers behind this are the ones
// the operator's token uses; what they get here is already checked.

// errNotYours refuses a request that speaks for somebody else.
var errNotYours = errors.New("a session acts under its own name only")

// workCall is one request of a session on its way to a handler.
type workCall struct {
	r    *http.Request
	is   apiSession
	body map[string]json.RawMessage
}

// sessionWork is every work route a session may use, with what has to hold for
// it. A route that is not here is refused.
var sessionWork = map[string]func(*Server, *workCall) error{
	"GET /api/work/status":     func(*Server, *workCall) error { return nil },
	"GET /api/work/items":      (*Server).sessionItems,
	"GET /api/work/items/{id}": (*Server).sessionItem,
	// Which chats, accounts and directories there are is for the operator.
	"GET /api/work/map": func(_ *Server, c *workCall) error {
		if !c.is.who.Operator {
			return fmt.Errorf("%w: the map is shown to the operator only", errNotYours)
		}
		return nil
	},
	"POST /api/work/items/{id}": (*Server).sessionUpdate,
	"POST /api/work/claim":      (*Server).sessionClaim,
	"POST /api/work/release":    (*Server).sessionRelease,
	"POST /api/work/done":       (*Server).sessionDone,
	"POST /api/work/note":       (*Server).sessionNote,
	"POST /api/work/join":       (*Server).sessionJoin,
	"POST /api/work/split":      (*Server).sessionSplit,
	"POST /api/work/heartbeat":  (*Server).sessionBeat,
	"POST /api/work/pack":       (*Server).sessionPack,
	"POST /api/work/recall":     (*Server).sessionPack,
	// These two change nothing: they ask the operator.
	"POST /api/work/map": func(_ *Server, c *workCall) error { return c.act(0) },
	"POST /api/work/dismiss": func(s *Server, c *workCall) error {
		if _, err := s.sessionReads(c, "item"); err != nil {
			return err
		}
		return c.act(0)
	},
}

// sessionMayWork reports that a request is from a session with a name, on one
// of its routes.
func sessionMayWork(ctx context.Context, pattern string) bool {
	return sessionOf(ctx).by.Kind != "" && sessionWork[pattern] != nil
}

// workAs checks a session's request before its handler sees it.
func (s *Server) workAs(route string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if scopeFromContext(r.Context()) == scopeFull {
			next(w, r)
			return
		}
		c := &workCall{r: r.Clone(r.Context()), is: sessionOf(r.Context())}
		c.r.SetPathValue("id", r.PathValue("id"))
		err := c.read(r.Body)
		if err == nil {
			err = sessionWork[route](s, c)
		}
		if err == nil && c.body != nil {
			var raw []byte
			raw, err = json.Marshal(c.body)
			c.r.Body, c.r.ContentLength = io.NopCloser(bytes.NewReader(raw)), int64(len(raw))
		}
		if errors.Is(err, errNotYours) {
			writeJSON(w, http.StatusForbidden, map[string]any{"error": err.Error(), "code": "not_yours"})
			return
		}
		if err != nil {
			workAnswer(w, nil, err)
			return
		}
		next(w, c.r)
	}
}

// read takes the body apart. The handlers' decoder reads "By" as "by", so a key
// that is not written as they name it is refused: it would be a second answer
// to who is asking.
func (c *workCall) read(body io.Reader) error {
	if c.r.Method != http.MethodPost {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(body, 1<<20)).Decode(&c.body); err != nil || c.body == nil {
		return fmt.Errorf("%w: the body must be a JSON object", work.ErrInvalid)
	}
	for k := range c.body {
		if strings.Trim(k, "abcdefghijklmnopqrstuvwxyz_") != "" {
			return fmt.Errorf("%w: unknown field %q", work.ErrInvalid, k)
		}
	}
	return nil
}

func (c *workCall) get(field string, v any) error {
	raw, ok := c.body[field]
	if !ok {
		return nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return fmt.Errorf("%w: %s: %v", work.ErrInvalid, field, err)
	}
	return nil
}

func (c *workCall) set(field string, v any) {
	c.body[field], _ = json.Marshal(v) // strings, bools and actors only
}

// own holds a field to the one value it may have: absent, empty or that.
func own[T comparable](c *workCall, field string, want T) error {
	var got, none T
	if err := c.get(field, &got); err != nil {
		return err
	}
	if got != none && got != want {
		return fmt.Errorf("%w: %s is %v, not %v", errNotYours, field, want, got)
	}
	c.set(field, want)
	return nil
}

// me refuses an actor who is not this session.
func (c *workCall) me(field string, a work.Actor) error {
	if a.Kind != "" && a.Kind != c.is.by.Kind || a.Session != "" && a.Session != c.is.by.Session {
		return fmt.Errorf("%w: %s names %s:%s, and this is %s:%s", errNotYours, field, a.Kind, a.Session, c.is.by.Kind, c.is.by.Session)
	}
	return nil
}

// act puts the session down as who acts. epoch is that of the item as it was
// checked, so that a change of owner since then is refused.
func (c *workCall) act(epoch int64) error {
	var by work.Actor
	if err := c.get("by", &by); err != nil {
		return err
	}
	if err := c.me("by", by); err != nil {
		return err
	}
	by.Kind, by.Session = c.is.by.Kind, c.is.by.Session
	if by.Epoch == 0 {
		by.Epoch = epoch
	}
	c.set("by", by)
	return nil
}

// audience is whose words the session may be shown now. Nobody, between turns
// and where it is not known, is "" and false: the record takes "" for everybody.
func (is apiSession) audience() (string, bool) {
	switch {
	case is.who.Operator:
		return work.AudienceOperator, true
	case is.who.Conversation != "" && is.who.Conversation != work.AudienceOperator:
		return is.who.Conversation, true
	}
	return "", false
}

// currentItem is the item that stands for id now, as the record's own changes
// take it.
func (s *Server) currentItem(ctx context.Context, id string) (it work.Item, err error) {
	for seen := map[string]bool{}; ; id = it.JoinedInto {
		if it, err = s.work.svc.Get(ctx, id); err != nil || it.JoinedInto == "" || seen[it.ID] {
			return it, err
		}
		seen[it.ID] = true
	}
}

// shows is an item as the session may see it now: whole for the operator, by
// its own chat's events for a chat, and between turns only what it owns.
// Anything else is not found.
func (s *Server) shows(ctx context.Context, is apiSession, it work.Item) (work.Item, error) {
	audience, known := is.audience()
	switch {
	case is.who.Operator, !known && it.Owner.Names(is.by):
		return it, nil
	case known:
		return s.work.svc.View(ctx, it.ID, audience)
	}
	return work.Item{}, fmt.Errorf("%w: item %s", work.ErrNotFound, it.ID)
}

// shownItem is an item in the answer to a change, cut to what the caller may
// see; one they may not see at all is named and no more.
func (s *Server) shownItem(ctx context.Context, it work.Item, err error) work.Item {
	is := sessionOf(ctx)
	if err != nil || is.by.Kind == "" {
		return it
	}
	seen, err := s.shows(ctx, is, it)
	if err != nil {
		return work.Item{V: it.V, ID: it.ID, Status: it.Status, Epoch: it.Epoch, Owner: work.Owner{Kind: it.Owner.Kind, Sessions: []string{}},
			Helpers: []work.Helper{}, Watching: []string{}, Refs: []work.Ref{}, Related: []work.Related{}, NotSame: []string{}}
	}
	return seen
}

// sessionReads is the item a field of the body names, which the session may see
// now.
func (s *Server) sessionReads(c *workCall, field string) (work.Item, error) {
	var id string
	if err := c.get(field, &id); err != nil {
		return work.Item{}, err
	}
	it, err := s.currentItem(c.r.Context(), id)
	if err != nil {
		return it, err
	}
	if _, err := s.shows(c.r.Context(), c.is, it); err != nil {
		return it, err
	}
	c.set(field, it.ID)
	return it, nil
}

// sessionOwns is the item id, which has to be the session's own: nobody else's,
// and claimed by name if it was only handed to its kind.
func (s *Server) sessionOwns(c *workCall, id string) (work.Item, error) {
	it, err := s.currentItem(c.r.Context(), id)
	if err != nil || it.Owner.Names(c.is.by) {
		return it, err
	}
	if _, err := s.shows(c.r.Context(), c.is, it); err != nil {
		return it, err
	}
	return it, notOwned(it)
}

func notOwned(it work.Item) error {
	if it.Owner.Kind == "" {
		return fmt.Errorf("%w: nobody has %s; claim it first", work.ErrOwned, it.ID)
	}
	return fmt.Errorf("%w: %s has %s", work.ErrOwned, it.Owner.Kind, it.ID)
}

// othersHave reports a live item that somebody else works on.
func othersHave(it work.Item, by work.Actor) bool {
	handed := it.Owner.Kind == by.Kind && len(it.Owner.Sessions) == 0
	return it.Status.Live() && it.Owner.Kind != "" && !handed && !it.Owner.Names(by)
}

func (s *Server) sessionItems(c *workCall) error {
	q := c.r.URL.Query()
	audience, known := c.is.audience()
	if asked := q.Get("audience"); asked != "" && asked != audience {
		return fmt.Errorf("%w: audience", errNotYours)
	}
	q.Del("audience")
	switch {
	case !known: // its own
		if k, id := q.Get("owner"), q.Get("session"); k != "" && k != string(c.is.by.Kind) || id != "" && id != c.is.by.Session {
			return fmt.Errorf("%w: between turns it is shown its own items only", errNotYours)
		}
		q.Set("owner", string(c.is.by.Kind))
		q.Set("session", c.is.by.Session)
	case !c.is.who.Operator:
		q.Set("audience", audience)
	}
	c.r.URL.RawQuery = q.Encode()
	return nil
}

func (s *Server) sessionItem(c *workCall) error {
	q := c.r.URL.Query()
	audience, known := c.is.audience()
	if asked := q.Get("audience"); asked != "" && asked != audience {
		return fmt.Errorf("%w: audience", errNotYours)
	}
	it, err := s.currentItem(c.r.Context(), c.r.PathValue("id"))
	if err != nil {
		return err
	}
	if _, err := s.shows(c.r.Context(), c.is, it); err != nil {
		return err
	}
	c.r.SetPathValue("id", it.ID)
	q.Del("audience")
	if known {
		q.Set("audience", audience)
	}
	c.r.URL.RawQuery = q.Encode()
	return nil
}

func (s *Server) sessionUpdate(c *workCall) error {
	it, err := s.sessionOwns(c, c.r.PathValue("id"))
	if err != nil {
		return err
	}
	c.r.SetPathValue("id", it.ID)
	var watch string
	if err := errors.Join(c.get("watch", &watch), c.me("watch", work.Actor{Session: watch})); err != nil {
		return err
	}
	var help *work.Helper
	if err := c.get("help", &help); err != nil {
		return err
	}
	if help != nil {
		if err := c.me("help", work.Actor{Session: help.Session}); err != nil {
			return err
		}
		c.set("help", help)
	}
	return c.act(it.Epoch)
}

func (s *Server) sessionClaim(c *workCall) error {
	var taken work.Taking
	if err := c.get("taken", &taken); err != nil {
		return err
	}
	if taken != "" && taken != work.Taken {
		return fmt.Errorf("%w: only KARMAX infers what the operator took", errNotYours)
	}
	it, err := s.sessionReads(c, "item")
	if err != nil {
		return err
	}
	if othersHave(it, c.is.by) {
		return notOwned(it)
	}
	return c.act(it.Epoch)
}

func (s *Server) sessionRelease(c *workCall) error {
	var to work.Actor
	if err := c.get("to", &to); err != nil {
		return err
	}
	// Back to the orchestrator, whichever session of it comes first, or to nobody.
	if handBack := to.Kind == work.Orchestrator && to.Session == ""; !handBack {
		if err := c.me("to", to); err != nil {
			return err
		}
	}
	c.set("to", to)
	return s.sessionActs(c)
}

func (s *Server) sessionDone(c *workCall) error {
	var passed bool
	var successes int
	if err := errors.Join(c.get("check_passed", &passed), c.get("successes", &successes)); err != nil {
		return err
	}
	if passed || successes != 0 {
		return fmt.Errorf("%w: only a check says that it passed", errNotYours)
	}
	return s.sessionActs(c)
}

// sessionActs is a change to an item the session owns, named in the body.
func (s *Server) sessionActs(c *workCall) error {
	var id string
	if err := c.get("item", &id); err != nil {
		return err
	}
	it, err := s.sessionOwns(c, id)
	if err != nil {
		return err
	}
	c.set("item", it.ID)
	return c.act(it.Epoch)
}

func (s *Server) sessionNote(c *workCall) error {
	var id string
	if err := c.get("item", &id); err != nil {
		return err
	}
	if id != "" {
		if _, err := s.sessionReads(c, "item"); err != nil {
			return err
		}
	} else if !c.is.who.Operator {
		return fmt.Errorf("%w: a note on a whole company is the operator's; name an item", errNotYours)
	}
	audience, known := c.is.audience()
	if !known {
		audience = work.AudienceOperator
	}
	if err := own(c, "audience", audience); err != nil {
		return err
	}
	return c.act(0)
}

func (s *Server) sessionJoin(c *workCall) error {
	from, err := s.sessionReads(c, "from")
	if err != nil {
		return err
	}
	into, err := s.sessionReads(c, "into")
	if err != nil {
		return err
	}
	for _, it := range []work.Item{from, into} {
		if othersHave(it, c.is.by) {
			return notOwned(it)
		}
	}
	return c.act(from.Epoch)
}

func (s *Server) sessionSplit(c *workCall) error {
	it, err := s.sessionReads(c, "item")
	if err != nil {
		return err
	}
	if othersHave(it, c.is.by) {
		return notOwned(it)
	}
	return c.act(it.Epoch)
}

func (s *Server) sessionBeat(c *workCall) error {
	return errors.Join(own(c, "session", c.is.by.Session), own(c, "kind", c.is.by.Kind), own(c, "boundary", ""))
}

// sessionPack is for the pack and for recall: both tell the session what its
// asker may hear.
func (s *Server) sessionPack(c *workCall) error {
	if _, known := c.is.audience(); !known {
		return fmt.Errorf("%w: it answers nobody now", errNotYours)
	}
	conversation := ""
	if !c.is.who.Operator {
		conversation = c.is.who.Conversation
	}
	if err := errors.Join(own(c, "session", c.is.by.Session), own(c, "kind", c.is.by.Kind),
		own(c, "operator", c.is.who.Operator), own(c, "conversation", conversation)); err != nil {
		return err
	}
	var id string
	if err := c.get("item", &id); err != nil || id == "" {
		return err
	}
	_, err := s.sessionReads(c, "item")
	return err
}
