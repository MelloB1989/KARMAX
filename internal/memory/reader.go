package memory

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Reader reads memory for one asker: every kind of read there is, each with
// the rule of Recall. Code outside this package reads through one. The
// Manager's own read methods answer as for nobody known, so with scopes on a
// reader that forgot to say who is asking is told nothing.
type Reader struct {
	m   *Manager
	who Asker
}

// As is memory as an asker may read it.
func (m *Manager) As(who Asker) Reader { return Reader{m, who} }

// TheOperator asks for the operator's own screens and for KARMAX's upkeep,
// whose answers go to nobody else.
var TheOperator = Asker{Operator: true}

// Unconverted names code that still reads memory without saying who asks.
// Scopes cannot be on while it names any: see allowedScopes. The scan test
// keeps it true.
var Unconverted []string

// allowedScopes is s, or shadow while some reader is not converted.
func allowedScopes(s Scoping, log *zap.Logger) Scoping {
	if s == ScopesOn && len(Unconverted) > 0 {
		log.Error("memory: scopes stay in shadow: some code still reads memory without saying who asks", zap.Strings("readers", Unconverted))
		return ScopesShadow
	}
	return s
}

// ErrOperatorsOnly is a read whose answer cannot be cut to what others may see.
var ErrOperatorsOnly = errors.New("memory: this can only be read for the operator")

// closed reports a read that is refused: the rule holds and this is not the
// operator.
func (r Reader) closed() bool {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	return (r.m.scopes == ScopesOn || r.who.Strict) && !r.who.Operator
}

// Closed reports that this asker may not read what cannot be cut to what they
// may see.
func (r Reader) Closed() bool { return r.closed() }

// mixed reports a read that would show how-tos the asker may not see among
// what cannot be told apart.
func (r Reader) mixed() bool { return r.closed() || r.m.howtosClosed(r.who) }

// Search answers a question. While memory is degraded a line that says so
// comes first.
func (r Reader) Search(ctx context.Context, q Query) ([]SearchResult, error) {
	got, err := r.m.Recall(ctx, q, r.who)
	if err == nil && !got.DegradedSince.IsZero() {
		got.Results = append([]SearchResult{noticeResult(got.DegradedSince)}, got.Results...)
	}
	return got.Results, err
}

// Ask has the store's own agent answer. What it rests its words on cannot be
// told apart, so with scopes on, or how-tos, it is the operator's only.
func (r Reader) Ask(ctx context.Context, question string, topK int) (Answered, error) {
	if r.mixed() {
		return Answered{}, ErrNoAgent
	}
	return r.m.answer(ctx, question, topK)
}

// Recent, Survey and Older list memories: the newest last, the cheap listing
// of paths and summaries, and those not updated since a time.
func (r Reader) Recent(ctx context.Context, n int) ([]MemoryEntry, error) {
	return r.listed(ctx, "recent", func() ([]MemoryEntry, error) { return r.m.recent(n) })
}

func (r Reader) Survey(ctx context.Context, limit int) ([]MemoryEntry, error) {
	return r.listed(ctx, "survey", func() ([]MemoryEntry, error) { return r.m.survey(ctx, limit) })
}

func (r Reader) Older(ctx context.Context, cutoff time.Time, limit int) ([]MemoryEntry, error) {
	return r.listed(ctx, "older", func() ([]MemoryEntry, error) { return r.m.older(ctx, cutoff, limit) })
}

// Load is one memory in full, nil for none.
func (r Reader) Load(ctx context.Context, handle string) (*MemoryEntry, error) {
	got, err := r.listed(ctx, "load", func() ([]MemoryEntry, error) {
		if r.m.facing(handle) != nil {
			return []MemoryEntry{{ID: handle}}, nil // listed says what is there
		}
		e, err := r.m.load(ctx, handle)
		if err != nil || e == nil {
			return nil, err
		}
		return []MemoryEntry{*e}, nil
	})
	if err != nil || len(got) == 0 {
		return nil, err
	}
	return &got[0], nil
}

