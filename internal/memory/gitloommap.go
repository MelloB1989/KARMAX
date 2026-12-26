package memory

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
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
// Tasks land in incidents/ rather than facts/ because that is what they are:
// time-bound, and the only tier GitLoom will ever expire. Everything else is a
// standing fact about the operator's world.
func topicFor(category string, when time.Time) string {
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "relationship", "people", "person":
		return "facts/people"
	case "project", "projects":
		return "facts/projects"
	case "decision", "decisions":
		return "facts/decisions"
	case "preference", "preferences", "user_info":
		return "facts/operator"
	case "reference":
		return "facts/reference"
	case "feedback":
		return "facts/feedback"
	case "task":
		if when.IsZero() {
			when = time.Now()
		}
		return fmt.Sprintf("incidents/%04d/%02d", when.Year(), int(when.Month()))
	default:
		return "facts/context"
	}
}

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
	"feedback": true, "memory": true, "reviewed": true,
	"people": true, "person": true, "projects": true, "decisions": true, "preferences": true,
	"high": true, "medium": true, "low": true, "critical": true,
	// Provenance, not subject: these say which loop wrote the memory, and 184
	// entries carry "loop" as their first tag. Treating it as the subject files
	// a quarter of the corpus under one name.
	"loop": true, "auto": true, "ingest": true, "summary": true, "digest": true,
}

// saysWhoOrWhere reports a tag that says who a memory came from or in which
// chat: a filter for later questions, never what the memory is about.
func saysWhoOrWhere(tag string) bool {
	tag = strings.ToLower(strings.TrimSpace(tag))
	return strings.HasPrefix(tag, personPrefix) || strings.HasPrefix(tag, chatPrefix)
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
		if t == "" || genericTags[strings.ToLower(t)] || saysWhoOrWhere(t) {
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
	if e.Category == CategoryHowto && len(e.Cues) > 0 {
		return e.Cues // a how-to's cues are written for it, whole
	}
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
	for _, c := range e.Cues {
		add(c)
	}
	for _, t := range e.Tags {
		if !genericTags[strings.ToLower(strings.TrimSpace(t))] && !saysWhoOrWhere(t) {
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

// endsByDay reports a document of what ends on one day (MemoryEntry.EndsApart).
func endsByDay(path string) bool { return endsAsAWhole(path) && strings.Contains(path, "-until-") }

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
	if e.File != "" {
		return e.File
	}
	subject := subjectOf(e)
	if e.Person != "" {
		subject = e.Person
	}
	if e.EndsApart && e.ExpiresAt != nil {
		// GitLoom ends a document as a whole and only under incidents/, so
		// what shares one must share its last day.
		return fmt.Sprintf("%s/%s-until-%s.md", topicFor("task", EventTime(e)), subject, e.ExpiresAt.UTC().Format("2006-01-02"))
	}
	if e.Person != "" && !strings.HasPrefix(topicFor(e.Category, EventTime(e)), "incidents/") {
		return PersonPath(e.Person, e.Part)
	}
	return fmt.Sprintf("%s/%s.md", topicFor(e.Category, EventTime(e)), subject)
}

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
	return MemoryEntry{Role: "assistant", Content: line, Tags: []string{"loop", loop}, Category: CategoryLog, Source: Internal("loop:" + loop)}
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

	return addSection(existing, incoming, at, loc)
}

func addSection(existing string, incoming gitloom.NewMemory, at time.Time, loc *time.Location) gitloom.NewMemory {
	body := strings.TrimSpace(incoming.Content)
	incoming.Content = strings.TrimSpace(existing) + "\n\n## " + sectionHeader(body, at, loc) + "\n\n" + body
	return incoming
}

// saidWithin reports a document in whose text a fact from s is already found.
// For the operator any place will do. Others are told whole facts only, so
// within a longer one, which may be private, theirs would be withheld from
// the very people who said it.
func saidWithin(doc, body string, s Source) bool {
	if body = strings.TrimSpace(body); !strings.Contains(doc, body) {
		return false
	}
	if s.audience() == AudienceOperator && !s.whole {
		return true
	}
	have := hashesOf(textsOf(doc))
	return !slices.ContainsFunc(textsOf(body), func(t string) bool { return !have[factHash(t)] })
}

// partOf is the first document of the one that is its nth part.
func partOf(path string) (first string, n int) {
	if m := partRe.FindStringSubmatch(path); m != nil {
		if n, err := strconv.Atoi(m[2]); err == nil {
			return m[1] + ".md", n
		}
	}
	return path, 1
}

var partRe = regexp.MustCompile(`^(.*)-part-(\d+)\.md$`)

// sectionHeader is the header a fact gets in a document of several: its date
// (none when zero) in loc (nil is UTC), and its first sentence.
func sectionHeader(body string, at time.Time, loc *time.Location) string {
	date := ""
	if !at.IsZero() {
		if loc == nil {
			loc = time.UTC
		}
		if at.Equal(noon(at)) {
			loc = time.UTC // a day, which is the same everywhere
		}
		date = at.In(loc).Format("2006-01-02") + " — "
	}
	title := body
	if i := strings.IndexAny(title, ".\n"); i > 0 {
		title = title[:i]
	}
	if len(title) > 90 {
		title = strings.TrimSpace(title[:90]) + "…"
	}
	return date + strings.TrimLeft(strings.ReplaceAll(title, "\n", " "), "#> ")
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

	tags := unionTags(nil, slices.Concat(e.Tags, []string{e.Category}, e.Source.tags(), packTags(e)))

	m := gitloom.NewMemory{
		Path:       path,
		Content:    body,
		Tags:       tags,
		Confidence: confidenceFor(e.Importance, e.Pinned),
		Cues:       cuesFor(e),
		Related:    unionStrings(related, e.Related, 32),
	}
	if file, _, _ := strings.Cut(e.Supersedes, "#"); file != path {
		m.Supersedes = file
	}
	if at := EventTime(e); !at.IsZero() {
		// When the memory is ABOUT. Without it a migration stamps six months
		// of history with today and every recency judgement is wrong.
		m.OccurredAt = gitloom.At(at)
		if e.DayOnly && at.Equal(e.OccurredAt) {
			m.OccurredAt = gitloom.Day(at.UTC().Date())
		}
	}
	// Only incidents can expire, and only they should: a task from March is
	// noise by August, while a fact about a person is not.
	if e.ExpiresAt != nil && strings.HasPrefix(path, "incidents/") {
		m.TTL = ttlLeft(*e.ExpiresAt)
	} else if e.ForGood && endsAsAWhole(path) {
		m.TTL = forGood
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
