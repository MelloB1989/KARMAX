package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// defaultMaxEntries caps how many memories a namespace keeps before the
// forgetting curve prunes the least-valuable non-pinned ones.
const defaultMaxEntries = 5000

type Manager struct {
	agentID    string
	namespace  string
	baseDir    string
	db         *store.Store
	tree       *TreeNode
	log        *zap.Logger
	dirty      bool
	maxEntries int
	mu         sync.Mutex
	stopCh     chan struct{}

	// remote is GitLoom when one is configured, and then it is THE store rather
	// than a layer over one. Nil means SQLite holds the memory — the
	// self-hosted default for an install with no GitLoom at all.
	remote *gitloomBackend
	// find, when KARMAX_MEMORY_FIND is on, is the index reading adds notes
	// from. See find.go.
	find *finder
	// factShadow, when KARMAX_MEMORY_FACTCHECK is shadow, asks GitLoom's fact
	// check beside every compared save and counts its verdicts. factcheck.go.
	factShadow *factShadow
	// subjects resolves the subject of a fact record. factrecord.go.
	subjects SubjectRegister

	// notes, when set, holds facts that expire. See notes.go.
	notes Notes
	// reconcile, when set, decides what a new fact means for the ones already
	// held. See reconcile.go; deciding serialises it.
	reconcile    Reconciler
	reconcileCfg ReconcileConfig
	deciding     sync.Mutex // see deciding.go; it guards the two below
	wroteN       int
	lately       []wrote
	rejudged     atomic.Int64 // how often a fact was judged again: see judged
	noted        int64        // the NoteChanges of this manager; deciding is held
	others       int64        // and those of others, when it last looked
	scopes       Scoping
	told         Scoping // ManagerFactory.Scopes: what was set, whatever facts make of scopes
	// facts, when on, keeps what people said and what is so. See facts.go.
	facts *facts
	// people, when on, files a note about a person in their folder. See
	// peopledirs.go.
	people *peopleDirs
	// factory made this manager, nil for one that stands alone. See follow.go.
	factory *ManagerFactory
	// howtos, when set, tells whether two how-tos are one procedure.
	howtos HowtoJudge

	// replaced are the memories that just changed what they say. See nowSays.
	replaced map[string]replacement

	// swept is when the records of sources were last compared with what is held.
	swept time.Time

	// answers are what the store last said to each question. See degraded.go.
	answers answers
}

// UseGitLoom makes GitLoom this namespace's memory.
//
// Not a cache in front of SQLite, and not a mirror of it: the store. SQLite
// stops holding memories entirely. Keeping both meant two stores that could
// disagree, and a disagreement between them is silent — a memory forgotten in
// one and recalled from the other looks exactly like a memory that was never
// forgotten.
func (m *Manager) UseGitLoom(cfg GitLoomConfig) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cfg.Namespace == "" {
		cfg.Namespace = m.namespace
	}
	m.remote = newGitLoomBackend(cfg, m.log)
	m.remote.local = m.namespace
	if FactCheckFromEnv() != FactCheckOff { // on runs as fields until the check decides (FactCheckOn)
		m.factShadow = newFactShadow(cfg, m.log)
	}
	if FindFromEnv() {
		m.startFind()
	}
	m.log.Info("memory: GitLoom is the store for this namespace",
		zap.String("namespace", cfg.Namespace))
}

// RemoteStatus reports whether GitLoom is configured and reachable.
func (m *Manager) RemoteStatus() (configured, healthy bool, lastErr string) {
	m.mu.Lock()
	r := m.remote
	m.mu.Unlock()
	if r == nil {
		return false, false, ""
	}
	healthy, lastErr = r.status()
	return true, healthy, lastErr
}

func NewManager(agentID, namespace, baseDir string, db *store.Store, log *zap.Logger) *Manager {
	dir := filepath.Join(baseDir, namespace)
	os.MkdirAll(dir, 0755)

	m := &Manager{
		agentID:    agentID,
		namespace:  namespace,
		baseDir:    dir,
		db:         db,
		log:        log,
		maxEntries: defaultMaxEntries,
		stopCh:     make(chan struct{}),
	}

	m.loadTree()
	go m.reindexWorker()

	return m
}

// SetMaxEntries overrides the capacity cap for the forgetting curve.
func (m *Manager) SetMaxEntries(n int) {
	if n > 0 {
		m.mu.Lock()
		m.maxEntries = n
		m.mu.Unlock()
	}
}

// Namespace returns the manager's namespace identifier.
func (m *Manager) Namespace() string {
	return m.namespace
}

// ProfilePath returns the path to the curated "about me" profile document.
// This is a single living Markdown file the agent rewrites over time, distinct
// from the append-only session log.
func (m *Manager) ProfilePath() string {
	return filepath.Join(m.baseDir, "ABOUT_ME.md")
}

// ReadProfile returns the current curated profile document, or an empty string
// if it has not been created yet.
func (m *Manager) ReadProfile() (string, error) {
	data, err := os.ReadFile(m.ProfilePath())
	if err != nil {
		if os.IsNotExist(err) {
			return "", nil
		}
		return "", err
	}
	return string(data), nil
}

// WriteProfile overwrites the curated profile document with content.
func (m *Manager) WriteProfile(content string) error {
	return os.WriteFile(m.ProfilePath(), []byte(content), 0644)
}

