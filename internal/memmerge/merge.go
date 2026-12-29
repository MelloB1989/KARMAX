// Package memmerge consolidates long-term memory: an LLM finds duplicate,
// near-duplicate, and superseded entries within a category and merges each
// cluster into a single canonical fact. It's the "keep memory clean as it
// grows" pass — stronger than the write-time Jaccard dedup, which only catches
// near-identical wording and never reconciles a stale fact against its update.
package memmerge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/karmahelper"
	"go.uber.org/zap"
)

// Config parameterizes the merge pass.
type Config struct {
	Namespace string
	Provider  string
	Model     string
	Fallbacks []karmahelper.FallbackModel
	// Ask, when set, answers through a long-lived harness session. ok=false
	// means the harness cannot serve the turn and the metered path answers —
	// a routing fact, not a failure.
	Ask func(ctx context.Context, key, prompt string) (reply string, ok bool)
	// MaxPerCategory caps how many entries from one category are sent to the
	// model in a single pass (keeps the prompt bounded).
	MaxPerCategory int
	// MinCategorySize skips small categories — nothing to consolidate.
	MinCategorySize int
	// Sweep is KARMAX_MEMORY_MERGE_SWEEP: empty, SweepShadow or SweepOn. Only
	// the pass without it uses the two limits above.
	Sweep string
	// MaxCalls is how many times one sweep may ask the model.
	MaxCalls int
}

// Merger runs consolidation passes over a memory namespace.
type Merger struct {
	cfg   Config
	store *store.Store
	mem   *memory.Manager
	// ops is how a pass changes memory: the manager, unless a test says otherwise.
	ops memoryOps
	// waiting stands in for the manager with the outbox on, in a test.
	waiting replacer
	log     *zap.Logger
	// opFloor is how long one forget or write is assumed to take.
	opFloor time.Duration
	// askTime is the time a sweep must have left to ask the model, and
	// mergeTime to make one merge.
	askTime, mergeTime time.Duration

	mu sync.Mutex
	// carry is what a run planned and had no time to apply; the next run
	// finishes it before planning anything new.
	carry []cluster
}

// replacer is what a merge changes memory through with the outbox on: the
// manager, unless a test says otherwise.
type replacer interface {
	SaveInPlaceOf(ctx context.Context, e memory.MemoryEntry, handles ...string) (memory.Saved, []error, error)
	TakeBack(saved memory.Saved) (bool, error)
}

// memoryOps is what a merge changes memory through.
type memoryOps interface {
	Forget(ctx context.Context, handle string) error
	Write(e memory.MemoryEntry) error
}

func New(cfg Config, s *store.Store, mem *memory.Manager, log *zap.Logger) *Merger {
	if cfg.MaxPerCategory <= 0 {
		cfg.MaxPerCategory = 60
	}
	if cfg.MinCategorySize <= 0 {
		cfg.MinCategorySize = 8
	}
	if cfg.MaxCalls <= 0 {
		cfg.MaxCalls = 3
	}
	mg := &Merger{cfg: cfg, store: s, mem: mem, log: log, opFloor: defaultOpFloor, askTime: askTime, mergeTime: defaultOpFloor}
	if mem != nil {
		mg.ops = mem
	}
	return mg
}

const mergePrompt = `You consolidate an operator's long-term memory. Below are memory entries from ONE category, each with a NUMBER. Some are DUPLICATES or NEAR-DUPLICATES (the same fact worded differently), or a STALE fact that a newer entry supersedes.

Cluster ONLY entries that genuinely say the same thing, or where one updates/supersedes another. For each cluster of 2+ entries, write the single best merged fact — keep the most recent and accurate information, drop the redundancy, stay compact and standalone. Do NOT merge entries that merely share a topic but carry distinct facts; leave every unique fact untouched.

Respond with ONLY JSON, no prose:
{"merges":[{"fact":"<merged standalone fact, NO [tag] prefix>","importance":"low|medium|high|critical","replaces":[<number>,<number>]}]}
Every "replaces" list MUST have 2+ NUMBERS taken from the list above. If nothing should be merged, respond exactly: {"merges":[]}`

type mergeResult struct {
	Merges []struct {
		Fact       string `json:"fact"`
		Importance string `json:"importance"`
		Replaces   []int  `json:"replaces"`
	} `json:"merges"`
}

