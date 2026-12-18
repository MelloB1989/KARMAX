package memory

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
)

// Translating a KARMAX memory into a GitLoom one.
//
// The two models disagree in a productive way. KARMAX stores a flat row with a
// category and an importance; GitLoom stores a markdown file whose DIRECTORY is
// the topic and whose frontmatter carries confidence, dates, retrieval cues and
// relationships. So the mapping is not a field-by-field copy — it is a
// promotion: category becomes a place in a tree, importance becomes confidence,
// and the tags KARMAX only ever filtered on become cues that get embedded.
//
// Shared by the live write path and the one-time migration on purpose: a
// migration that files memories differently from how the daemon will file them
// tomorrow produces two disjoint stores wearing one name.

// topicFor maps a KARMAX category onto a GitLoom tier and topic directory.
//
// The directories are the memory taxonomy: one file per subject under
// facts/people, facts/projects, facts/org, facts/decisions, the operator's own
// folder (SelfTopic) and facts/reference; standing rules under the rules tier;
// one file per meeting under incidents/meetings. Tasks land in
// incidents/<yyyy>/<mm> because that is what they are: time-bound, and the
// only tier GitLoom will ever expire. Anything else is facts/context, which
// the organiser (memory-organise, when switched on) refiles.
func topicFor(category string, when time.Time) string {
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "relationship", "people", "person":
		return "facts/people"
	case "project", "projects":
		return "facts/projects"
	case "org", "organisation", "organization", "team", "teams":
		return "facts/org"
	case "decision", "decisions":
		return "facts/decisions"
	case "preference", "preferences", "user_info", "self":
		return SelfTopic()
	case "rule", "rules":
		return "rules"
	case "reference":
		return "facts/reference"
	case "feedback":
		return "facts/feedback"
	case "meeting", "meetings":
		return "incidents/meetings"
	case "task":
		if when.IsZero() {
			when = time.Now()
		}
		return fmt.Sprintf("incidents/%04d/%02d", when.Year(), int(when.Month()))
	default:
		return "facts/context"
	}
}

// SelfTopic is where facts about the operator themselves (their accounts,
// machine, setup and own preferences) are filed: facts/operator, or the
// folder GITLOOM_SELF_TOPIC names ("facts/<name>"), for an install where
// "operator" means somebody else.
func SelfTopic() string {
	if t := strings.Trim(strings.TrimSpace(os.Getenv("GITLOOM_SELF_TOPIC")), "/"); selfTopicOK.MatchString(t) {
		return t
	}
	return "facts/operator"
}

// selfTopicOK is a folder SelfTopic may name: one level under facts/.
var selfTopicOK = regexp.MustCompile(`^facts/[a-z0-9]+(?:-[a-z0-9]+)*$`)

// confidenceFor turns KARMAX's 1–4 importance into GitLoom's [0,1] confidence.
// A pinned memory is one the operator asserted rather than one an extractor
// guessed, so it is certain regardless of the level it was filed at.
func confidenceFor(importance int, pinned bool) float64 {
	if pinned {
		return 1.0
	}
	switch {
	case importance <= 1:
		return 0.35
	case importance == 2:
		return 0.6
	case importance == 3:
		return 0.85
	default:
		return 1.0
	}
}

// prefixRe strips the "[relationship][high] " KARMAX stamps on its own content.
// Redundant once the category is a directory and the importance is a
// confidence, and actively harmful as body text: it is the first thing BM25
// sees and it is identical across hundreds of memories.
var prefixRe = regexp.MustCompile(`^\s*(\[[a-z_]+\]\s*)+`)

// nonSlug is everything that cannot appear in a path segment.
var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(s string) string {
	s = nonSlug.ReplaceAllString(strings.ToLower(s), "-")
	return strings.Trim(s, "-")
}

// leadingFiller are words a fact often opens with that say nothing about what
// it is about. Skipping them keeps "Quinn decided to drop the Shravan collab"
// and "Shravan collab dropped" under the same subject.
var leadingFiller = map[string]bool{
	"the": true, "a": true, "an": true, "on": true, "in": true, "at": true,
	"as": true, "of": true, "for": true, "to": true, "and": true, "is": true,
	"was": true, "quinn": true, "operator": true, "he": true, "his": true,
	"correction": true, "update": true, "note": true, "confirmed": true,
	"decided": true, "status": true, "pending": true, "critical": true,
	"drop": true, "dropped": true, "collaboration": true, "collab": true,
}