// Write stores one memory. See Save, which also says what became of it.
func (m *Manager) Write(entry MemoryEntry) error {
	_, err := m.Save(context.Background(), entry)
	return err
}

// SaveState is what became of a write.
type SaveState string

const (
	// SaveStored: the store took it.
	SaveStored SaveState = "stored"
	// SaveQueued: it is kept in the outbox until an exact read of the store
	// shows it, and recalled from there meanwhile.
	SaveQueued SaveState = "queued"
	// SaveSame: memory already held this fact.
	SaveSame SaveState = "same"
	// SaveReplaced: it took the place of the memory named by Of.
	SaveReplaced SaveState = "replaced"
	// SaveLogged: it is a loop's log line, kept in the session log only.
	SaveLogged SaveState = "logged"
	// SaveDropped: nothing in it is to be kept, a joke for one.
	SaveDropped SaveState = "dropped"
	// SaveOver: its end was past, so it was not stored. Of is the memory it
	// ended or corrected all the same, if any.
	SaveOver SaveState = "over"
)

// Saved is the outcome of a write.
type Saved struct {
	State SaveState
	// ID is the queued write's handle. Of is the memory that already said the
	// same, or that this one replaced, and Was what that one said.
	ID, Of, Was string
	// Why it was dropped.
	Why string
	// ExpiryLost: the entry was to end, and is stored for good.
	ExpiryLost bool
}

// Save stores one memory and says what became of it.
func (m *Manager) Save(ctx context.Context, entry MemoryEntry) (Saved, error) {
	saved, err := m.save(ctx, entry)
	if err == nil && saved.State != SaveSame && saved.State != SaveOver && entry.ExpiresAt != nil && !m.KeepsExpiry(entry) {
		saved.ExpiryLost = true
		m.log.Warn("memory: the store does not keep an expiry here; this fact is stored for good",
			zap.String("category", entry.Category), zap.Time("expiry", *entry.ExpiresAt))
	}
	return saved, err
}

// SaveAsSaid stores a memory in its own words, beside what is held, as a server
// that writes to the store by itself does: it is compared with nothing and not
// taken apart. Credentials are masked all the same.
func (m *Manager) SaveAsSaid(ctx context.Context, entry MemoryEntry) (Saved, error) {
	if err := m.prepare(ctx, &entry); err != nil {
		return Saved{}, err
	}
	saved, _, err := m.write(entry.Content, 0, false, func() (Saved, error) { return m.add(entry) })
	return saved, err
}

// prepare checks a memory that is to be stored and fills in what it leaves out.
func (m *Manager) prepare(ctx context.Context, entry *MemoryEntry) error {
	// The choke point for every write path, which is where this belongs:
	// poisoned memory is recalled later as trusted context, so a crafted message
	// that gets remembered is worth more to an attacker than one that is read.
	if err := m.checkText(entry); err != nil {
		return err
	}
	if !entry.Source.Known() {
		m.log.Warn("memory: a write does not say where it came from; it is the operator's only",
			zap.String("role", entry.Role), zap.String("category", entry.Category))
	}
	switch {
	case LowPriority(ctx):
		entry.Urgency = urgencyLow
	case OwnToken(ctx):
		entry.Urgency = urgencyNow // the operator's own, about a day long past too
	}
	if entry.ID == "" {
		entry.ID = uuid.New().String()
	}
	if entry.Namespace == "" {
		entry.Namespace = m.namespace
	}
	if entry.AgentID == "" {
		entry.AgentID = m.agentID
	}
	entry.CreatedAt = time.Now()
	m.peopleDirs().place(entry)
	return nil
}

func (m *Manager) save(ctx context.Context, entry MemoryEntry) (Saved, error) {
	if err := m.prepare(ctx, &entry); err != nil {
		return Saved{}, err
	}
	rules := m.rules()
	if rules.on() && rules.Mode != FactsMark && rules.off&RuleLoopLogs == 0 && IsLoopLog(entry) {
		return rules.logOnly(m, entry)
	} else if rules.on() && rules.Read != nil && rules.Mode != FactsMark {
		if saved, done, err := m.saveClaims(ctx, rules, entry); done {
			if err == nil && saved.State != SaveDropped {
				err = m.overNotes(ctx, entry)
			}
			return saved, err
		}
	}

	m.mu.Lock()
	compares := m.reconcile != nil || rules.on() || endsExactly()
	m.mu.Unlock()
	if compares && !IsLoopLog(entry) {
		if done := m.shadowStart(entry); done != nil {
			saved, err := m.saveJudged(ctx, rules, entry)
			done(saved, err)
			return saved, err
		}
		return m.saveJudged(ctx, rules, entry)
	}
	return m.add(entry)
}

// masked is a text without the credentials in it. What may be one and may as
// well be ordinary stays, and is only told of.
func (m *Manager) masked(text string) string {
	text = safety.Mask(withoutLive(m.asWritten(text)))
	if found := safety.Suspected(text); len(found) > 0 {
		m.log.Info("memory: a fact holds what may be a credential; it is kept as it is", zap.Strings("rules", found))
	}
	return text
}