// Tick runs one consolidation pass over the single largest eligible category
// and returns how many entries were merged away (deleted). Processing one
// category per tick keeps each run cheap; successive ticks cover the rest.
func (mg *Merger) Tick(ctx context.Context) (int, error) {
	if mg.store != nil { // with the switch off too: the copies are the operator's notes
		if err := mg.store.PruneMergeUndos(time.Now().Add(-keepUndo).UnixMilli()); err != nil {
			mg.log.Warn("memory-merge: could not drop the undo copies past their time", zap.Error(err))
		}
	}
	if mg.cfg.Sweep != "" {
		return mg.sweep(ctx)
	}
	// Read from where memory actually lives, not from where it used to.
	//
	// This returned immediately whenever a remote store was configured, on the
	// reasoning that GitLoom files every memory about one subject at one path
	// and therefore consolidates by construction. It does not consolidate
	// NEAR-duplicates: measured on the live store, "Cold outreach targets
	// decided July 21, 2026: SNITCH, RetainIQ, Omneky" is filed four times with
	// little more than a comma and an "and" between the versions, and
	// seventy-seven such pairs sit above 70% word overlap. Each is a separate
	// fact to every reader, which is how one commitment to Shravan became three
	// nags about the same promise.
	entries, err := mg.listEntries(ctx, oldLimit)
	if err != nil {
		return 0, err
	}

	// What the last run planned and ran out of time for is finished first,
	// before anything new is planned: the model already judged it, and asking
	// again would pay for the same answer.
	if carried := mg.takeCarry(); len(carried) > 0 {
		plan := stillAsPlanned(carried, entries, mg.log)
		mg.log.Info("memory-merge: finishing what the last run ran out of time for",
			zap.Int("clusters", len(carried)), zap.Int("still_valid", len(plan)))
		return mg.apply(ctx, plan), nil
	}

	// Group non-pinned entries by category (pinned facts are never merged).
	// Group by SUBJECT, not category. The category a survey reports is the coarse
	// tier ("facts" for nearly everything), so grouping by it made one giant
	// bucket the pass could only sample. The duplicates that matter are the same
	// subject scattered across folders by the store's own filing — nineteen
	// "Shravan collaboration dropped" facts under decisions/, people/, and
	// pending-task/. subjectKey pulls them back together regardless of folder,
	// which is the only grouping that puts a real duplicate cluster in one
	// batch.
	bySubject := mergeable(entries)

	mg.log.Info("memory-merge: surveyed", zap.Int("entries", len(entries)), zap.Int("subjects", len(bySubject)))

	// The subject with the most entries above the threshold — the biggest pile
	// of near-duplicates, which is where a single pass removes the most.
	var bestKey string
	for k, es := range bySubject {
		if len(es) < mg.cfg.MinCategorySize {
			continue
		}
		if bestKey == "" || len(es) > len(bySubject[bestKey]) {
			bestKey = k
		}
	}
	if bestKey == "" {
		mg.log.Info("memory-merge: no subject has enough duplicates to consolidate",
			zap.Int("min", mg.cfg.MinCategorySize))
		return 0, nil
	}
	mg.log.Info("memory-merge: consolidating subject", zap.String("subject", bestKey), zap.Int("entries", len(bySubject[bestKey])))

	batch := bySubject[bestKey]
	// The merged fact keeps the cluster's own category, not the subject key —
	// the key is a filename token, the category decides which tier it lands in.
	batchCat := modalCategory(batch)
	// Oldest first, capped — stale facts (the merge targets) are the old ones.
	sort.Slice(batch, func(i, j int) bool { return batch[i].CreatedAt.Before(batch[j].CreatedAt) })
	if len(batch) > mg.cfg.MaxPerCategory {
		batch = batch[:mg.cfg.MaxPerCategory]
	}

	// Numbered, not identified.
	//
	// The entries were listed by their store id and the model was asked to
	// echo them back. With a local table those were UUIDs and it abbreviated
	// them; with GitLoom they are paths and it invented hex strings outright —
	// either way not one of eleven proposed clusters could be matched to a real
	// entry, and the pass reported success having changed nothing. Asking a
	// model to transcribe long opaque identifiers is the mistake; a number it
	// cannot get wrong is the fix.
	valid := make(map[int]store.StoredMemoryEntry, len(batch))
	var sb strings.Builder
	for i, e := range batch {
		n := i + 1
		valid[n] = e
		sb.WriteString(fmt.Sprintf("%d. %s\n", n, oneLine(e.Content, 240)))
	}

	sess := karmahelper.NewSession(karmahelper.SessionConfig{
		Kind:         "memory-merge",
		Provider:     mg.cfg.Provider,
		Model:        mg.cfg.Model,
		SystemPrompt: mergePrompt,
		// Room to finish the JSON. Sixty entries can yield a dozen clusters,
		// each carrying a rewritten fact and its ids; at 3000 the reply was cut
		// off mid-structure and the whole pass was thrown away as unparseable —
		// a model call paid for and nothing to show, intermittently, depending
		// on how much there was to merge.
		MaxTokens:      8000,
		FallbackModels: mg.cfg.Fallbacks,
	}, nil)

	question := fmt.Sprintf("Subject: %s\nEntries:\n%s", bestKey, sb.String())
	var resp string
	if mg.cfg.Ask != nil {
		if reply, ok := mg.cfg.Ask(circle.Own(ctx, circle.ByUpkeep), "memory-merge", mergePrompt+"\n\n"+question); ok {
			resp = reply
		}
	}
	if strings.TrimSpace(resp) == "" {
		var err error
		resp, _, _, err = sess.Chat(circle.Own(ctx, circle.ByUpkeep), question)
		if err != nil {
			return 0, fmt.Errorf("merge model: %w", err)
		}
	}

	var res mergeResult
	if e := json.Unmarshal([]byte(extractJSONObject(resp)), &res); e != nil {
		mg.log.Warn("memory-merge: unparseable model output", zap.String("subject", bestKey))
		return 0, nil
	}

	var plan []cluster
	for _, m := range res.Merges {
		fact := strings.TrimSpace(m.Fact)
		// Keep only ids that are real, in this batch, and non-pinned.
		c := cluster{subject: bestKey, category: batchCat, fact: fact,
			importance: normalizeImportance(m.Importance), was: map[string]string{}}
		for _, n := range m.Replaces {
			e, ok := valid[n]
			if _, dup := c.was[e.ID]; !ok || e.ID == "" || dup {
				continue
			}
			c.ids = append(c.ids, e.ID)
			c.was[e.ID] = e.Content
		}
		if fact == "" || len(c.ids) < 2 {
			// Logged, because "the model proposed ten clusters and none applied"
			// is otherwise indistinguishable from "it found nothing".
			mg.log.Info("memory-merge: cluster rejected",
				zap.Int("ids_returned", len(m.Replaces)), zap.Int("ids_matched", len(c.ids)),
				zap.Ints("numbers_returned", m.Replaces),
				zap.String("fact", oneLine(fact, 60)))
			continue // never let the model invent ids or drop facts on <2 cluster
		}
		plan = append(plan, c)
	}

	deleted := mg.apply(ctx, plan)
	if deleted > 0 {
		mg.log.Info("memory-merge consolidated entries", zap.String("subject", bestKey), zap.Int("deleted", deleted), zap.Int("clusters", len(res.Merges)))
	} else {
		// Said out loud. A pass that surveys, spends a model call and changes
		// nothing looks identical from the outside to a pass that never ran,
		// which is how this one sat disabled behind an early return for weeks
		// while duplicates piled up.
		mg.log.Info("memory-merge: nothing consolidated",
			zap.String("subject", bestKey), zap.Int("considered", len(batch)),
			zap.Int("clusters_proposed", len(res.Merges)))
	}
	return deleted, nil
}

