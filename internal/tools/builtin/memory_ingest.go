package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/pkg/connectorkit"
)

// MemoryIngestTool lets the agent save important information to long-term
// memory with automatic deduplication against existing entries.
type MemoryIngestTool struct {
	Store     *store.Store
	MemoryMgr *memory.Manager // set per-agent at registration time
	AgentID   string

	// Scopes decides which namespace a fact belongs in — the acting member's
	// while helping somebody, the shared one otherwise. Nil falls back to
	// MemoryMgr, which is what a single-namespace install has always done.
	Scopes *memory.Scopes
}

// managerFor picks the namespace this write belongs in.
func (t *MemoryIngestTool) managerFor(ctx context.Context, input map[string]any) (*memory.Manager, string) {
	if t.Scopes == nil {
		return t.MemoryMgr, ""
	}
	// "org" is the deliberate act of filing something as company knowledge.
	// Anything else — including nothing — keeps it with the person, because a
	// private remark in the shared namespace is readable by every agent,
	// recipe and colleague and cannot be taken back.
	if scope, _ := input["scope"].(string); strings.EqualFold(strings.TrimSpace(scope), "org") {
		return t.Scopes.Global(), t.Scopes.GlobalNamespace()
	}
	m := t.Scopes.Write(ctx)
	return m, m.Namespace()
}

func (t *MemoryIngestTool) Manifest() tools.ToolManifest {
	m := tools.ToolManifest{
		Name: "memory.ingest", StartsNothing: true, NotesReads: true,
		Description: "Save durable information to long-term memory: facts about the operator, decisions, project state, preferences, people, commitments — anything worth recalling across conversations. Duplicates are detected automatically. Set 'importance' so it ranks correctly, 'pinned' for facts that must never be forgotten, and 'ttl_days' for facts that expire (e.g. a temporary plan).",
		Parameters: json.RawMessage(`{
			"type": "object",
			"properties": {
				"content": {"type": "string", "description": "The information to remember. Be specific, atomic, and self-contained (it will be read without conversation context)."},
				"category": {"type": "string", "description": "Category: 'user_info', 'project', 'decision', 'preference', 'context', 'task', 'relationship'"},
				"tags": {"type": "string", "description": "Comma-separated tags for organization (e.g., 'preferences,coding')"},
				"importance": {"type": "string", "description": "Priority: 'critical', 'high', 'medium', 'low' (default 'medium'). Drives recall ranking and what survives forgetting."},
				"pinned": {"type": "boolean", "description": "If true, this memory is never auto-forgotten and is always front-of-mind (use for core, enduring facts)."},
				"occurred_at": {"type": "string", "description": "Optional: when what this memory is about happened, if not just now — a date (2026-03-02) or RFC 3339 time. Lets it be found later by when it happened."},
				"date": {"type": "string", "description": "Optional: the date the fact is about, if not today: YYYY-MM-DD, or an RFC 3339 time. Use this or occurred_at, not both."},
				"source_channel": {"type": "string", "description": "Only with the operator's own token, for a fact filed from an old record: the channel it came from, such as whatsapp, slack or claude-code. Never give it in a conversation; where a fact came from is known then."},
				"source_chat": {"type": "string", "description": "With source_channel: the chat's id there, or the Claude session's."},
				"source_dir": {"type": "string", "description": "With source_channel claude-code: the session's directory, which says whose work it was."},
				"replaces": {"type": "string", "description": "Optional: the id of a memory this one takes the place of. That memory is removed only once this one is stored; use this rather than memory.forget after saving."},
				"ttl_days": {"type": "integer", "description": "Optional: auto-expire this memory after N days (use for time-bound facts like a temporary plan or deadline)."},
				"scope": {"type": "string", "enum": ["person", "org"], "description": "Who this fact belongs to. 'person' (the default) keeps it with whoever you are helping and nobody else can read it. Use 'org' ONLY for facts about the company itself — conventions, decisions, how things are done — which every agent and workflow should know. If in doubt, leave it: a company fact filed under a person is easy to move, a private remark filed for everyone is not."}
			},
			"required": ["content", "category"]
		}`),
	}
	if memory.HowtosFromEnv() {
		m = withHowto(m)
	}
	if memory.FactCheckFromEnv().AsksForRecords() {
		m = withRecord(m)
	}
	return m
}