// checkText refuses what must not be stored and masks the credentials in the rest.
func (m *Manager) checkText(e *MemoryEntry) error {
	if err := safety.CheckWrite(e.Content); err != nil {
		return err
	}
	text := m.masked(e.Content)
	if text == "" && e.Content != "" {
		return errOnlyLive
	}
	e.Content = text
	e.Tags = slices.Clone(e.Tags)
	for i := range e.Tags {
		e.Tags[i] = safety.Mask(e.Tags[i])
	}
	return nil
}

// add files a new fact beside what is held.
func (m *Manager) add(entry MemoryEntry) (Saved, error) { return m.addWith(entry, nil) }

// addWith files it together with what it makes of the notes held, in one
// transaction. Only a direct write to GitLoom has none to share: there the fact
// is noted as on its way, and what it says of others holds once it arrived. A
// crash in between is made good by arrivals. With marks on, a fact that was not
// judged is noted too, to be compared later.
func (m *Manager) addWith(entry MemoryEntry, with *store.NoteChange) (saved Saved, err error) {
	if rules := m.rules(); with == nil && rules.on() && rules.Mode == FactsMark && !IsLoopLog(entry) {
		with = m.unjudged(rules, entry)
	}
	if with != nil {
		defer func() {
			if err == nil {
				m.noted++
				m.followMarks(with)
			}
		}()
	}
	m.mu.Lock()
	defer m.mu.Unlock()

	out := m.remote.queueing()
	if with != nil && m.remote != nil {
		out = m.remote.out
	}
	if err := m.appendToMarkdown(entry); err != nil {
		if out == nil {
			return Saved{}, fmt.Errorf("write markdown: %w", err)
		}
		// A copy nothing reads is no reason to lose the memory.
		m.log.Warn("memory: could not add to the session log", zap.Error(err))
	}

	// GitLoom is the store, so the write goes there and its failure is the
	// call's failure. It used to be queued behind a local copy, because the
	// caller is on the path of a message someone is waiting on and a slow
	// network must not become a slow reply — but GitLoom runs locally now, and
	// a caller told "remembered" when nothing was is worse than a slow one.
	//
	// With the outbox on it is queued again, but never called saved before the
	// store shows it. If it cannot be queued (a full disk), it goes direct.
	if m.remote != nil {
		path := PathFor(entry, nil)
		if out != nil {
			kind := rowFact
			if IsLoopLog(entry) {
				kind = rowLog
			} else if n := m.remote.openLogPart(path); n > 1 {
				kind, path = rowPart, logPart(path, n)
				m.filedIn(with, entry, path)
			}
			id, err := out.queueWith(m.namespace, m.agentID, kind, path, entry, nil, nil, with)
			if err == nil {
				return Saved{State: SaveQueued, ID: id}, nil
			}
			if errors.Is(err, store.ErrMarksMoved) {
				return Saved{}, err
			}
			m.log.Warn("memory: could not queue a write; sending it now", zap.Error(err))
		}
		var sent []string
		waiting := int64(0)
		if with != nil {
			path = PathFor(entry, nil) // it goes to the document itself
			m.filedIn(with, entry, path)
			sent, waiting = onItsWay(with, docKey(m.namespace, path), entry)
			if err := m.db.SaveNoteChange(*with); errors.Is(err, store.ErrMarksMoved) {
				return Saved{}, err
			} else if err != nil {
				m.log.Warn("memory: could not note what a fact makes of those held", zap.Error(err))
				sent = nil
			}
		}
		if err := m.remote.write(context.Background(), entry, path, nil); err != nil {
			return Saved{}, err // it may have arrived all the same: see arrivals
		}
		m.recordSource(path, entry.Content, entry.Source)
		if err := m.db.ArrivedSaid(sent, waiting); err != nil {
			m.log.Warn("memory: could not note that a fact arrived; it is looked for later", zap.Error(err))
		}
		return Saved{State: SaveStored}, nil
	}

	tags := entry.Tags
	if more := packTags(entry); len(more) > 0 {
		tags = unionTags(tags, more)
	}
	tagsJSON, _ := json.Marshal(tags)
	var src []store.MemorySourceRow
	if with != nil {
		src = sourceRows(m.namespace, entry.ID, entry.Content, entry.Source, time.Now())
	}
	if err := m.db.AddMemoryEntry(store.StoredMemoryEntry{
		ID:         entry.ID,
		AgentID:    entry.AgentID,
		Namespace:  entry.Namespace,
		Role:       entry.Role,
		Content:    entry.Content,
		Tags:       string(tagsJSON),
		Category:   entry.Category,
		Importance: entry.Importance,
		Pinned:     entry.Pinned,
		ExpiresAt:  entry.ExpiresAt,
	}, src, with); err != nil {
		return Saved{}, fmt.Errorf("insert memory entry: %w", err)
	}
	if with == nil && !IsLoopLog(entry) {
		m.recordSource(entry.ID, entry.Content, entry.Source)
	}
	m.dirty = true
	return Saved{State: SaveStored}, nil
}

// phrase searches for a text, narrowed by time and tags. A store that cannot
// filter has its results trimmed to the time range afterwards.
func (m *Manager) phrase(query string, topK int, opts SearchOpts) ([]SearchResult, error) {
	res, err := m.search(query, topK, opts)
	if err != nil || m.HasRemote() {
		return res, err
	}
	return opts.within(res), nil
}