// cluster is one merge the model proposed: the entries it replaces, with the
// text each had when the model read it, and the fact that replaces them.
type cluster struct {
	subject, category, fact, importance string
	ids                                 []string
	was                                 map[string]string
}

// defaultOpFloor is what one forget or write is assumed to take before this
// run has timed one: the most one call to the store may take.
const defaultOpFloor = 30 * time.Second

// apply carries out a plan and returns how many entries it merged away.
//
// It stops between clusters, never inside one: a cluster is forgets and then
// a write, and stopping between them loses the facts the write was to keep.
// So a cluster is started only when the run has time left to finish it, and
// what it has no time for is carried to the next run (see Tick). A run used to
// apply cluster after cluster with no look at the clock, and ran nineteen
// minutes on a fourteen-minute deadline.
func (mg *Merger) apply(ctx context.Context, plan []cluster) int {
	deleted := 0
	var slowest time.Duration
	for i, c := range plan {
		if !mg.timeFor(ctx, c, slowest) {
			mg.setCarry(plan[i:])
			mg.log.Info("memory-merge: out of time; the rest is left for the next run",
				zap.Int("clusters_done", i), zap.Int("clusters_left", len(plan)-i))
			break
		}
		n, took := mg.applyOne(c)
		deleted += n
		slowest = max(slowest, took)
	}
	return deleted
}

