package memory

// Structured facts (docs/STRUCTURED-FACTS.md): every memory as one record of
// GitLoom's record line — subject, kind, field, valid, said, src, aud,
// boundary — so that GitLoom can check it before it is saved. This file
// builds the record from what a write carries; factcheck.go asks the check.

import (
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/switches"
)

// FactCheckMode is KARMAX_MEMORY_FACTCHECK.
type FactCheckMode int

const (
	// FactCheckOff: saves are as before, and GitLoom is not asked.
	FactCheckOff FactCheckMode = iota
	// FactCheckShadow: saves are as before; beside each, GitLoom's check is
	// asked and its verdict is counted against what the save did.
	FactCheckShadow
	// FactCheckOn: the check decides. Until the save order is built it runs
	// as FactCheckShadow.
	FactCheckOn
)

// FactCheckFromEnv is KARMAX_MEMORY_FACTCHECK: shadow or on, anything else is
// off.
func FactCheckFromEnv() FactCheckMode {
	switch switches.Level("KARMAX_MEMORY_FACTCHECK") {
	case "shadow":
		return FactCheckShadow
	case "on":
		return FactCheckOn
	}
	return FactCheckOff
}

// Subject types and kinds, as GitLoom's record line has them
// (internal/facts/record.go there).
const (
	SubjectPerson  = "person"
	SubjectProject = "project"
	SubjectCompany = "company"
	SubjectTopic   = "topic"
)

// factKinds are the kinds a record can be.
var factKinds = []string{"profile", "trait", "preference", "fact", "rule", "decision", "event", "state"}

// SubjectRegister knows the one slug of each person, project and company.
type SubjectRegister interface {
	// Slug is the slug a name has as a subject of type typ. ok is false when
	// the name is nobody known, or more than one: a slug is never guessed.
	Slug(typ, name string) (slug string, ok bool)
}

// FactRecord is a memory as one record, before it is checked.
type FactRecord struct {
	Subject  string // type:slug
	Kind     string
	Field    string
	Value    string
	Text     string
	Valid    string // from..to, as in a record line
	Said     string // YYYY-MM-DD
	Src      string
	Aud      string
	Boundary string
	// Known says the subject is one the register knows; otherwise it is a
	// topic made of the subject's own words.
	Known bool
}

// recordOf is the record a write is, by rule alone: no model is asked here.
// reg may be nil, and then every subject is a topic.
func recordOf(e MemoryEntry, reg SubjectRegister) FactRecord {
	r := FactRecord{
		Kind:     recordKind(e),
		Text:     strings.TrimSpace(prefixRe.ReplaceAllString(e.Content, "")),
		Said:     recordDay(firstTime(e.Source.At, e.OccurredAt, e.CreatedAt)),
		Src:      srcOf(e.Source),
		Aud:      strings.TrimPrefix(audienceTag(e.Source.audience()), audiencePrefix),
		Boundary: e.Source.Boundary,
	}
	switch {
	case e.ExpiresAt != nil && r.Kind == "event" && !e.OccurredAt.IsZero():
		r.Valid = recordDay(e.OccurredAt) + ".." + recordDay(*e.ExpiresAt)
	case e.ExpiresAt != nil:
		r.Valid = ".." + recordDay(*e.ExpiresAt)
	case r.Kind == "event" && !e.OccurredAt.IsZero():
		r.Valid = recordDay(e.OccurredAt)
	}
	r.Subject, r.Known = subjectFor(e, reg)
	return r
}

// recordKind is a write's kind from its category.
func recordKind(e MemoryEntry) string {
	switch strings.ToLower(strings.TrimSpace(e.Category)) {
	case "preference", "preferences", "user_info":
		return "preference"
	case "feedback", "rule", "rules":
		return "rule"
	case "relationship", "people", "person":
		return "profile"
	case "decision", "decisions":
		return "decision"
	case "task":
		return "event"
	}
	return "fact"
}

// subjectFor resolves what a write is about to one known subject, or else a
// topic of its own words. The name is the first tag that is about something
// (as subjectOf picks it); a person: tag says who said it, not who it is
// about, so it is not used. Two types knowing the name settle on the one the
// category points to, or else on none.
func subjectFor(e MemoryEntry, reg SubjectRegister) (string, bool) {
	name := ""
	for _, t := range e.Tags {
		t = strings.TrimSpace(t)
		if t != "" && !genericTags[strings.ToLower(t)] && !saysWhoOrWhere(t) && !strings.Contains(t, ":") && slugify(t) != "" {
			name = t
			break
		}
	}
	if name != "" && reg != nil {
		var typ, slug string
		hits := 0
		for _, t := range []string{SubjectPerson, SubjectCompany, SubjectProject} {
			s, ok := reg.Slug(t, name)
			if !ok || slugify(s) != s {
				continue
			}
			hits++
			if typ == "" || t == preferredType(e.Category) {
				typ, slug = t, s
			}
		}
		if hits == 1 || hits > 1 && typ == preferredType(e.Category) {
			return typ + ":" + slug, true
		}
	}
	words := slugify(name)
	if words == "" {
		words = subjectOf(e)
	}
	if words == "" {
		words = "general"
	}
	return SubjectTopic + ":" + clip(words, 60), false
}

// preferredType is the subject type a category points to, if any.
func preferredType(category string) string {
	switch strings.ToLower(strings.TrimSpace(category)) {
	case "relationship", "people", "person":
		return SubjectPerson
	case "project", "projects":
		return SubjectProject
	}
	return ""
}

// srcOf names where a write came from, without what was said.
func srcOf(s Source) string {
	where := firstNonEmpty(s.Conversation, s.Chat, s.MessageID)
	switch {
	case s.Channel == "" && where == "":
		return ""
	case where == "":
		return s.Channel
	}
	return firstNonEmpty(s.Channel, "unknown") + ":" + where
}

func recordDay(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format(time.DateOnly)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.TrimRight(s[:n], "-")
}