// genericTags are labels that describe the filing system rather than the
// subject, so they make useless slugs and useless cues.
var genericTags = map[string]bool{
	"relationship": true, "project": true, "task": true, "context": true,
	"decision": true, "preference": true, "user_info": true, "reference": true,
	"org": true, "rule": true, "rules": true, "meeting": true, "meetings": true, "self": true,
	"feedback": true, "memory": true, "reviewed": true,
	"people": true, "person": true, "projects": true, "decisions": true, "preferences": true,
	"high": true, "medium": true, "low": true, "critical": true,
	// Provenance, not subject: these say which loop wrote the memory, and 184
	// entries carry "loop" as their first tag. Treating it as the subject files
	// a quarter of the corpus under one name.
	"loop": true, "auto": true, "ingest": true, "summary": true, "digest": true,
}

// subjectOf picks what a memory is ABOUT, which becomes its filename.
//
// The first non-generic tag is the best signal KARMAX carries: its extractor
// consistently tags a memory with its subject first ("omar", "contoso",
// "fabrikam"). Failing that, the opening words of the body are used, which
// is nearly as good because the extractor writes subject-first prose.
func subjectOf(e MemoryEntry) string {
	for _, t := range e.Tags {
		t = strings.TrimSpace(t)
		if t == "" || genericTags[strings.ToLower(t)] {
			continue
		}
		if s := slugify(t); s != "" {
			return s
		}
	}
	// Falling back to the body, the SUBJECT is its opening noun phrase — not
	// the first six words. Six words is a sentence fragment, so every rewording
	// of one fact produced a different filename and therefore a different file:
	// "shravan-kumar-nalacharla-s-scripting-collaboration-was",
	// "shravan-collaboration-dropped-no-further-follow-up" and
	// "quinn-decided-to-drop-the-shravan" are one subject stored three times.
	// AppendSection exists to fold a new fact into the file that already holds
	// its subject, and it can only do that if the subject maps to a stable name.
	//
	// The first meaningful token, skipping filler. This is a heuristic and only
	// a FALLBACK — a fact that carries tags is filed by its first non-generic
	// tag, which the extractor sets to the subject and which is already stable.
	// It exists so an untagged fact still lands beside its own kind instead of
	// minting a file per sentence.
	body := prefixRe.ReplaceAllString(e.Content, "")
	words := make([]string, 0, 2)
	for _, w := range strings.Fields(body) {
		w = slugify(w)
		if w == "" || leadingFiller[w] {
			continue
		}
		words = append(words, w)
		if len(words) == 1 {
			break
		}
	}
	if s := slugify(strings.Join(words, "-")); s != "" {
		return s
	}
	return "memory"
}

// cuesFor builds the retrieval keys that get embedded for semantic search.
//
// This is the single highest-leverage part of the mapping. KARMAX's tags were
// only ever filter labels — never searched, never embedded. As cues they become
// the phrasings a later question is matched against, which is how a memory
// about "Omar Haddad" is found by someone asking "who runs delivery at Contoso".
func cuesFor(e MemoryEntry) []string {
	seen := map[string]bool{}
	var cues []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" || seen[strings.ToLower(s)] || len(cues) >= 5 {
			return
		}
		seen[strings.ToLower(s)] = true
		cues = append(cues, s)
	}
	for _, t := range e.Tags {
		if !genericTags[strings.ToLower(strings.TrimSpace(t))] {
			add(t)
		}
	}
	// The opening sentence is the extractor's own one-line statement of the
	// memory, which is close to how it would later be asked for.
	body := prefixRe.ReplaceAllString(e.Content, "")
	if i := strings.IndexAny(body, ".\n"); i > 12 {
		add(strings.TrimSpace(body[:i]))
	}
	return cues
}

// PathFor is the GitLoom path a KARMAX entry is filed at. Deterministic, so
// re-running a migration overwrites rather than duplicating.
//
// Two memories about the same subject deliberately return the SAME path: they
// belong in one file, as separate sections. See Merge.
//
// A task is filed in the month it happened, which is when it was written only
// for a live write: a backfill writes August's commitments in October.
func PathFor(e MemoryEntry, _ map[string]bool) string {
	if IsLoopLog(e) {
		when := EventTime(e)
		if when.IsZero() {
			when = time.Now()
		}
		return fmt.Sprintf("facts/context/%s/%s.md", logSubject(e), when.Format("2006-01"))
	}
	topic := topicFor(e.Category, EventTime(e))
	subject := subjectOf(e)
	if topic == "incidents/meetings" && !datedSlug.MatchString(subject) {
		// One file per meeting, named by its day: incidents/meetings/<yyyy-mm-dd>-<slug>.md.
		when := EventTime(e)
		if when.IsZero() {
			when = time.Now()
		}
		subject = when.Format("2006-01-02") + "-" + subject
	}
	return fmt.Sprintf("%s/%s.md", topic, subject)
}