// timeFor reports whether the run has time to finish a cluster: one forget per
// entry and the write, each as slow as the slowest this run has seen.
func (mg *Merger) timeFor(ctx context.Context, c cluster, slowest time.Duration) bool {
	if ctx.Err() != nil {
		return false
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return true
	}
	need := max(slowest, mg.opFloor) * time.Duration(len(c.ids)+1)
	return time.Until(deadline) >= need
}

// applyOne merges one cluster and reports how many entries went, and the
// longest any one forget or write took.
func (mg *Merger) applyOne(c cluster) (deleted int, slowest time.Duration) {
	timed := func(f func() error) error {
		began := time.Now()
		err := f()
		slowest = max(slowest, time.Since(began))
		return err
	}
	// Remove the originals FIRST. Writing the canonical fact and then failing
	// to delete what it replaces does not consolidate anything — it adds a
	// memory and keeps every duplicate, so the pass makes the store worse
	// each time it runs. Observed live: four clusters proposed, one
	// canonical fact written per cluster, zero deletions, because every id
	// was a section path the delete refused. Nothing is written unless the
	// duplicates are actually gone.
	src := memory.Source{Audience: memory.AudienceOperator}
	if mg.mem != nil {
		src = mg.mem.SourceOfFacts(c.ids) // while the originals still say
	}
	if w := mg.replacing(); w != nil {
		return mg.applyWaiting(w, c, src, timed), slowest
	}
	removed := make([]string, 0, len(c.ids))
	for _, id := range c.ids {
		if err := timed(func() error { return mg.ops.Forget(memory.WithEveryMemory(context.Background()), id) }); err != nil {
			mg.log.Warn("memory-merge: could not remove a merged entry",
				zap.String("id", id), zap.Error(err))
			continue
		}
		removed = append(removed, id)
	}
	if len(removed) < 2 {
		// Fewer than two originals actually went away, so there is nothing
		// this fact would be consolidating.
		mg.log.Warn("memory-merge: skipping a cluster whose originals could not be removed",
			zap.Int("wanted", len(c.ids)), zap.Int("removed", len(removed)))
		return 0, slowest
	}

	if err := timed(func() error { return mg.ops.Write(mg.canonical(c, src, removed)) }); err != nil {
		mg.log.Error("memory-merge: the originals were removed but the consolidated fact could not be written — those facts are LOST",
			zap.Strings("removed", removed), zap.String("fact", oneLine(c.fact, 200)), zap.Error(err))
	}
	return len(removed), slowest
}

// replacing is what a merge goes through with the outbox on, nil without it.
func (mg *Merger) replacing() replacer {
	switch {
	case mg.waiting != nil:
		return mg.waiting
	case mg.mem != nil && mg.mem.Waits():
		return mg.mem
	}
	return nil
}

// canonical is the consolidated fact as it is saved in place of these notes: in
// the person's folder when they were all in one.
func (mg *Merger) canonical(c cluster, src memory.Source, ids []string) memory.MemoryEntry {
	person, part := kindFile(ids)
	if _, p := kindFile(c.ids); p == memory.PartRules {
		part = p // a rule that could not be removed is still in its words
	}
	tag := subjectTag(c.subject)
	if person != "" {
		tag = memory.PersonTag(person)
	}
	return memory.MemoryEntry{
		Person:     person,
		Part:       part,
		Namespace:  mg.cfg.Namespace,
		Role:       "system",
		Content:    fmt.Sprintf("[%s][%s] %s", c.category, c.importance, c.fact),
		Tags:       []string{tag, "merged"},
		Category:   c.category,
		Importance: importanceToInt(c.importance),
		Source:     src,
	}
}