// listed applies the rule to a list.
func (r Reader) listed(ctx context.Context, what string, list func() ([]MemoryEntry, error)) ([]MemoryEntry, error) {
	r.m.mu.Lock()
	scopes, f := r.m.scopes, r.m.facts
	r.m.mu.Unlock()
	if r.who.Strict {
		scopes = ScopesOn
	}
	all, err := list()
	if err == nil && scopes != ScopesOn && r.m.howtosClosed(r.who) {
		var out []MemoryEntry
		for _, e := range all {
			may, _ := r.m.withoutOthersHowtos(ctx, []SearchResult{{Entry: e}}, r.who)
			for _, a := range may {
				out = append(out, a.Entry)
			}
		}
		all = out
	}
	if err != nil {
		return all, err
	}
	if !f.on() {
		return r.within(ctx, what, scopes, all)
	}
	// Facts have their own rule, and keep their places in the list.
	plain, err := r.within(ctx, what, scopes, slices.DeleteFunc(slices.Clone(all), func(e MemoryEntry) bool { return IsFactPath(e.ID) }))
	if err != nil {
		return nil, err
	}
	left := map[string][]MemoryEntry{}
	for _, e := range plain {
		left[e.ID] = append(left[e.ID], e)
	}
	kept := all[:0:0]
	for _, e := range all {
		if IsFactPath(e.ID) {
			kept = append(kept, e)
		} else if l := left[e.ID]; len(l) > 0 {
			kept, left[e.ID] = append(kept, l[0]), l[1:]
		}
	}
	return f.listed(r.m, r.who, kept)
}

// within are the plain memories of a list that the asker may read.
func (r Reader) within(ctx context.Context, what string, scopes Scoping, all []MemoryEntry) ([]MemoryEntry, error) {
	if scopes == ScopesOff || r.who.Operator {
		return all, nil
	}
	found := make([]SearchResult, len(all))
	for i, e := range all {
		found[i].Entry = e
	}
	allowed, withheld, err := r.m.allowed(ctx, found, r.who)
	if scopes == ScopesShadow {
		if err != nil {
			r.m.log.Warn("memory: scopes: could not judge a list", zap.Error(err))
		} else if len(withheld) > 0 {
			r.m.log.Info("memory: scopes: would withhold", zap.String("list", what), zap.Strings("ids", withheld), zap.Int("of", len(all)))
		}
		return all, nil
	}
	if err != nil {
		return nil, err
	}
	out := make([]MemoryEntry, len(allowed))
	for i, a := range allowed {
		out[i] = a.Entry
	}
	return out, nil
}

// Graph is the relationship structure between memories; see Manager.Graph.
func (r Reader) Graph(ctx context.Context, limit int) (*Graph, error) {
	if r.mixed() {
		return nil, ErrOperatorsOnly
	}
	return r.m.graph(ctx, limit)
}

// History is what the facts of a memory used to say, newest first.
func (r Reader) History(handle string) ([]Past, error) {
	if r.closed() || IsHowtoPath(handle) && r.mixed() {
		return nil, ErrOperatorsOnly
	}
	return r.m.history(handle)
}

// The local rows and their index. With a remote store they are what it left
// behind when it took over.

// Rows are the newest local rows, newest first.
func (r Reader) Rows(limit int) ([]store.StoredMemoryEntry, error) {
	if r.closed() {
		return nil, nil
	}
	return r.m.db.ListMemoryEntries(r.m.namespace, limit)
}

// FindRows are the local rows that hold a text.
func (r Reader) FindRows(text string, limit int) ([]store.StoredMemoryEntry, error) {
	if r.closed() {
		return nil, nil
	}
	return r.m.db.SearchMemoryEntries(r.m.namespace, text, limit)
}

// Nodes are the index's nodes that match a query.
func (r Reader) Nodes(query string, limit int) ([]store.PageIndexNode, error) {
	if r.closed() {
		return nil, nil
	}
	return r.m.db.SearchPageIndexNodes(r.m.namespace, query, limit)
}

// NodesUnder are a node's children, and Node is one node.
func (r Reader) NodesUnder(id string) ([]store.PageIndexNode, error) {
	if r.closed() {
		return nil, nil
	}
	return r.m.db.PageIndexChildren(r.m.namespace, id)
}

func (r Reader) Node(id string) (store.PageIndexNode, bool, error) {
	if r.closed() {
		return store.PageIndexNode{}, false, nil
	}
	return r.m.db.GetPageIndexNode(r.m.namespace, id)
}