// datedSlug is a subject that already starts with its day.
var datedSlug = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-`)

// CategoryLog is a loop's record of what it did, as opposed to a fact about
// the operator's world.
//
// A loop files a line on every run. Filed like a fact — everything about one
// subject in one document — a loop's record grew without end towards the
// store's request limit, past which nothing more could be written to it. A log
// is instead filed by month (facts/context/<loop>/<yyyy-mm>.md), and a month
// that fills continues in a new part, so no document of it grows past
// logDocCap. That is the policy for every loop, whatever it is called.
const CategoryLog = "log"

// LoopLog is the entry a loop files about one of its runs.
func LoopLog(loop, line string) MemoryEntry {
	return MemoryEntry{Role: "assistant", Content: line, Tags: []string{"loop", loop}, Category: CategoryLog}
}

// IsLoopLog reports an entry filed as a loop's record.
func IsLoopLog(e MemoryEntry) bool {
	return strings.EqualFold(strings.TrimSpace(e.Category), CategoryLog)
}

// logPathRe is the shape PathFor and logPart give a loop's log documents.
var logPathRe = regexp.MustCompile(`^facts/context/[a-z0-9-]+/\d{4}-\d{2}(-part-\d+)?\.md$`)

// IsLoopLogPath reports a path (or a section of one) in a loop's log. Readers
// looking for facts — what has gone stale, what duplicates what — use it to
// leave a loop's record alone: last month's log is not a fact gone stale.
func IsLoopLogPath(path string) bool {
	file, _, _ := strings.Cut(path, "#")
	return logPathRe.MatchString(file)
}

// logSubject is the loop a log entry belongs to: its first tag that is not
// the "loop" marker. Not subjectOf, which skips names that describe the filing
// system — and a loop is free to be called "summary".
func logSubject(e MemoryEntry) string {
	for _, t := range e.Tags {
		if s := slugify(t); s != "" && s != "loop" && s != CategoryLog {
			return s
		}
	}
	return subjectOf(e)
}

// logDocCap bounds one document of a loop's log. The store refuses a request
// over 256KB, and escaping can make a document's JSON well over its own size
// (an emoji is twelve bytes as \u escapes), so this leaves room.
var logDocCap = 96 << 10

// logPart is the path of part n of the log document at base: base itself,
// then <base>-part-2.md and on.
func logPart(base string, n int) string {
	if n <= 1 {
		return base
	}
	return fmt.Sprintf("%s-part-%d.md", strings.TrimSuffix(base, ".md"), n)
}

// sectionTitle names one entry's section within a merged file.
func sectionTitle(e MemoryEntry) string {
	body := strings.TrimSpace(prefixRe.ReplaceAllString(e.Content, ""))
	// The first clause is the extractor's own statement of the fact, which
	// makes a better header than a truncation at N characters would.
	cut := len(body)
	if i := strings.IndexAny(body, ".\n"); i > 0 && i < cut {
		cut = i
	}
	title := strings.TrimSpace(body[:cut])
	if len(title) > 90 {
		title = strings.TrimSpace(title[:90]) + "…"
	}
	if title == "" {
		title = "note"
	}
	// Headers cannot contain a newline and should not carry markdown that would
	// change the level.
	return strings.TrimLeft(strings.ReplaceAll(title, "\n", " "), "#> ")
}

// Merge folds every KARMAX entry that belongs to one subject into a single
// GitLoom memory whose ## headers are the individual facts.
//
// This is the difference between a dump and a migration. GitLoom indexes each
// header as its own addressable sub-node (path.md#slug), so one file per person
// or project — with a dated section per fact — gives retrieval something to
// point AT, and gives navigation a tree with real branches. Filing 685
// separate files instead, most of them hash-suffixed variants of the same
// forty subjects, would reproduce the flat pile the migration exists to leave.
//
// Entries must arrive oldest-first; sections are written in that order so a
// file reads as the history of its subject.
func Merge(path string, entries []MemoryEntry, related []string) gitloom.NewMemory {
	if len(entries) == 1 {
		return ToGitLoom(entries[0], path, related)
	}

	var (
		body    strings.Builder
		tags    []string
		cues    []string
		seenCue = map[string]bool{}
		conf    float64
		latest  time.Time
	)
	for _, e := range entries {
		title := sectionTitle(e)
		body.WriteString("## ")
		if !e.CreatedAt.IsZero() {
			body.WriteString(e.CreatedAt.Format("2006-01-02") + " — ")
		}
		body.WriteString(title + "\n\n")
		body.WriteString(strings.TrimSpace(prefixRe.ReplaceAllString(e.Content, "")))
		body.WriteString("\n\n")

		tags = unionTags(tags, append(append([]string{}, e.Tags...), e.Category))
		for _, c := range cuesFor(e) {
			k := strings.ToLower(c)
			if !seenCue[k] && len(cues) < 5 {
				seenCue[k] = true
				cues = append(cues, c)
			}
		}
		if c := confidenceFor(e.Importance, e.Pinned); c > conf {
			conf = c
		}
		if e.CreatedAt.After(latest) {
			latest = e.CreatedAt
		}
	}

	m := gitloom.NewMemory{
		Path: path, Content: strings.TrimSpace(body.String()),
		Tags: tags, Confidence: conf, Cues: cues, Related: related,
	}
	// The most recent fact dates the file: retrieval orders by recency, and a
	// subject the operator discussed yesterday should not rank as if the
	// conversation stopped in March because that is when the file was started.
	if !latest.IsZero() {
		m.OccurredAt = gitloom.At(latest)
	}
	return m
}

// AppendSection folds a new memory into the file that already holds its
// subject, rather than replacing it.
//
// A hosted write is a whole-file overwrite, so the live path cannot reuse the
// migration's merge: the first new fact about Contoso would delete the forty
// already filed there. This reads what is stored, appends the new material as
// another section, and unions the frontmatter — which is what keeps one file
// per subject growing instead of fragmenting into dated near-duplicates.
//
// existing may be empty. at dates the new header (none when zero) in loc (nil is UTC).
func AppendSection(existing string, incoming gitloom.NewMemory, at time.Time, loc *time.Location) gitloom.NewMemory {
	existing = strings.TrimSpace(existing)
	if existing == "" {
		return incoming
	}
	body := strings.TrimSpace(incoming.Content)
	if body == "" || strings.Contains(existing, body) {
		// Already recorded. Re-appending the same fact on every retry would
		// grow the file without adding anything to it.
		out := incoming
		out.Content = existing
		return out
	}

	var b strings.Builder
	b.WriteString(existing)
	b.WriteString("\n\n## ")
	if !at.IsZero() {
		if loc == nil {
			loc = time.UTC
		}
		b.WriteString(at.In(loc).Format("2006-01-02") + " — ")
	}
	title := body
	if i := strings.IndexAny(title, ".\n"); i > 0 {
		title = title[:i]
	}
	if len(title) > 90 {
		title = strings.TrimSpace(title[:90]) + "…"
	}
	b.WriteString(strings.TrimLeft(strings.ReplaceAll(title, "\n", " "), "#> "))
	b.WriteString("\n\n")
	b.WriteString(body)

	out := incoming
	out.Content = b.String()
	return out
}

func unionStrings(a, b []string, max int) []string {
	seen := map[string]bool{}
	out := make([]string, 0, max)
	for _, s := range append(append([]string{}, a...), b...) {
		k := strings.ToLower(strings.TrimSpace(s))
		if k == "" || seen[k] || len(out) >= max {
			continue
		}
		seen[k] = true
		out = append(out, s)
	}
	return out
}

// ToGitLoom converts one KARMAX entry into the memory GitLoom will store.
// related carries already-resolved GitLoom paths for this entry's links.
func ToGitLoom(e MemoryEntry, path string, related []string) gitloom.NewMemory {
	body := strings.TrimSpace(prefixRe.ReplaceAllString(e.Content, ""))

	tags := unionTags(nil, append(append([]string{}, e.Tags...), e.Category))

	m := gitloom.NewMemory{
		Path:       path,
		Content:    body,
		Tags:       tags,
		Confidence: confidenceFor(e.Importance, e.Pinned),
		Cues:       cuesFor(e),
		Related:    related,
	}
	if at := EventTime(e); !at.IsZero() {
		// When the memory is ABOUT. Without it a migration stamps six months
		// of history with today and every recency judgement is wrong.
		m.OccurredAt = gitloom.At(at)
	}
	// Only incidents can expire, and only they should: a task from March is
	// noise by August, while a fact about a person is not.
	if e.ExpiresAt != nil && strings.HasPrefix(path, "incidents/") {
		if d := time.Until(*e.ExpiresAt); d > 0 {
			m.TTL = fmt.Sprintf("%dd", int(d.Hours()/24)+1)
		}
	}
	return m
}

// EventTime is when a memory's subject happened, else when it was recorded.
func EventTime(e MemoryEntry) time.Time {
	if !e.OccurredAt.IsZero() {
		return e.OccurredAt
	}
	return e.CreatedAt
}
