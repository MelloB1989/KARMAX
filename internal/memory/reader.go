package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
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
	if err == nil {
		got.Results = r.m.withLive(ctx, r.who, got.Results)
	}
	return got.Results, err
}

// Ask has the store's own agent answer. What it rests its words on cannot be
// told apart, so with scopes on, or how-tos, it is the operator's only.
func (r Reader) Ask(ctx context.Context, question string, topK int) (Answered, error) {
	if r.mixed() || r.m.rulesClosed(r.who) {
		return Answered{}, ErrNoAgent
	}
	got, err := r.m.answer(ctx, question, topK)
	if err != nil {
		return got, err
	}
	if len(withoutRules(got.Sources, r.who)) < len(got.Sources) {
		return Answered{}, ErrNoAgent
	}
	if old, err := r.m.restsOnOld(got, r.who); err != nil {
		return Answered{}, err
	} else if old { // the caller searches itself, which tells what is outdated
		return Answered{}, fmt.Errorf("%w that knows what is outdated", ErrNoAgent)
	}
	r.m.mu.Lock()
	counts := r.m.scopes == ScopesCount
	r.m.mu.Unlock()
	if counts { // with scopes on they would be told none of it, and the caller searches
		r.m.countFound(ctx, r.who, got.Sources)
	}
	r.m.shown(ctx, entriesOf(got.Sources))
	got.Sources = r.m.withLive(ctx, r.who, got.Sources)
	return got, nil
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

// Sees reports a memory this reader may name by its handle to change it: one
// it can Load, or a live note of its audience, whatever the scopes, as a note
// says who it is for. err is a memory that could not be read.
func (r Reader) Sees(ctx context.Context, handle string) (bool, error) {
	ctx = InTurn(ctx, nil) // nobody is shown it
	if isNote(handle) {
		if r.m.noteStore() == nil {
			return false, nil
		}
		notes, err := r.m.liveNotes(ctx)
		i := slices.IndexFunc(notes, func(n work.Note) bool { return n.ID == handle })
		if i < 0 {
			return false, err
		}
		return r.who.Operator || r.who.may(noteEntry(notes[i]).Source), nil
	}
	e, err := r.Load(ctx, handle)
	if err == nil && e == nil { // hidden by a removal that waits: there still
		e, err = r.Load(context.WithValue(ctx, afterKey{}, "unhidden"), handle)
	}
	return err == nil && e != nil, err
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
	return &r.m.withLive(ctx, r.who, []SearchResult{{Entry: got[0]}})[0].Entry, nil
}

// listed applies the rule to a list.
func (r Reader) listed(ctx context.Context, what string, list func() ([]MemoryEntry, error)) ([]MemoryEntry, error) {
	got, err := r.listedFor(ctx, what, list)
	r.m.shown(ctx, got)
	return got, err
}

func (r Reader) listedFor(ctx context.Context, what string, list func() ([]MemoryEntry, error)) ([]MemoryEntry, error) {
	r.m.mu.Lock()
	scopes, f := r.m.scopes, r.m.facts
	r.m.mu.Unlock()
	if r.who.Strict {
		scopes = ScopesOn
	}
	all, err := list()
	if !r.who.Operator {
		all = slices.DeleteFunc(slices.Clone(all), isRule)
	}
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
	kept, err = f.listed(r.m, r.who, kept)
	return r.m.markEntries(kept, r.who), err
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
	if scopes == ScopesCount {
		r.m.countFound(ctx, r.who, found)
		return all, nil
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
	g, err := r.m.graph(ctx, limit)
	if err != nil || g == nil {
		return g, err
	}
	if !r.who.Operator {
		if err := r.graphWithin(ctx, g); err != nil {
			return nil, err
		}
	}
	cutGraph(g, limit)
	var ids, texts []string
	for _, n := range g.Nodes {
		ids, texts = append(ids, n.ID, n.ID), append(texts, n.Title, n.Content)
	}
	for i, t := range r.m.markTexts(ids, texts, r.who) {
		if i%2 == 0 {
			g.Nodes[i/2].Title = t
		} else {
			g.Nodes[i/2].Content = t
		}
	}
	return g, nil
}

// graphWithin keeps of the graph what the list would show this asker: no
// rules, only the plain memories the scopes let them read, and no document of
// facts while the facts have their own rule, which judges a fact and not the
// document that holds it.
func (r Reader) graphWithin(ctx context.Context, g *Graph) error {
	r.m.mu.Lock()
	scopes, f := r.m.scopes, r.m.facts
	r.m.mu.Unlock()
	if r.who.Strict {
		scopes = ScopesOn
	}
	var plain []MemoryEntry
	for _, n := range g.Nodes {
		if !isRulesPath(n.ID) && !(f.on() && IsFactPath(n.ID)) {
			plain = append(plain, MemoryEntry{ID: n.ID, Content: n.Content, Category: n.Category, Tags: n.Tags})
		}
	}
	kept, err := r.within(ctx, "graph", scopes, plain)
	if err != nil {
		return err
	}
	may := map[string]bool{}
	for _, e := range kept {
		may[e.ID] = true
	}
	g.Nodes = slices.DeleteFunc(g.Nodes, func(n GraphNode) bool { return !may[n.ID] })
	g.Links = slices.DeleteFunc(g.Links, func(l GraphLink) bool { return !may[l.FromID] || !may[l.ToID] })
	return nil
}

// cutGraph keeps the limit's worth of nodes: the most tied first, then the
// newest told, then by path, so the same memory gives the same picture. Total
// is what there was, LeftOut what the limit left out, and a link to a node left
// out goes with it.
func cutGraph(g *Graph, limit int) {
	g.Total = len(g.Nodes)
	if limit <= 0 || len(g.Nodes) <= limit {
		return
	}
	ties := map[string]int{}
	for _, l := range g.Links {
		ties[l.FromID]++
		ties[l.ToID]++
	}
	slices.SortStableFunc(g.Nodes, func(a, b GraphNode) int {
		return cmp.Or(cmp.Compare(ties[b.ID], ties[a.ID]), strings.Compare(b.At, a.At), strings.Compare(a.ID, b.ID))
	})
	g.LeftOut = len(g.Nodes) - limit
	g.Nodes, g.Truncated = slices.Clip(g.Nodes[:limit]), true
	kept := map[string]bool{}
	for _, n := range g.Nodes {
		kept[n.ID] = true
	}
	g.Links = slices.DeleteFunc(g.Links, func(l GraphLink) bool { return !kept[l.FromID] || !kept[l.ToID] })
}

// History is what the facts of a memory used to say, newest first.
func (r Reader) History(handle string) ([]Past, error) {
	if r.closed() || IsHowtoPath(handle) && r.mixed() {
		return nil, ErrOperatorsOnly
	}
	if !r.who.Operator {
		path := r.m.moved(handle)
		if row, queued, err := r.m.queuedRow(handle); err != nil {
			return nil, err
		} else if queued {
			path = row.Path
		}
		if isRulesPath(path) {
			return nil, ErrOperatorsOnly
		}
	}
	return r.m.history(handle)
}

// The local rows and their index. With a remote store they are what it left
// behind when it took over.

// Rows are the newest local rows, newest first.
func (r Reader) Rows(ctx context.Context, limit int) ([]store.StoredMemoryEntry, error) {
	if r.closed() {
		return nil, nil
	}
	found, err := r.m.db.ListMemoryEntries(r.m.namespace, limit)
	return r.rows(ctx, found, err)
}

// FindRows are the local rows that hold a text.
func (r Reader) FindRows(ctx context.Context, text string, limit int) ([]store.StoredMemoryEntry, error) {
	if r.closed() {
		return nil, nil
	}
	found, err := r.m.db.SearchMemoryEntries(r.m.namespace, text, limit)
	return r.rows(ctx, found, err)
}

func (r Reader) rows(ctx context.Context, rows []store.StoredMemoryEntry, err error) ([]store.StoredMemoryEntry, error) {
	ids, texts, held := make([]string, len(rows)), make([]string, len(rows)), make([]MemoryEntry, len(rows))
	for i, e := range rows {
		ids[i], texts[i] = e.ID, e.Content
		held[i] = MemoryEntry{ID: e.ID, Content: e.Content}
	}
	r.m.shown(ctx, held)
	for i, t := range r.m.markTexts(ids, texts, r.who) {
		rows[i].Content = t
	}
	return rows, err
}

// AsStored are the memories word for word, without what the marks say of them.
// It is for upkeep that compares notes with one another, for which the newer
// words in an older note's line would make the two look alike. Nothing that
// tells somebody something may use it: the scan test names who does. How-tos
// are left out: two procedures of one subject are not one fact. A limit of 0 is
// all of them.
func (r Reader) AsStored(ctx context.Context, limit int) ([]store.StoredMemoryEntry, error) {
	if r.closed() {
		return nil, nil
	}
	if !r.m.HasRemote() {
		if limit <= 0 {
			limit = 1 << 30
		}
		return r.m.db.ListMemoryEntries(r.m.namespace, limit)
	}
	all, err := r.m.survey(ctx, limit)
	if err != nil {
		return nil, fmt.Errorf("survey memory: %w", err)
	}
	out := make([]store.StoredMemoryEntry, 0, len(all))
	for _, e := range all {
		if isHowto(e) || !r.who.Operator && isRule(e) {
			continue
		}
		out = append(out, store.StoredMemoryEntry{ID: e.ID, Content: e.Content, Category: e.Category, Importance: e.Importance, Pinned: e.Pinned})
	}
	return out, nil
}

// nodes are index nodes with what is outdated in them marked.
func (r Reader) nodes(ctx context.Context, nodes []store.PageIndexNode, err error) ([]store.PageIndexNode, error) {
	var ids, texts []string
	var held []MemoryEntry
	for _, n := range nodes { // SearchText is all three in a row, see flattenTree
		whole := strings.TrimPrefix(n.SearchText, n.Title+" "+n.Summary+" ")
		ids, texts = append(ids, n.NodeID, n.NodeID, n.NodeID), append(texts, n.Title, n.Summary, whole)
		if n.NodeID != "root" && !strings.HasPrefix(n.NodeID, "cat:") { // those say nothing of a memory
			held = append(held, MemoryEntry{ID: n.NodeID, Content: whole})
		}
	}
	r.m.shown(ctx, held)
	shown := r.m.markTexts(ids, texts, r.who)
	for i := range nodes {
		if t := shown[3*i : 3*i+3]; !slices.Equal(t, texts[3*i:3*i+3]) {
			nodes[i].Title, nodes[i].Summary, nodes[i].SearchText = t[0], t[1], strings.Join(t, " ")
		}
	}
	return nodes, err
}

// Nodes are the index's nodes that match a query.
func (r Reader) Nodes(ctx context.Context, query string, limit int) ([]store.PageIndexNode, error) {
	if r.closed() {
		return nil, nil
	}
	found, err := r.m.db.SearchPageIndexNodes(r.m.namespace, query, limit)
	return r.nodes(ctx, found, err)
}

// NodesUnder are a node's children, and Node is one node.
func (r Reader) NodesUnder(ctx context.Context, id string) ([]store.PageIndexNode, error) {
	if r.closed() {
		return nil, nil
	}
	found, err := r.m.db.PageIndexChildren(r.m.namespace, id)
	return r.nodes(ctx, found, err)
}

func (r Reader) Node(ctx context.Context, id string) (store.PageIndexNode, bool, error) {
	if r.closed() {
		return store.PageIndexNode{}, false, nil
	}
	n, ok, err := r.m.db.GetPageIndexNode(r.m.namespace, id)
	if err != nil || !ok {
		return n, ok, err
	}
	got, err := r.nodes(ctx, []store.PageIndexNode{n}, nil)
	return got[0], ok, err
}

// Tree is the index as JSON, empty for none.
func (r Reader) Tree() (string, error) {
	if r.closed() {
		return "", nil
	}
	tree, _, err := r.m.db.LoadPageIndexTree(r.m.namespace)
	if err != nil || tree == "" || r.m.Facts() != FactsMark {
		return tree, err
	}
	var root TreeNode
	if err := json.Unmarshal([]byte(tree), &root); err != nil {
		return "", err
	}
	var ids, texts []string
	var fields []*string
	var walk func(n *TreeNode)
	walk = func(n *TreeNode) {
		for _, f := range []*string{&n.Title, &n.Summary, &n.Content} {
			ids, texts, fields = append(ids, n.NodeID), append(texts, *f), append(fields, f)
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(&root)
	for i, t := range r.m.markTexts(ids, texts, r.who) {
		*fields[i] = t
	}
	b, err := json.Marshal(root)
	return string(b), err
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
