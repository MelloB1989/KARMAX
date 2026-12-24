package pack

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// What a session did, as Did names it.
const (
	DidCommit = "commit"
	DidPush   = "push"
	// DidPR: the session made or changed a pull request.
	DidPR = "pr"
)

// Did is something a session did to a repository, once git itself says so.
type Did struct {
	What   string `json:"what"`
	Repo   string `json:"repo"`
	Branch string `json:"branch,omitempty"`
	Head   string `json:"head,omitempty"`
	PR     int    `json:"pr,omitempty"`
}

// Request is what POST /api/work/pack and /api/work/recall take. Whoever
// sends it holds the operator's own token.
type Request struct {
	Session string         `json:"session"`
	Kind    work.OwnerKind `json:"kind,omitempty"`
	// Operator: the session is the operator's own. Else Conversation is the
	// chat it answers. One of them is required, so that nobody is taken for
	// the operator by leaving something out.
	Operator     bool   `json:"operator,omitempty"`
	Conversation string `json:"conversation,omitempty"`

	Directory string `json:"directory,omitempty"`
	Remote    string `json:"remote,omitempty"`
	Branch    string `json:"branch,omitempty"`
	Head      string `json:"head,omitempty"`

	Item     string     `json:"item,omitempty"`
	Refs     []work.Ref `json:"refs,omitempty"`
	People   []string   `json:"people,omitempty"`
	HasRules bool       `json:"has_rules,omitempty"`

	// Have is the hash of the pack the session was last given: the same one is
	// not sent again. Confirm is the hash of one it says did arrive.
	Have    string `json:"have,omitempty"`
	Confirm string `json:"confirm,omitempty"`
	// WaitMS bounds how long memory may take, for a caller with a limit of its
	// own; it only shortens the wait.
	WaitMS int `json:"wait_ms,omitempty"`
	// Report: nothing is asked for. It says that the session is alive, what it
	// Did, and which pack arrived.
	Report bool  `json:"report,omitempty"`
	Did    []Did `json:"did,omitempty"`
	// Keywords are what /api/work/recall looks for.
	Keywords []string `json:"keywords,omitempty"`
}

// Answer is what both routes give. Mode "off" is KARMAX saying it is off.
type Answer struct {
	Mode string `json:"mode,omitempty"`
	Pack *Pack  `json:"pack,omitempty"`
	// Same: the pack is the one the session has.
	Same  bool     `json:"same,omitempty"`
	Hits  []string `json:"hits,omitempty"`
	Error string   `json:"error,omitempty"`
}

// Receipt states.
const (
	Sent  = "sent"
	Given = "given"
)

// Ledger is what the routes write to the record of live work.
type Ledger interface {
	AddReceipt(ctx context.Context, r work.Receipt) error
	Heartbeat(ctx context.Context, b work.Beat) (work.Session, error)
}

// Handler serves POST /api/work/pack and /api/work/recall.
type Handler struct {
	Packs *Builder
	Work  Ledger
	// On is asked at each call; nil is FromEnv.
	On func() bool
	// Did, when set, hears what a session did. It must not block.
	Did func(ctx context.Context, s Session, d Did)
	Log *zap.Logger
}

func (h *Handler) on() bool {
	if h.On != nil {
		return h.On()
	}
	return FromEnv()
}

func (h *Handler) warn(msg string, err error) {
	if h.Log != nil {
		h.Log.Warn(msg, zap.Error(err))
	}
}

func answer(w http.ResponseWriter, status int, a Answer) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(a)
}

// read is the request, false when it was answered already.
func (h *Handler) read(w http.ResponseWriter, r *http.Request) (Request, Session, bool) {
	var in Request
	if !h.on() {
		answer(w, http.StatusOK, Answer{Mode: "off"})
		return in, Session{}, false
	}
	d := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	d.DisallowUnknownFields()
	err := d.Decode(&in)
	switch {
	case err != nil:
	case in.Session == "" || len(in.Session) > 190:
		err = fmt.Errorf("a session of at most 190 characters is required")
	case !in.Operator && in.Conversation == "":
		err = fmt.Errorf("say who the session answers: operator, or a conversation")
	case in.Kind == "" && in.Operator:
		in.Kind = work.Operator
	case !slices.Contains([]work.OwnerKind{work.Orchestrator, work.Loop, work.Task, work.Fleet, work.Operator}, in.Kind):
		err = fmt.Errorf("unknown kind %q", in.Kind)
	}
	if err != nil {
		answer(w, http.StatusBadRequest, Answer{Error: err.Error()})
		return in, Session{}, false
	}
	if h.Log != nil && (!in.Operator || in.Kind != work.Operator) {
		// Whoever holds the token is believed about whom a session answers.
		h.Log.Info("pack: asked for by the operator's token", zap.String("path", r.URL.Path), zap.String("session", in.Session),
			zap.String("kind", string(in.Kind)), zap.Bool("operator", in.Operator), zap.String("conversation", in.Conversation))
	}
	return in, Session{ID: in.Session, Kind: in.Kind, Asker: memory.Asker{Operator: in.Operator, Conversation: in.Conversation},
		Directory: in.Directory, Remote: in.Remote, Branch: in.Branch, Item: in.Item, Refs: in.Refs, People: in.People, HasRules: in.HasRules,
		wait: time.Duration(in.WaitMS) * time.Millisecond}, true
}