// answer asks the store's own agent a question one search cannot answer. It
// costs a model call per step and takes seconds, so callers offer it as a
// choice. ErrNoAgent is a store without one.
func (m *Manager) answer(ctx context.Context, query string, topK int) (Answered, error) {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if remote == nil {
		return Answered{}, ErrNoAgent
	}
	if topK <= 0 {
		topK = 8
	}
	// Not under the lock: an answer takes many seconds, and memory is read and written meanwhile.
	return remote.answer(ctx, safety.Mask(query), topK)
}

func (m *Manager) search(query string, topK int, opts SearchOpts) ([]SearchResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if topK <= 0 {
		topK = 5
	}

	// GitLoom owns retrieval when it owns the store: BM25 over the body, an
	// embedded arm over the cues, and a relationship graph. There is no local
	// arm to combine it with any more, and no fallback to a store that no
	// longer holds anything.
	query = safety.Mask(query)
	if m.remote != nil {
		return m.searchRemote(context.Background(), query, topK, opts)
	}

	entries, err := m.db.SearchMemoryEntries(m.namespace, query, topK)
	if err != nil {
		return nil, err
	}

	results := m.withNotes(context.Background(), query, 0, nil, opts)
	for _, e := range entries {
		var tags []string
		json.Unmarshal([]byte(e.Tags), &tags)

		excerpt := e.Content
		if len(excerpt) > 200 {
			excerpt = excerpt[:200] + "..."
		}

		results = append(results, SearchResult{
			Entry: MemoryEntry{
				ID:        e.ID,
				AgentID:   e.AgentID,
				Namespace: e.Namespace,
				Role:      e.Role,
				Content:   e.Content,
				Tags:      tags,
				CreatedAt: e.CreatedAt,
			},
			Excerpt: excerpt,
			Score:   1.0,
		})
	}

	// Also search the tree if available
	if m.tree != nil {
		treeResults := searchTree(m.tree, query, topK)
		for _, tr := range treeResults {
			results = append(results, SearchResult{
				Entry: MemoryEntry{
					Namespace: m.namespace,
					Role:      "memory",
					Content:   tr.Content,
				},
				Excerpt: tr.Summary,
				Score:   0.8,
			})
		}
	}

	settleTies(results)
	return results, nil
}

// Forget removes a memory from the store that holds it.
//
// The handle is a GitLoom path when GitLoom is the store, and a local row id
// otherwise, because retrieval returns whichever the store deals in. ErrReplaced
// when a newer fact has just taken the place of the one that was there.
func (m *Manager) Forget(handle string) error {
	if err := m.mayForget(context.Background(), handle); err != nil {
		return err
	}
	return m.forget(context.Background(), handle)
}

func (m *Manager) forget(ctx context.Context, handle string) error {
	place := m.placeOf(ctx, handle)
	err := m.forgetFrom(ctx, handle)
	if err == nil && !isNote(handle) {
		m.factsLeft(place)
	}
	return err
}

// forgetFrom removes a memory from whatever holds it.
func (m *Manager) forgetFrom(ctx context.Context, handle string) error {
	defer m.answers.drop()
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()

	if isNote(handle) {
		return m.forgetNote(ctx, handle)
	}
	if f := m.facing(handle); f != nil {
		return m.forgetFacts(ctx, f, handle)
	}
	if out := remote.outboxed(); out != nil {
		if done, err := m.forgetQueued(ctx, remote, out, handle); done {
			return err
		}
	}
	if err := m.keepFor(ctx, handle); err != nil {
		return err
	}
	if remote != nil {
		if path, was, moved, err := m.oldTarget(ctx, remote, handle); err != nil {
			return err
		} else if moved {
			return remote.removeAt(ctx, path, was)
		}
		// A section path ("file.md#slug") addresses ONE fact inside a subject
		// document, and it is the form the store hands back for most entries.
		// Requiring a ".md" suffix rejected every one of them, so the merge pass
		// could write a consolidated fact and then fail to remove a single
		// duplicate it replaced — it ADDED a memory on every run and removed
		// none, which is the opposite of consolidating.
		if _, _, ok := splitSectionPath(handle); ok {
			return remote.forget(ctx, handle)
		}
		if !strings.HasSuffix(handle, ".md") {
			return fmt.Errorf("memory: %q is not a GitLoom path; recall returns paths ending in .md", handle)
		}
		return remote.forget(ctx, handle)
	}
	return m.db.DeleteMemoryEntry(handle)
}

func (m *Manager) recent(n int) ([]MemoryEntry, error) {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if remote != nil {
		got, err := remote.recent(context.Background(), n)
		if out := remote.outboxed(); err == nil && out != nil {
			got = append(got, out.queued(remote.local)...)
			if n > 0 && len(got) > n {
				got = got[len(got)-n:]
			}
		}
		return got, err
	}

	entries, err := m.db.ListMemoryEntries(m.namespace, n)
	if err != nil {
		return nil, err
	}

	result := make([]MemoryEntry, 0, len(entries))
	for _, e := range entries {
		var tags []string
		json.Unmarshal([]byte(e.Tags), &tags)

		result = append(result, MemoryEntry{
			ID:        e.ID,
			AgentID:   e.AgentID,
			Namespace: e.Namespace,
			Role:      e.Role,
			Content:   e.Content,
			Tags:      tags,
			CreatedAt: e.CreatedAt,
		})
	}

	// Reverse to chronological order (DB returns DESC)
	for i, j := 0, len(result)-1; i < j; i, j = i+1, j-1 {
		result[i], result[j] = result[j], result[i]
	}

	return result, nil
}