func (t *MemoryIngestTool) Execute(ctx context.Context, input map[string]any) (tools.ToolResult, error) {
	content, _ := input["content"].(string)
	category, _ := input["category"].(string)
	tagsRaw, _ := input["tags"].(string)
	importance, _ := input["importance"].(string)
	pinned, _ := input["pinned"].(bool)

	if kind, _ := input["kind"].(string); memory.HowtosFromEnv() && strings.EqualFold(strings.TrimSpace(kind), memory.CategoryHowto) {
		return t.howto(ctx, input)
	}
	if content == "" {
		return tools.ErrorResult(fmt.Errorf("content is required")), nil
	}
	if category == "" {
		return tools.ErrorResult(fmt.Errorf("category is required")), nil
	}
	if importance == "" {
		importance = "medium"
	}

	// Optional TTL → expiry timestamp.
	var expiresAt *time.Time
	switch v := input["ttl_days"].(type) {
	case float64:
		if v > 0 {
			t := time.Now().AddDate(0, 0, int(v))
			expiresAt = &t
		}
	case int:
		if v > 0 {
			t := time.Now().AddDate(0, 0, v)
			expiresAt = &t
		}
	}

	// Parse tags.
	var tags []string
	if tagsRaw != "" {
		for _, tag := range strings.Split(tagsRaw, ",") {
			tag = strings.TrimSpace(tag)
			if tag != "" {
				tags = append(tags, tag)
			}
		}
	}
	tags = append(tags, category)

	// Taken from the turn, never from a tool argument, so recall can be scoped.
	// The member acted for is a tag only: over the API a caller can name one,
	// so it must not reach the source.
	// Only the operator's own token may give one: see given.
	src, about, err := t.given(ctx, input)
	if err != nil {
		return tools.ErrorResult(err), nil
	}
	person := src.Person
	if member := connectorkit.ActorFrom(ctx); member != "" {
		person = member
	}
	for _, tag := range []string{memory.PersonTag(person), memory.ChatTag(src.Chat)} {
		if tag != "" {
			tags = append(tags, tag)
		}
	}

	// Which namespace this fact belongs in, decided before anything else: the
	// dedup check below has to run against the SAME memory it will be written
	// to, or a fact already known about a person would be compared with the
	// company's memory and saved as new.
	mgr, scopeNS := t.managerFor(ctx, input)
	if mgr == nil {
		mgr = t.MemoryMgr
	}
	namespace := mgr.Namespace()
	_ = scopeNS

	// --- Deduplication check ---
	searchKey := content
	if len(searchKey) > 50 {
		searchKey = searchKey[:50]
	}

	// Searched through the memory manager, which asks whatever store is
	// actually holding memories.
	//
	// This used to query SQLite directly. Once GitLoom became the store that
	// was a check against a table nothing is written to any more: a new memory
	// could never dedup against another new one, while still matching a stale
	// legacy row — so the same fact could be saved twice AND a genuinely new
	// one silently dropped, which is both failure modes at once.
	//
	// Similar is not the same. A correction differs from what it corrects by a
	// word or two — a new email, a moved date — so skipping everything close
	// dropped every correction while reporting success. Only a fact that adds
	// nothing to one already held is skipped; a close one is saved, and the
	// agent told which memory it may replace.
	existingEntries := existingMemories(ctx, mgr, searchKey)
	var replaces *memory.MemoryEntry
	// A fact that takes another's place goes to Save, which says whether a
	// memory already says it and waits for that one: see SaveInPlaceOf.
	inPlaceOf, _ := input["replaces"].(string)
	if inPlaceOf = strings.TrimSpace(inPlaceOf); inPlaceOf != "" {
		existingEntries = nil
	}
	for i, e := range existingEntries {
		sim := wordOverlap(content, e.Content)
		if sim > 0.7 && addsNothing(content, e.Content) {
			excerpt := e.Content
			if len(excerpt) > 120 {
				excerpt = excerpt[:120] + "..."
			}
			sawMemory(ctx, mgr, e.ID)
			return tools.SuccessResult(fmt.Sprintf("Similar memory already exists: %q. Skipping.", excerpt)), nil
		}
		if sim > 0.7 && replaces == nil && e.ID != "" {
			replaces = &existingEntries[i]
		}
	}

	// Search pageindex nodes, which describe the local store: with a remote one
	// they stopped changing when it took over, and prove nothing.
	var existingNodes []store.PageIndexNode
	if !mgr.HasRemote() && inPlaceOf == "" {
		existingNodes, _ = mgr.As(memory.AskerFrom(ctx)).Nodes(memory.InTurn(ctx, nil), searchKey, 20)
	}
	for _, n := range existingNodes {
		sim := wordOverlap(content, n.SearchText)
		if sim > 0.7 && addsNothing(content, n.SearchText) {
			excerpt := n.SearchText
			if len(excerpt) > 120 {
				excerpt = excerpt[:120] + "..."
			}
			memory.Saw(ctx, memory.Source{})
			return tools.SuccessResult(fmt.Sprintf("Similar memory already exists: %q. Skipping.", excerpt)), nil
		}
	}

	// Check for partial matches — warn but still save.
	var partialWarning string
	for _, e := range existingEntries {
		sim := wordOverlap(content, e.Content)
		if sim >= 0.4 && sim <= 0.7 {
			excerpt := e.Content
			if len(excerpt) > 80 {
				excerpt = excerpt[:80] + "..."
			}
			sawMemory(ctx, mgr, e.ID)
			partialWarning = fmt.Sprintf(" (Note: partial match found with existing memory: %q, similarity=%.0f%%)", excerpt, sim*100)
			break
		}
	}

	// Write to memory. The [category][importance] prefix is kept for the human
	// -readable tree/markdown; the structured fields drive ranking & forgetting.
	formattedContent := fmt.Sprintf("[%s][%s] %s", category, importance, content)

	entry := memory.MemoryEntry{
		AgentID:    t.AgentID,
		Namespace:  namespace,
		Role:       "system",
		Content:    formattedContent,
		Tags:       tags,
		Category:   category,
		Importance: importanceToInt(importance),
		Pinned:     pinned,
		ExpiresAt:  expiresAt,
		OccurredAt: about.At, // the caller's word, else the triggering message's time
		DayOnly:    about.Day,
		Source:     src,
		Record:     recordGiven(input),
	}

	extra, noNote := partialWarning, ""
	if expiresAt != nil {
		note, err := mgr.AddNote(ctx, entry)
		if err == nil {
			return tools.SuccessResult(fmt.Sprintf("Noted until %s (%s): %s", expiresAt.Format("2006-01-02"), note.ID, truncateStr(content, 80))), nil
		}
		if !errors.Is(err, memory.ErrNotesOff) {
			noNote = fmt.Sprintf(" (a temporary note could not be kept: %v)", err)
		}
		// Then a memory, filed with KARMAX_MEMORY_RECONCILE where the store
		// ends it, and else as it always was.
		entry.EndsApart, _ = memory.ReconcileFromEnv()
	}

	var saved memory.Saved
	if inPlaceOf != "" {
		// Only a memory the caller can read gives way: the id is theirs to name.
		if sees, serr := mgr.As(memory.AskerFrom(ctx)).Sees(ctx, inPlaceOf); serr != nil {
			return tools.ErrorResult(fmt.Errorf("could not read memory %s to replace it, so nothing was saved: %w", inPlaceOf, serr)), nil
		} else if !sees {
			extra += fmt.Sprintf(" The memory %s stays: there is none by that id that you can see.", inPlaceOf)
			inPlaceOf = ""
		} else if may, merr := mgr.MayTakeAway(ctx, inPlaceOf); merr != nil {
			return tools.ErrorResult(fmt.Errorf("could not tell where memory %s is from, so nothing was saved: %w", inPlaceOf, merr)), nil
		} else if !may {
			extra += fmt.Sprintf(" The memory %s stays: it was not said in this chat alone, so only the operator may have it replaced.", inPlaceOf)
			inPlaceOf = ""
		}
	}
	if inPlaceOf != "" {
		var kept []error
		if saved, kept, err = mgr.SaveInPlaceOf(ctx, entry, inPlaceOf); err == nil {
			if kept[0] != nil {
				extra += fmt.Sprintf(" The memory %s stays: %v.", inPlaceOf, kept[0])
			} else {
				extra += fmt.Sprintf(" The memory %s goes once this one is stored.", inPlaceOf)
			}
		}
	} else {
		saved, err = mgr.Save(ctx, entry)
	}
	if err != nil {
		return tools.ErrorResult(fmt.Errorf("failed to write memory: %w", err)), nil
	}
	became := "saved"
	switch saved.State {
	case memory.SaveSame:
		memory.Saw(ctx, memory.Source{}) // the words of the older one
		return tools.SuccessResult(fmt.Sprintf("Memory already says this: %q. Nothing was added.%s", truncateStr(saved.Was, 120), extra)), nil
	case memory.SaveReplaced:
		memory.Saw(ctx, memory.Source{})
		extra += fmt.Sprintf(" It replaced: %q.", truncateStr(saved.Was, 120))
		replaces = nil
	case memory.SaveQueued:
		became = "queued"
		extra += fmt.Sprintf(" (id %s; it can already be recalled)", saved.ID)
	}
	if replaces != nil {
		sawMemory(ctx, mgr, replaces.ID)
		extra += fmt.Sprintf(" It is close to an existing memory %s: %q. If this replaces it, call memory.forget id=%s (next time, give replaces=<id> with the new fact: the old one then goes only once the new one is stored).",
			replaces.ID, truncateStr(stripTagPrefix(replaces.Content), 100), replaces.ID)
	}
	switch {
	case saved.ExpiryLost:
		extra += " The expiry was NOT kept: this is stored for good, so call memory.forget once it is over." + noNote
	case expiresAt != nil:
		extra += fmt.Sprintf(" (expires %s)", expiresAt.Format("2006-01-02")) + noNote
	}
	if pinned {
		extra += " (pinned)"
	}
	return tools.SuccessResult(fmt.Sprintf("Memory %s [%s/%s]: %s%s",
		became, category, importance, truncateStr(content, 80), extra)), nil
}