// ServePack answers one session with its pack, and keeps a receipt. Nothing
// that fails to be written stops the pack.
func (h *Handler) ServePack(w http.ResponseWriter, r *http.Request) {
	in, s, ok := h.read(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if in.Directory != "" || in.Remote != "" {
		if _, err := h.Work.Heartbeat(ctx, work.Beat{Session: in.Session, Kind: in.Kind, Directory: in.Directory, Remote: in.Remote, Branch: in.Branch, Head: in.Head}); err != nil {
			h.warn("pack: could not record that a session is alive", err)
		}
	}
	if in.Confirm != "" {
		h.receipt(ctx, work.Receipt{Session: in.Session, Item: in.Item, Hash: in.Confirm, State: Given})
	}
	if in.Report {
		for _, d := range in.Did {
			if h.Did != nil {
				h.Did(ctx, s, d)
			}
		}
		answer(w, http.StatusOK, Answer{Mode: "on"})
		return
	}
	p, err := h.Give(ctx, s, in.Have)
	switch {
	case err != nil:
		h.warn("pack: could not be built", err)
		answer(w, http.StatusServiceUnavailable, Answer{Error: "the record of work cannot be read"})
	case p == nil:
		answer(w, http.StatusOK, Answer{Mode: "on", Same: true})
	default:
		answer(w, http.StatusOK, Answer{Mode: "on", Pack: p})
	}
}

// Give is the pack for s with its receipt, nil when it is the one s has.
func (h *Handler) Give(ctx context.Context, s Session, have string) (*Pack, error) {
	p, err := h.Packs.Build(ctx, s)
	if err != nil {
		return nil, err
	}
	if have != "" && p.Hash == have && p.State == Full {
		return nil, nil
	}
	if p.Hash != have && p.Text != "" {
		state := Sent
		if p.State != Full {
			state += ", " + string(p.State)
		}
		h.receipt(ctx, work.Receipt{Session: s.ID, Item: p.Item, Hash: p.Hash, State: state})
	}
	return &p, nil
}

func (h *Handler) receipt(ctx context.Context, r work.Receipt) {
	if err := h.Work.AddReceipt(ctx, r); err != nil {
		h.warn("pack: a receipt could not be kept", err)
	}
}

// maxHits is how many search results a prompt is given.
const maxHits = 5

// recallWait is how long a prompt waits for its own search. What comes later is
// given with the next prompt.
const recallWait = 250 * time.Millisecond

// maxSearches is how many searches may run at once, for all sessions.
const maxSearches = 4

// ServeRecall answers a few keywords with what memory finds, each result
// saying whose it is and from when. It does not wait for a slow search. Without
// PartSearch, which is not in Lean, there are none.
func (h *Handler) ServeRecall(w http.ResponseWriter, r *http.Request) {
	in, s, ok := h.read(w, r)
	if !ok {
		return
	}
	answer(w, http.StatusOK, Answer{Mode: "on", Hits: h.Packs.hits(r.Context(), s, in.Keywords)})
}

func (b *Builder) hits(ctx context.Context, s Session, keywords []string) []string {
	text := cut(plain(strings.Join(keywords, " ")), 200)
	if b.mem == nil || !b.has(PartSearch) || strings.TrimSpace(text) == "" {
		return nil
	}
	if s.Asker.Operator && (s.Directory != "" || s.Remote != "") {
		at, err := b.rec.SessionBoundary(ctx, s.Directory, s.Remote)
		if err != nil {
			return nil
		}
		s.Boundary = at
	}
	var found []memory.SearchResult
	take := func(q *question) bool {
		select {
		case <-q.done:
			if q.err == nil && q.rec.DegradedSince.IsZero() {
				found = append(found, q.rec.Results...)
			}
			return true
		default:
			return false
		}
	}
	b.mu.Lock()
	last := b.late[s.ID]
	b.mu.Unlock()
	if last == nil || take(last) {
		if q := b.search(ctx, s, text); q != nil {
			wait := time.NewTimer(recallWait)
			defer wait.Stop()
			select {
			case <-q.done:
			case <-wait.C:
			case <-ctx.Done():
			}
			if take(q) {
				q = nil
			}
			b.await(s.ID, q)
		}
	}
	var out []string
	for _, r := range b.keep(s, found) {
		if len(out) < maxHits && r.AsOf.IsZero() {
			out = append(out, b.memoryLine(s, r)+whose(r.Entry.Source))
		}
	}
	return out
}

// search starts a search in the background, nil when enough run already.
func (b *Builder) search(ctx context.Context, s Session, text string) *question {
	b.mu.Lock()
	n := 0
	for k := range b.asked {
		if strings.HasPrefix(k, "search|") {
			n++
		}
	}
	b.mu.Unlock()
	if n >= maxSearches {
		return nil
	}
	return b.question(ctx, fmt.Sprintf("search|%v|%s", s.Asker, text), func(ctx context.Context) (memory.Recalled, error) {
		return b.mem.Recall(ctx, memory.Query{Text: text, TopK: 3 * maxHits}, s.Asker)
	})
}

// await notes the search a session has yet to hear of, nil for none.
func (b *Builder) await(session string, q *question) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if delete(b.late, session); q == nil {
		return
	}
	for k := range b.late { // of sessions that never asked again
		if len(b.late) < maxHeld {
			break
		}
		delete(b.late, k)
	}
	b.late[session] = q
}

// whose labels a search result: what it is about was guessed, not known.
func whose(s memory.Source) string {
	switch {
	case s.Boundary != "" && s.Channel != "":
		return " [" + s.Boundary + ", from " + s.Channel + "]"
	case s.Boundary != "":
		return " [" + s.Boundary + "]"
	case s.Channel != "":
		return " [company unknown, from " + s.Channel + "]"
	}
	return " [company unknown]"
}