func (m *Manager) Export(path string) error {
	entries, err := m.db.ListMemoryEntries(m.namespace, 10000)
	if err != nil {
		return err
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("# Memory Export: %s\n\n", m.namespace))

	for _, e := range entries {
		sb.WriteString(fmt.Sprintf("## [%s] %s — %s\n\n%s\n\n---\n\n",
			e.CreatedAt.Format(time.RFC3339), e.Role, e.AgentID, e.Content))
	}

	return os.WriteFile(path, []byte(sb.String()), 0644)
}

// CountEntries returns the total number of memory entries in this namespace.
func (m *Manager) CountEntries() (int, error) {
	m.mu.Lock()
	remote := m.remote
	m.mu.Unlock()
	if remote != nil {
		return remote.count(context.Background())
	}
	return m.db.CountMemoryEntries(m.namespace)
}

// TreeNodeCount returns the number of nodes in the in-memory tree index.
func (m *Manager) TreeNodeCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tree == nil {
		return 0
	}
	return countTreeNodes(m.tree)
}

func countTreeNodes(node *TreeNode) int {
	count := 1
	for _, child := range node.Children {
		count += countTreeNodes(child)
	}
	return count
}

func (m *Manager) Stop() {
	close(m.stopCh)
}

func (m *Manager) appendToMarkdown(entry MemoryEntry) error {
	mdPath := filepath.Join(m.baseDir, "session.md")

	f, err := os.OpenFile(mdPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return err
	}
	defer f.Close()

	line := fmt.Sprintf("\n### [%s] %s\n\n%s\n\n---\n",
		entry.CreatedAt.Format(time.RFC3339), entry.Role, entry.Content)
	_, err = f.WriteString(line)
	return err
}

func (m *Manager) loadTree() {
	treeJSON, _, err := m.db.LoadPageIndexTree(m.namespace)
	if err != nil || treeJSON == "" {
		m.tree = &TreeNode{
			NodeID: "root",
			Title:  m.namespace,
		}
		return
	}

	var tree TreeNode
	if err := json.Unmarshal([]byte(treeJSON), &tree); err != nil {
		m.log.Warn("failed to load pageindex tree", zap.Error(err))
		m.tree = &TreeNode{NodeID: "root", Title: m.namespace}
		return
	}
	m.tree = &tree
}

func (m *Manager) reindexWorker() {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-m.stopCh:
			return
		case <-ticker.C:
			m.mu.Lock()
			if m.dirty {
				m.rebuildTree()
				m.dirty = false
			}
			m.mu.Unlock()
		}
	}
}

// Maintain performs one forgetting pass: prune expired memories, then enforce
// the capacity cap by forgetting the least-valuable non-pinned entries. Safe to
// call on demand. Returns the number of memories removed.
//
// A no-op when GitLoom is the store. The forgetting curve is a property of a
// bounded local table, and GitLoom is git-backed: nothing there is lost, so
// there is no capacity to enforce and no expiry to sweep.
func (m *Manager) Maintain() int {
	m.mu.Lock()
	remote := m.remote
	due := remote.clock().Sub(m.swept) >= sweepEvery
	if due {
		m.swept = remote.clock()
	}
	m.mu.Unlock()
	if due {
		if err := m.sweepSources(context.Background(), remote); err != nil {
			m.log.Warn("memory: could not drop the sources of documents that are gone", zap.Error(err))
		}
		if err := m.followAll(context.Background()); err != nil {
			m.log.Warn("memory: could not see whether what is shared is still so; what is not is not told", zap.Error(err))
		}
	}
	if remote != nil {
		return 0
	}

	removed := 0

	if n, err := m.db.PruneExpiredMemories(m.namespace); err != nil {
		m.log.Warn("prune expired memories failed", zap.Error(err))
	} else if n > 0 {
		removed += n
		m.log.Info("pruned expired memories", zap.String("namespace", m.namespace), zap.Int("count", n))
	}

	m.mu.Lock()
	limit := m.maxEntries
	m.mu.Unlock()
	if limit <= 0 {
		limit = defaultMaxEntries
	}

	if total, err := m.db.CountMemoryEntries(m.namespace); err == nil && total > limit {
		over := total - limit
		if n, err := m.db.ForgetLeastValuable(m.namespace, over); err != nil {
			m.log.Warn("forget least-valuable memories failed", zap.Error(err))
		} else if n > 0 {
			removed += n
			m.log.Info("forgot least-valuable memories over capacity",
				zap.String("namespace", m.namespace),
				zap.Int("count", n),
				zap.Int("cap", limit),
			)
		}
	}

	if removed > 0 {
		if err := m.sweepSources(context.Background(), nil); err != nil {
			m.log.Warn("memory: could not drop the sources of forgotten memories", zap.Error(err))
		}
		m.mu.Lock()
		m.dirty = true // trigger a tree rebuild
		m.mu.Unlock()
	}
	return removed
}