// applyWaiting is applyOne with the outbox on: the consolidated fact first,
// and each original goes once it is in the store. When no original may go, the
// fact is taken back, so a pass never only adds. One that may go waits for it,
// so it stays as well.
func (mg *Merger) applyWaiting(w replacer, c cluster, src memory.Source, timed func(func() error) error) (deleted int) {
	var saved memory.Saved
	var kept []error
	if err := timed(func() (err error) {
		saved, kept, err = w.SaveInPlaceOf(memory.WithEveryMemory(context.Background()), mg.canonical(c, src, c.ids), c.ids...)
		return err
	}); err != nil {
		mg.log.Warn("memory-merge: the consolidated fact could not be written; the originals stay",
			zap.String("fact", oneLine(c.fact, 200)), zap.Error(err))
		return 0
	}
	for i, err := range kept {
		if err != nil {
			mg.log.Info("memory-merge: an original stays", zap.String("id", c.ids[i]), zap.Error(err))
			continue
		}
		deleted++
	}
	if deleted == 0 {
		// Only a write not yet sent: one on its way may say what an original
		// said before it, and taking it back would take that too.
		if back, err := w.TakeBack(saved); err != nil || !back {
			mg.log.Info("memory-merge: no original could go, and the consolidated fact stays beside them",
				zap.String("id", saved.ID), zap.Error(err))
		}
	}
	return deleted
}

func (mg *Merger) setCarry(left []cluster) {
	mg.mu.Lock()
	defer mg.mu.Unlock()
	mg.carry = append([]cluster(nil), left...)
}

func (mg *Merger) takeCarry() []cluster {
	mg.mu.Lock()
	defer mg.mu.Unlock()
	c := mg.carry
	mg.carry = nil
	return c
}

// stillAsPlanned keeps the carried clusters whose entries all still say what
// the model read. One that changed since — corrected, forgotten, merged by
// something else — is dropped rather than applied to what is there now.
func stillAsPlanned(carried []cluster, entries []store.StoredMemoryEntry, log *zap.Logger) []cluster {
	now := make(map[string]string, len(entries))
	for _, e := range entries {
		now[e.ID] = e.Content
	}
	var out []cluster
	for _, c := range carried {
		changed := false
		for _, id := range c.ids {
			if text, ok := now[id]; !ok || text != c.was[id] {
				changed = true
				break
			}
		}
		if changed {
			log.Info("memory-merge: dropping a planned cluster whose entries changed since",
				zap.String("fact", oneLine(c.fact, 60)))
			continue
		}
		out = append(out, c)
	}
	return out
}

func normalizeImportance(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical":
		return "critical"
	case "high":
		return "high"
	case "low":
		return "low"
	default:
		return "medium"
	}
}

func importanceToInt(s string) int {
	switch s {
	case "critical":
		return 4
	case "high":
		return 3
	case "low":
		return 1
	default:
		return 2
	}
}

func oneLine(s string, n int) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func extractJSONObject(s string) string {
	i := strings.IndexByte(s, '{')
	j := strings.LastIndexByte(s, '}')
	if i >= 0 && j > i {
		return s[i : j+1]
	}
	return ""
}

// listEntries reads the memory this instance actually uses: at most limit
// entries, or all of them for 0.
func (mg *Merger) listEntries(ctx context.Context, limit int) ([]store.StoredMemoryEntry, error) {
	if mg.mem == nil {
		return nil, errors.New("no memory to merge")
	}
	entries, err := mg.mem.As(memory.TheOperator).AsStored(ctx, limit)
	if err != nil {
		return nil, fmt.Errorf("list entries: %w", err)
	}
	ids, texts := make([]string, len(entries)), make([]string, len(entries))
	for i, e := range entries {
		ids[i], texts[i] = e.ID, e.Content
	}
	held, err := mg.mem.HeldFromMerge(ids, texts)
	if err != nil {
		return nil, fmt.Errorf("what is no longer so: %w", err)
	}
	out := entries[:0:0]
	for i, e := range entries {
		if !held[i] { // new words would not say that it ended
			out = append(out, e)
		}
	}
	return out, nil
}

