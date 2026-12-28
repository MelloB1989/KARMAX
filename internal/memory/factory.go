package memory

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

type ManagerFactory struct {
	baseDir  string
	db       *store.Store
	log      *zap.Logger
	managers map[string]*Manager
	mu       sync.RWMutex

	// gitloom, when set, points every namespace's long-term memory at GitLoom
	// Cloud. Held here rather than passed to each call site so a namespace
	// created later cannot quietly come up on a different backend from the rest.
	gitloom *GitLoomConfig

	// out is the one queue of writes to GitLoom. See outbox.go.
	out     *outbox
	stopOut func()
	// tellOperator is told when writes cannot be saved.
	tellOperator func(title, body string)

	notes        Notes
	reconcile    Reconciler
	reconcileCfg ReconcileConfig
	scopes       Scoping
	counter      ruleCounter
	facts        *facts
	people       *peopleDirs
	subjects     SubjectRegister
	howtos       HowtoJudge
	stopSettling func()

	// putting is held by one Put or TakeBack at a time, whichever Scopes it
	// is of: every request makes one of its own.
	putting sync.Mutex
	// opening is held by one Open or closing of lists at a time, and taken
	// before putting: a closing waits for what an opening still writes.
	opening sync.Mutex
}

// UseFacts turns the memory rules on. Not called, or FactsOff, is off.
func (f *ManagerFactory) UseFacts(cfg FactsConfig) {
	f.each(func() {
		f.facts = &facts{FactsConfig: cfg, db: f.db, log: f.log, spaces: map[string]*space{}}
		if f.facts.on() && f.out != nil {
			f.out.bundle.Store(true)
			f.runOutbox()
		}
		if f.facts.on() && f.stopSettling == nil {
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { defer close(done); f.settling(ctx) }()
			f.stopSettling = func() { cancel(); <-done }
		}
	})
}

// UseNotes keeps memories that expire as notes of the record of live work,
// and has reads and forgets cover them. Not called, or nil, is off.
func (f *ManagerFactory) UseNotes(n Notes) {
	f.each(func() { f.notes = n })
}

// UseReconciler has r compare every new fact with the ones held. Not called,
// or nil, is off.
func (f *ManagerFactory) UseReconciler(r Reconciler, cfg ReconcileConfig) {
	f.each(func() { f.reconcile, f.reconcileCfg = r, cfg })
}

// UseSubjects gives the fact check the register its subjects are resolved
// against. Not called, or nil, every subject is a topic.
func (f *ManagerFactory) UseSubjects(reg SubjectRegister) {
	f.each(func() {
		f.subjects = reg
		f.people = f.people.sharing(reg)
		f.tellSubjects()
	})
}

// UseHowtos has j tell whether a how-to is one memory already holds. Without
// one only the same name is the same procedure.
func (f *ManagerFactory) UseHowtos(j HowtoJudge) {
	f.each(func() { f.howtos = j })
}

// UseScopes sets how Recall applies its rule. It starts as ScopesFromEnv.
func (f *ManagerFactory) UseScopes(s Scoping) {
	f.each(func() {
		f.scopes = allowedScopes(s, f.log)
		f.tellRules()
	})
}

// Scopes is how the rule holds in this process.
func (f *ManagerFactory) Scopes() Scoping {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.scopes
}

// each changes a setting and gives it to every manager.
func (f *ManagerFactory) each(set func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	set()
	for _, m := range f.managers {
		f.settle(m)
	}
}

func (f *ManagerFactory) settle(m *Manager) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.told = f.scopes
	m.notes, m.reconcile, m.reconcileCfg, m.scopes, m.facts = f.notes, f.reconcile, f.reconcileCfg, f.scopes, f.facts
	if f.facts.on() && f.facts.Mode.Learns() {
		m.scopes = ScopesOn // who was told is part of these rules, for every memory; mark only adds to notes
	}
	m.howtos = f.howtos
	m.people = f.people
	m.subjects = f.subjects
	if m.remote != nil {
		m.remote.out = f.out
	}
}

// TellOperator has tell called when writes cannot be saved, once for each
// trouble. It is called before UseGitLoom.
func (f *ManagerFactory) TellOperator(tell func(title, body string)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tellOperator = tell
}

// startOutbox opens the queue and starts its sender if writes go through it or
// some are left from when they did.
func (f *ManagerFactory) startOutbox() {
	if f.out != nil {
		return
	}
	out, err := newOutbox(f.db, f.log, OutboxFromEnv(), func(agentID, namespace string) *gitloomBackend {
		m := f.For(agentID, namespace)
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.remote
	})
	if err != nil {
		f.log.Warn("memory: could not read the outbox", zap.Error(err))
	}
	out.notify = f.tellOperator
	if f.facts.on() {
		out.bundle.Store(true)
	}
	f.out = out
	if out.accept || out.some.Load() || f.facts.on() {
		f.runOutbox()
	}
}

// runOutbox starts the sender, once. f.mu is held.
func (f *ManagerFactory) runOutbox() {
	if f.stopOut != nil {
		return
	}
	out := f.out
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); out.run(ctx) }()
	f.stopOut = func() { cancel(); <-done }
}