func (m *Manager) rebuildTree() {
	entries, err := m.db.ListMemoryEntries(m.namespace, 1000)
	if err != nil {
		m.log.Error("failed to list entries for reindex", zap.Error(err))
		return
	}

	root := &TreeNode{
		NodeID: "root",
		Title:  m.namespace,
	}

	// Group entries under category nodes (root → category → entries) so the
	// tree has real structure for the 2D view and the 3D graph.
	byCat := map[string]*TreeNode{}
	var order []string
	for _, e := range entries {
		cat := categoryOf(e)
		node := byCat[cat]
		if node == nil {
			node = &TreeNode{NodeID: "cat:" + cat, Title: cat}
			byCat[cat] = node
			order = append(order, cat)
		}
		title := cleanEntryTitle(e.Content)
		node.Children = append(node.Children, &TreeNode{
			NodeID:  e.ID,
			Title:   truncate(title, 70),
			Content: e.Content,
			Summary: truncate(title, 120),
		})
	}
	for _, cat := range order {
		n := byCat[cat]
		n.Summary = fmt.Sprintf("%d memories", len(n.Children))
		n.Title = fmt.Sprintf("%s (%d)", cat, len(n.Children))
		root.Children = append(root.Children, n)
	}

	m.tree = root

	treeJSON, _ := json.Marshal(root)
	tocJSON, _ := json.Marshal(toTOC(root))

	if err := m.db.SavePageIndexTree(m.namespace, string(treeJSON), string(tocJSON)); err != nil {
		m.log.Error("failed to save pageindex tree", zap.Error(err))
	}

	nodes := flattenTree(m.namespace, root, "")
	var storeNodes []store.PageIndexNode
	for _, n := range nodes {
		storeNodes = append(storeNodes, store.PageIndexNode{
			ID:         n.NodeID,
			Namespace:  m.namespace,
			NodeID:     n.NodeID,
			ParentID:   n.ParentID,
			Path:       n.Path,
			Title:      n.Title,
			Summary:    n.Summary,
			SearchText: n.SearchText,
		})
	}

	if err := m.db.SavePageIndexNodes(m.namespace, storeNodes); err != nil {
		m.log.Error("failed to save pageindex nodes", zap.Error(err))
	}
}

type flatNode struct {
	NodeID     string
	ParentID   string
	Path       string
	Title      string
	Summary    string
	SearchText string
}

func flattenTree(namespace string, node *TreeNode, parentPath string) []flatNode {
	path := parentPath + "/" + node.NodeID
	result := []flatNode{{
		NodeID:     node.NodeID,
		ParentID:   "",
		Path:       path,
		Title:      node.Title,
		Summary:    node.Summary,
		SearchText: node.Title + " " + node.Summary + " " + node.Content,
	}}

	for _, child := range node.Children {
		childNodes := flattenTree(namespace, child, path)
		for i := range childNodes {
			if childNodes[i].ParentID == "" {
				childNodes[i].ParentID = node.NodeID
			}
		}
		result = append(result, childNodes...)
	}

	return result
}

func toTOC(node *TreeNode) *TreeNode {
	toc := &TreeNode{
		NodeID:  node.NodeID,
		Title:   node.Title,
		Summary: node.Summary,
	}
	for _, child := range node.Children {
		toc.Children = append(toc.Children, toTOC(child))
	}
	return toc
}

func searchTree(node *TreeNode, query string, limit int) []*TreeNode {
	var results []*TreeNode
	q := strings.ToLower(query)

	var walk func(n *TreeNode)
	walk = func(n *TreeNode) {
		if len(results) >= limit {
			return
		}
		text := strings.ToLower(n.Title + " " + n.Summary + " " + n.Content)
		if strings.Contains(text, q) {
			results = append(results, n)
		}
		for _, child := range n.Children {
			walk(child)
		}
	}
	walk(node)

	return results
}

// categoryOf derives an entry's category from its "[category][importance] …"
// content prefix, falling back to its first tag.
func categoryOf(e store.StoredMemoryEntry) string {
	c := strings.TrimSpace(e.Content)
	if strings.HasPrefix(c, "[") {
		if i := strings.Index(c, "]"); i > 1 {
			if cat := strings.TrimSpace(c[1:i]); cat != "" {
				return cat
			}
		}
	}
	var tags []string
	_ = json.Unmarshal([]byte(e.Tags), &tags)
	if len(tags) > 0 && strings.TrimSpace(tags[0]) != "" {
		return strings.TrimSpace(tags[0])
	}
	return "context"
}

// cleanEntryTitle strips the leading "[category][importance]" tags and newlines.
func cleanEntryTitle(content string) string {
	s := strings.TrimSpace(content)
	for strings.HasPrefix(s, "[") {
		i := strings.Index(s, "]")
		if i < 0 {
			break
		}
		s = strings.TrimSpace(s[i+1:])
	}
	return strings.ReplaceAll(s, "\n", " ")
}

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

// stopwords is the set of common English words to ignore during keyword search.
var stopwords = map[string]bool{
	"the": true, "a": true, "an": true, "is": true, "are": true,
	"was": true, "were": true, "in": true, "on": true, "at": true,
	"to": true, "for": true, "of": true, "with": true, "and": true,
	"or": true, "but": true,
}