// Tree is the index as JSON, empty for none.
func (r Reader) Tree() (string, error) {
	if r.closed() {
		return "", nil
	}
	tree, _, err := r.m.db.LoadPageIndexTree(r.m.namespace)
	return tree, err
}

// Shown reports that the fact at a handle can be read now, as an exact read
// of that handle and not a search, with what is queued for the store counted
// as read: a queued fact is kept, and is recalled. A handle that names nothing,
// or only what is queued to go, is not shown, and neither is what the store
// refused or one that could not be read.
func (m *Manager) Shown(ctx context.Context, handle string) bool {
	if handle == "" {
		return false
	}
	if f := m.facing(handle); f != nil {
		f.mu.Lock()
		defer f.mu.Unlock()
		sp, err := f.space(m.namespace)
		return err == nil && sp.at(handle) != nil
	}
	if isNote(handle) {
		n := m.noteStore()
		if n == nil {
			return false
		}
		m.mu.Lock()
		notes, err := m.liveNotes(ctx)
		m.mu.Unlock()
		for _, n := range notes {
			if n.ID == handle {
				return err == nil
			}
		}
		return false
	}
	e, err := m.load(ctx, handle)
	if err != nil || e == nil || e.Content == "" {
		return false
	}
	refused, err := m.refusedAt(handle)
	if err != nil {
		return false
	}
	return slices.ContainsFunc(textsOf(e.Content), func(t string) bool { return !refused[factHash(t)] })
}

// refusedAt are the facts at a handle that the store would not take, by hash.
func (m *Manager) refusedAt(handle string) (map[string]bool, error) {
	m.mu.Lock()
	out := m.remote.outboxed()
	m.mu.Unlock()
	if out == nil {
		return nil, nil
	}
	path, _, _ := strings.Cut(handle, "#")
	if r, ok, err := out.byID(handle); err != nil {
		return nil, err
	} else if ok {
		path = r.Path
	}
	rows, err := out.unsaved(m.namespace)
	refused := map[string]bool{}
	for _, r := range forPath(rows, path) {
		if r.Status == store.OutboxQuarantined {
			for h := range hashesOf(r.added()) {
				refused[h] = true
			}
		}
	}
	return refused, err
}

// The Manager's own reads, as for nobody known.

func (m *Manager) Search(query string, topK int) ([]SearchResult, error) {
	return m.SearchWith(query, topK, SearchOpts{})
}

func (m *Manager) SearchWith(query string, topK int, opts SearchOpts) ([]SearchResult, error) {
	return m.As(Asker{}).Search(context.Background(), Query{Text: query, TopK: topK, Exact: true, SearchOpts: opts})
}

func (m *Manager) SearchSemantic(query string, topK int) ([]SearchResult, error) {
	return m.SearchSemanticWith(query, topK, SearchOpts{})
}

func (m *Manager) SearchSemanticWith(query string, topK int, opts SearchOpts) ([]SearchResult, error) {
	return m.As(Asker{}).Search(context.Background(), Query{Text: query, TopK: topK, SearchOpts: opts})
}

func (m *Manager) Answer(ctx context.Context, query string, topK int) (Answered, error) {
	return m.As(Asker{}).Ask(ctx, query, topK)
}

func (m *Manager) Recent(n int) ([]MemoryEntry, error) {
	return m.As(Asker{}).Recent(context.Background(), n)
}

func (m *Manager) Survey(ctx context.Context, limit int) ([]MemoryEntry, error) {
	return m.As(Asker{}).Survey(ctx, limit)
}

func (m *Manager) Older(ctx context.Context, cutoff time.Time, limit int) ([]MemoryEntry, error) {
	return m.As(Asker{}).Older(ctx, cutoff, limit)
}

func (m *Manager) Load(ctx context.Context, handle string) (*MemoryEntry, error) {
	return m.As(Asker{}).Load(ctx, handle)
}

func (m *Manager) Graph(ctx context.Context, limit int) (*Graph, error) {
	return m.As(Asker{}).Graph(ctx, limit)
}

func (m *Manager) History(handle string) ([]Past, error) { return m.As(Asker{}).History(handle) }