// subjectKey is the stable subject a memory is about, used to cluster
// near-duplicates that the store filed under different folders.
//
// The path's filename carries it: "facts/decisions/shravan.md" and
// "facts/people/shravan-kumar-scripting-collab-dropped-aug-11-d7f18387.md" are
// both about "shravan". The hash suffix and a leading date are stripped, and
// the first two meaningful slug tokens are kept — enough to bind a person or
// project together without merging two different ones.
//
// A note in a folder, facts/<type>/<subject>/<kind>.md (a person's folder), is
// keyed by its folder: every profile.md is about somebody else, so the file
// name tells nothing, and two people must never be compared by their kind.
func subjectKey(e store.StoredMemoryEntry) string {
	if dir, ok := folderOf(e.ID); ok {
		return dir
	}
	base := e.ID
	if i := strings.LastIndexByte(base, '/'); i >= 0 {
		base = base[i+1:]
	}
	if i := strings.IndexByte(base, '#'); i >= 0 {
		base = base[:i] // drop a section slug
	}
	base = strings.TrimSuffix(base, ".md")
	// Drop a trailing 8-hex content hash.
	if i := strings.LastIndexByte(base, '-'); i >= 0 && isHex(base[i+1:]) {
		base = base[:i]
	}
	toks := strings.Split(base, "-")
	// Drop a leading ISO date (2026-08-13-...).
	for len(toks) > 0 && isNumericTok(toks[0]) {
		toks = toks[1:]
	}
	// The FIRST token only. Two tokens split the very clusters this exists to
	// gather: "shravan-kumar", "shravan-nalacharla" and "shravan-scripting" are
	// one person filed three ways. A broad key is safe because the model still
	// reads each entry and merges only what it judges duplicate or superseded —
	// clustering decides what gets COMPARED, not what gets combined.
	key := ""
	if len(toks) > 0 {
		key = toks[0]
	}
	if key == "" {
		// No usable filename: fall back to the leading words of the content, so
		// the entry still clusters with its own wording-twins rather than
		// becoming a singleton.
		words := strings.Fields(strings.ToLower(oneLine(e.Content, 60)))
		if len(words) > 2 {
			words = words[:2]
		}
		key = strings.Join(words, "-")
	}
	return key
}

// folderOf is the folder a path of a folder of notes is in: facts/<type>/<name>
// for facts/<type>/<name>/<file>.md (a section of one too).
func folderOf(path string) (string, bool) {
	file, _, _ := strings.Cut(path, "#")
	parts := strings.Split(file, "/")
	if len(parts) != 4 || parts[0] != "facts" || parts[1] == "" || parts[2] == "" || !strings.HasSuffix(parts[3], ".md") {
		return "", false
	}
	return strings.Join(parts[:3], "/"), true
}

// kindFile is where a merged fact of a person's folder goes: the person, and
// the part most of what it replaces was filed in; an even split is facts, the
// folder's default, and with a rule of the operator's in it, it is a rule. Empty when the originals were not all in one folder.
func kindFile(ids []string) (person, part string) {
	counts := map[string]int{}
	for _, id := range ids {
		slug, p, ok := memory.PersonOfPath(id)
		if !ok || person != "" && slug != person {
			return "", ""
		}
		person = slug
		counts[p]++
	}
	if counts[memory.PartRules] > 0 {
		return person, memory.PartRules // others read every other file
	}
	best, tie := "", false
	for p, n := range counts {
		switch {
		case best == "" || n > counts[best]:
			best, tie = p, false
		case n == counts[best]:
			tie = true
		}
	}
	if tie {
		return person, memory.PartFacts
	}
	return person, best
}

// mergeable groups what may be merged by subject. Pinned facts are never
// merged, and neither is a loop's log: two runs that found the same thing are
// two runs, not a duplicate, and consolidating them rewrote the record at the
// cost of a forget and a write per line.
func mergeable(entries []store.StoredMemoryEntry) map[string][]store.StoredMemoryEntry {
	out := map[string][]store.StoredMemoryEntry{}
	for _, e := range entries {
		if e.Pinned || memory.IsLoopLogPath(e.ID) || memory.IsFactPath(e.ID) {
			continue
		}
		k := subjectKey(e)
		out[k] = append(out[k], e)
	}
	return out
}

func isHex(s string) bool {
	if len(s) < 6 {
		return false
	}
	for _, r := range s {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

func isNumericTok(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// modalCategory returns the category most of a cluster's entries carry, so a
// merged fact is filed where the subject already mostly lives.
func modalCategory(batch []store.StoredMemoryEntry) string {
	counts := map[string]int{}
	best, bestN := "context", 0
	for _, e := range batch {
		c := e.Category
		if c == "" || c == "facts" {
			continue // the coarse tier is no signal
		}
		counts[c]++
		if counts[c] > bestN {
			best, bestN = c, counts[c]
		}
	}
	return best
}

// subjectTag makes the subject key usable as the merged fact's first tag, so it
// re-clusters with its own kind on the next pass instead of scattering again.
func subjectTag(key string) string {
	if key == "" {
		return "merged"
	}
	return key
}