// semantic performs a multi-keyword search that is better than a single
// LIKE query. It splits the query into keywords (dropping stopwords), searches
// each keyword individually, then scores results by how many keywords matched.
// It also searches pageindex nodes and merges results. opts narrow it by time
// and tags.
func (m *Manager) semantic(query string, topK int, opts SearchOpts) ([]SearchResult, error) {
	res, err := m.searchSemantic(query, topK, opts)
	if err != nil || m.HasRemote() {
		return res, err
	}
	return opts.within(res), nil
}

func (m *Manager) searchSemantic(query string, topK int, opts SearchOpts) ([]SearchResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if topK <= 0 {
		topK = 10
	}

	// GitLoom answers when it can. Its retrieval is BM25 over the body plus an
	// embedded arm over the cues, fused — against the keyword LIKE scan below,
	// which cannot match a question that shares no words with the memory.
	//
	// A failure falls through rather than propagating: degraded recall beats a
	// daemon that has forgotten who it works for.
	query = safety.Mask(query)
	if m.remote != nil && m.scopes == ScopesOn {
		found, since := m.askStore(context.Background(), query, topK, opts)
		if !since.IsZero() {
			aged(found, m.remote.clock())
			found = append([]SearchResult{noticeResult(since)}, found...)
		}
		return found, nil
	}
	if m.remote != nil {
		ctx, cancel := context.WithTimeout(context.Background(), m.remote.cfg.Timeout)
		results, err := m.searchRemote(ctx, query, topK, opts)
		cancel()
		if err == nil {
			return results, nil
		}
		m.log.Warn("memory: GitLoom retrieval failed; using the local cache",
			zap.String("query", truncate(query, 80)), zap.Error(err))
	}

	keywords := extractKeywords(query)
	if len(keywords) == 0 {
		// Fall back to raw query if everything was a stopword.
		keywords = []string{strings.ToLower(strings.TrimSpace(query))}
	}

	type scored struct {
		entry MemoryEntry
		hits  int
	}

	seen := make(map[string]*scored) // keyed by entry ID

	for _, kw := range keywords {
		entries, err := m.db.SearchMemoryEntries(m.namespace, kw, 50)
		if err != nil {
			continue
		}
		for _, e := range entries {
			var tags []string
			json.Unmarshal([]byte(e.Tags), &tags)

			if s, ok := seen[e.ID]; ok {
				s.hits++
			} else {
				seen[e.ID] = &scored{
					entry: MemoryEntry{
						ID:          e.ID,
						AgentID:     e.AgentID,
						Namespace:   e.Namespace,
						Role:        e.Role,
						Content:     e.Content,
						Tags:        tags,
						Category:    e.Category,
						Importance:  e.Importance,
						Pinned:      e.Pinned,
						AccessCount: e.AccessCount,
						ExpiresAt:   e.ExpiresAt,
						CreatedAt:   e.CreatedAt,
					},
					hits: 1,
				}
			}
		}
	}

	// Search pageindex nodes too.
	for _, kw := range keywords {
		nodes, err := m.db.SearchPageIndexNodes(m.namespace, kw, 50)
		if err != nil {
			continue
		}
		for _, n := range nodes {
			nodeKey := "pi:" + n.NodeID
			if s, ok := seen[nodeKey]; ok {
				s.hits++
			} else {
				seen[nodeKey] = &scored{
					entry: MemoryEntry{
						ID:        n.NodeID,
						Namespace: m.namespace,
						Role:      "memory",
						Content:   n.SearchText,
					},
					hits: 1,
				}
			}
		}
	}

	// Collect and score. The final score blends keyword relevance with what a
	// personal assistant should surface first: important, pinned, recent, and
	// frequently-recalled memories.
	results := make([]SearchResult, 0, len(seen))
	for _, s := range seen {
		excerpt := s.entry.Content
		if len(excerpt) > 200 {
			excerpt = excerpt[:200] + "..."
		}
		base := float64(s.hits) / float64(len(keywords))
		results = append(results, SearchResult{
			Entry:   s.entry,
			Excerpt: excerpt,
			Score:   base + relevanceBoost(s.entry),
		})
	}

	slices.SortFunc(results, byScore)

	if m.remote != nil {
		// These rows stopped changing when GitLoom became the store, and the
		// model has to be able to tell.
		for i := range results {
			results[i] = oldCopy(results[i])
		}
		results = m.withQueued(query, 0, results, opts)
	}
	results = append(m.withNotes(context.Background(), query, 0, nil, opts), results...)
	if len(results) > topK {
		results = results[:topK]
	}

	// Reinforcement: surfacing a memory counts as using it, so bump its
	// access_count/last_accessed so useful facts rank higher and survive
	// forgetting. Only real entries (not pageindex nodes) carry an importance.
	var touch []string
	for _, r := range results {
		if r.Entry.ID != "" && r.Entry.Role != "memory" && !isNote(r.Entry.ID) {
			touch = append(touch, r.Entry.ID)
		}
	}
	if len(touch) > 0 {
		_ = m.db.TouchMemoryEntries(touch)
	}

	return results, nil
}