// addsNothing reports whether every word of a fact is already in another, so
// storing it would add nothing.
func addsNothing(fact, existing string) bool {
	have := wordSet(strings.ToLower(existing))
	for w := range wordSet(strings.ToLower(fact)) {
		if !have[w] {
			return false
		}
	}
	return true
}

// importanceToInt maps the importance label to its stored priority (1=low..4=critical).
func importanceToInt(s string) int {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical":
		return 4
	case "high":
		return 3
	case "low":
		return 1
	default:
		return 2 // medium
	}
}

// wordOverlap computes normalized Jaccard similarity on whitespace-split word sets.
func wordOverlap(a, b string) float64 {
	setA := wordSet(strings.ToLower(a))
	setB := wordSet(strings.ToLower(b))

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

func wordSet(s string) map[string]bool {
	set := make(map[string]bool)
	for _, w := range strings.Fields(s) {
		w = strings.Trim(w, ".,;:!?\"'()[]{}")
		if w != "" {
			set[w] = true
		}
	}
	return set
}

func truncateStr(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

// existingMemories returns what the store already holds near a query.
//
// Through the Manager rather than the database, so it consults whatever is
// actually holding memories — GitLoom when it is configured, SQLite when it is
// not. A dedup check pointed at the wrong store is worse than none: it drops
// new facts that match stale rows while letting real duplicates through.
func existingMemories(ctx context.Context, mgr *memory.Manager, query string) []memory.MemoryEntry {
	if mgr == nil {
		return nil
	}
	ctx = memory.InTurn(ctx, nil) // compared here, not shown to the turn
	found, err := mgr.Recall(ctx, memory.Query{Text: query, TopK: 20, Exact: true}, memory.AskerFrom(ctx))
	if err != nil {
		return nil
	}
	out := make([]memory.MemoryEntry, 0, len(found.Results))
	for _, r := range found.Results {
		if !r.AsOf.IsZero() {
			continue // an old copy is no reason to drop a fact
		}
		out = append(out, r.Entry)
	}
	return out
}

// sawMemory notes for the turn that it was told what the note at id says.
func sawMemory(ctx context.Context, mgr *memory.Manager, id string) {
	from, _ := mgr.SourceOfFactsIn(ctx, []string{id}) // unknown when it cannot be told
	memory.Saw(ctx, from)
}