// OutboxStatusOf is the condition of the writes queued in a database, for
// whoever has it open.
func OutboxStatusOf(db *store.Store) (OutboxStatus, error) {
	return (&outbox{db: db, accept: OutboxFromEnv()}).status()
}

// Line is the condition as one line, empty when nothing is queued and nothing
// would be.
func (s OutboxStatus) Line(now time.Time) string {
	if !s.On && s.Unsaved+s.Quarantined == 0 {
		return ""
	}
	line := fmt.Sprintf("%d on their way", s.Unsaved)
	if !s.StuckSince.IsZero() {
		line += fmt.Sprintf(", failing for %s", now.Sub(s.StuckSince).Round(time.Minute))
	}
	if s.Ended > 0 {
		line += fmt.Sprintf(", %d over before they were sent and not stored", s.Ended)
	}
	if s.Quarantined > 0 {
		line += fmt.Sprintf(", %d refused by GitLoom and kept here: %s", s.Quarantined, strings.Join(s.Quarantine, "; "))
	}
	return line
}

// OutboxStatus is the condition of the queue of writes; zero without GitLoom.
func (f *ManagerFactory) OutboxStatus() (OutboxStatus, error) {
	f.mu.RLock()
	out := f.out
	f.mu.RUnlock()
	if out == nil {
		return OutboxStatus{}, nil
	}
	return out.status()
}

// FlushOutbox sends every waiting write now, without the usual pace.
func (f *ManagerFactory) FlushOutbox(ctx context.Context) error {
	f.mu.RLock()
	out := f.out
	f.mu.RUnlock()
	if out == nil {
		return nil
	}
	return out.flush(ctx)
}

// UseGitLoom routes long-term memory through GitLoom Cloud for every namespace,
// including ones created after this call. Each namespace becomes its own
// GitLoom namespace, which is also how GitLoom expects a multi-user host to
// shard: one repository and one index per namespace, so writes stay parallel.
func (f *ManagerFactory) UseGitLoom(cfg GitLoomConfig) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gitloom = &cfg
	f.startOutbox()
	for ns, m := range f.managers {
		c := cfg
		c.Namespace = f.namespaceFor(ns)
		m.UseGitLoom(c)
		f.settle(m)
	}
}

// namespaceFor derives the GitLoom namespace for a local one.
//
// The configured namespace maps the PRIMARY agent's memory across unchanged —
// setting GITLOOM_NAMESPACE=karmax means "my memory is at karmax", and
// silently redirecting it to karmax-nexus points the daemon at an empty
// namespace beside the one everything was migrated into. Only additional
// agents are suffixed, so a second agent on the same host cannot write into
// the first one's memory.
func (f *ManagerFactory) namespaceFor(local string) string {
	if f.gitloom == nil || f.gitloom.Namespace == "" {
		return local
	}
	if local == f.gitloom.PrimaryLocal || local == f.gitloom.Namespace {
		return f.gitloom.Namespace
	}
	return f.gitloom.Namespace + "-" + local
}

// storedAs is the name a local namespace's memory is kept under.
func (f *ManagerFactory) storedAs(local string) string {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return strings.ToLower(f.namespaceFor(local))
}

func NewFactory(baseDir string, db *store.Store, log *zap.Logger) *ManagerFactory {
	return &ManagerFactory{
		baseDir:  baseDir,
		db:       db,
		log:      log,
		managers: make(map[string]*Manager),
		scopes:   allowedScopes(ScopesFromEnv(), log),
	}
}

func (f *ManagerFactory) For(agentID, namespace string) *Manager {
	if namespace == "" {
		namespace = agentID
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if m, ok := f.managers[namespace]; ok {
		return m
	}

	m := NewManager(agentID, namespace, f.baseDir, f.db, f.log)
	m.factory = f
	if f.gitloom != nil {
		cfg := *f.gitloom
		cfg.Namespace = f.namespaceFor(namespace)
		m.UseGitLoom(cfg)
	}
	f.settle(m)
	f.managers[namespace] = m
	return m
}

func (f *ManagerFactory) StopAll() {
	f.mu.Lock()
	stops := []func(){f.stopSettling, f.stopOut}
	f.stopOut, f.stopSettling = nil, nil
	f.mu.Unlock()
	f.counter.log(f.log)
	for _, stop := range stops {
		if stop != nil {
			stop() // not under the lock: they take it
		}
	}

	f.mu.RLock()
	defer f.mu.RUnlock()

	for _, m := range f.managers {
		m.Stop()
	}
}

// Managers returns every live manager (one per namespace), for maintenance.
func (f *ManagerFactory) Managers() []*Manager {
	f.mu.RLock()
	defer f.mu.RUnlock()
	out := make([]*Manager, 0, len(f.managers))
	for _, m := range f.managers {
		out = append(out, m)
	}
	return out
}

func (f *ManagerFactory) List() []string {
	f.mu.RLock()
	defer f.mu.RUnlock()

	namespaces := make([]string, 0, len(f.managers))
	for ns := range f.managers {
		namespaces = append(namespaces, ns)
	}
	return namespaces
}