// relevanceBoost adds priority for important, pinned, recent, and
// frequently-recalled memories on top of the keyword-match base score.
func relevanceBoost(e MemoryEntry) float64 {
	boost := 0.0

	// Importance: low=-0.25, medium=0, high=+0.25, critical=+0.5.
	if e.Importance > 0 {
		boost += float64(e.Importance-2) * 0.25
	}

	// Pinned facts are always kept front-of-mind.
	if e.Pinned {
		boost += 0.5
	}

	// Recency: fresher memories are more likely relevant right now.
	if !e.CreatedAt.IsZero() {
		age := time.Since(e.CreatedAt)
		switch {
		case age < 7*24*time.Hour:
			boost += 0.5
		case age < 30*24*time.Hour:
			boost += 0.25
		case age < 90*24*time.Hour:
			boost += 0.1
		}
	}

	// Usage: repeatedly-recalled memories matter (capped).
	if e.AccessCount > 0 {
		used := float64(e.AccessCount) * 0.03
		if used > 0.3 {
			used = 0.3
		}
		boost += used
	}

	return boost
}

// FindDuplicates returns existing memory entries whose content has word
// overlap similarity with the given content above the specified threshold.
func (m *Manager) FindDuplicates(content string, threshold float64) ([]MemoryEntry, error) {
	candidates, err := m.SearchSemantic(content, 20)
	if err != nil {
		return nil, err
	}

	var duplicates []MemoryEntry
	for _, c := range candidates {
		sim := jaccardSimilarity(content, c.Entry.Content)
		if sim >= threshold {
			duplicates = append(duplicates, c.Entry)
		}
	}
	return duplicates, nil
}

// IngestFromSummary splits a summary text into logical chunks, deduplicates
// each against existing memory, and saves only novel chunks.
func (m *Manager) IngestFromSummary(summary string, agentID string) error {
	chunks := splitIntoChunks(summary)

	for _, chunk := range chunks {
		chunk = strings.TrimSpace(chunk)
		if len(chunk) <= 20 {
			continue
		}

		// Check for duplicates (threshold 0.7 = 70% word overlap).
		dupes, err := m.FindDuplicates(chunk, 0.7)
		if err != nil {
			// Log and continue — don't abort the whole batch.
			m.log.Warn("duplicate check failed during summary ingest", zap.Error(err))
			continue
		}
		if len(dupes) > 0 {
			continue // skip duplicate
		}

		if err := m.Write(MemoryEntry{
			AgentID:    agentID,
			Namespace:  m.namespace,
			Role:       "system",
			Content:    fmt.Sprintf("[context][medium] %s", chunk),
			Tags:       []string{"auto-ingested", "summary-derived"},
			Category:   "context",
			Importance: 2, // medium; auto-derived, so first to be forgotten under pressure
		}); err != nil {
			m.log.Warn("failed to ingest summary chunk", zap.Error(err))
		}
	}

	return nil
}

// extractKeywords splits text into lowercase words, drops stopwords and short tokens.
func extractKeywords(text string) []string {
	var kws []string
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Trim(w, ".,;:!?\"'()[]{}")
		if w == "" || len(w) < 2 {
			continue
		}
		if stopwords[w] {
			continue
		}
		kws = append(kws, w)
	}
	return kws
}

// jaccardSimilarity computes the Jaccard index on whitespace-split word sets.
func jaccardSimilarity(a, b string) float64 {
	setA := makeWordSet(strings.ToLower(a))
	setB := makeWordSet(strings.ToLower(b))

	if len(setA) == 0 || len(setB) == 0 {
		return 0
	}

	intersection := 0
	for w := range setA {
		if setB[w] {
			intersection++
		}
	}

	union := len(setA)
	for w := range setB {
		if !setA[w] {
			union++
		}
	}

	if union == 0 {
		return 0
	}
	return float64(intersection) / float64(union)
}

func makeWordSet(s string) map[string]bool {
	set := make(map[string]bool)
	for _, w := range strings.Fields(s) {
		w = strings.Trim(w, ".,;:!?\"'()[]{}")
		if w != "" {
			set[w] = true
		}
	}
	return set
}

// splitIntoChunks splits text at paragraph boundaries (double newlines) and,
// if those are absent, at sentence boundaries (period + space).
func splitIntoChunks(text string) []string {
	// Try paragraph splitting first.
	paragraphs := strings.Split(text, "\n\n")
	if len(paragraphs) > 1 {
		return paragraphs
	}

	// Fall back to sentence splitting.
	var chunks []string
	remaining := text
	for {
		idx := strings.Index(remaining, ". ")
		if idx < 0 {
			if remaining != "" {
				chunks = append(chunks, remaining)
			}
			break
		}
		chunks = append(chunks, remaining[:idx+1])
		remaining = remaining[idx+2:]
	}
	return chunks
}

// splitSectionPath separates "facts/people/x.md#2026-08-13-some-slug" into its
// document and its section. Reports false for a plain document path.
func splitSectionPath(handle string) (file, slug string, ok bool) {
	i := strings.IndexByte(handle, '#')
	if i <= 0 || i+1 >= len(handle) {
		return "", "", false
	}
	file, slug = handle[:i], handle[i+1:]
	if !strings.HasSuffix(file, ".md") || strings.TrimSpace(slug) == "" {
		return "", "", false
	}
	return file, slug, true
}
