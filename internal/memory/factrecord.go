package memory

// Structured facts (docs/STRUCTURED-FACTS.md): every memory as one record of
// GitLoom's record line — subject, kind, field, valid, said, src, aud,
// boundary — so that GitLoom can check it before it is saved. This file
// builds the record from what a write carries; factcheck.go asks the check.

import (
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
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
	// FactCheckFields: as shadow, and the prompts and memory.ingest also ask
	// for what a record says (AsksForRecords), so what is saved may differ.
	FactCheckFields
	// FactCheckOn: the check decides. Until the save order is built it runs
	// as FactCheckFields.
	FactCheckOn
)

// FactCheckFromEnv is KARMAX_MEMORY_FACTCHECK: shadow, fields or on, anything else is
// off.
func FactCheckFromEnv() FactCheckMode {
	switch switches.Level("KARMAX_MEMORY_FACTCHECK") {
	case "shadow":
		return FactCheckShadow
	case "fields":
		return FactCheckFields
	case "on":
		return FactCheckOn
	}
	return FactCheckOff
}

// AsksForRecords reports whether models are asked for a record's subject type,
// kind and field. In shadow they are not: a longer prompt can change what is
// saved.
func (m FactCheckMode) AsksForRecords() bool { return m >= FactCheckFields }

// Subject types and kinds, as GitLoom's record line has them
// (internal/facts/record.go there).
const (
	SubjectPerson  = "person"
	SubjectProject = "project"
	SubjectCompany = "company"
	SubjectTopic   = "topic"
)

// SubjectGroup is a group's type in the register. GitLoom has no such type of
// subject, so a group's record goes as topic:group-<slug>.
const SubjectGroup = "group"

// factKinds are the kinds a record can be.
var factKinds = []string{"profile", "trait", "preference", "fact", "rule", "decision", "event", "state"}

// SubjectRegister knows the one slug of each person, project, company, group
// and topic.
type SubjectRegister interface {
	// Slug is the slug a name has as a subject of type typ. ok is false when
	// the name is nobody known, or more than one: a slug is never guessed.
	Slug(typ, name string) (slug string, ok bool)
	// Person is the slug of the one person a write is about, as their folder
	// is found (peopledirs.go): by name, told apart by the chat it came from.
	// name is empty when the write names nothing.
	Person(e MemoryEntry, name string) (slug string, ok bool)
	// Unresolved counts a name that is no known subject, and where its note
	// goes. typ is the type its writer or its category points to, or else
	// SubjectTopic.
	Unresolved(typ, name, path string, at time.Time)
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
	// Type is a known subject's type in the register, and Unresolved the name
	// of one the register does not know, or knows more than one of.
	Type, Unresolved string
}

// recordOf is the record a write is: what its writer said of it, and the rest
// by rule. No model is asked here.
// reg may be nil, and then every subject is a topic.
func recordOf(e MemoryEntry, reg SubjectRegister) FactRecord {
	r := FactRecord{
		Kind:     firstNonEmpty(e.Record.Kind, recordKind(e)),
		Field:    e.Record.Field,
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
	r.Subject, r.Type, r.Unresolved = subjectFor(e, reg)
	r.Known = r.Type != ""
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
// topic of its own words. The name is the one its writer gave, or else the
// first tag that is about something
// (as subjectOf picks it); a person: tag says who said it, not who it is
// about, so it counts only for a write that names nothing, as for its folder.
// Two types knowing the name settle on the one the category points to, or else
// on none; a topic is asked for last. It returns the type of a known subject,
// or else the name that is none.
func subjectFor(e MemoryEntry, reg SubjectRegister) (subject, known, unresolved string) {
	name := e.Record.Subject
	if store.AliasKey(name) == "" {
		name = ""
		for _, t := range e.Tags {
			t = strings.TrimSpace(t)
			if !genericTags[strings.ToLower(t)] && !saysWhoOrWhere(t) && !strings.Contains(t, ":") && store.AliasKey(t) != "" {
				name = t
				break
			}
		}
	}
	prefers := preferredType(e)
	if reg != nil && e.Person != "" {
		return SubjectPerson + ":" + store.PlainSlug(e.Person), SubjectPerson, "" // its folder is found already
	}
	if reg != nil && name == "" {
		if s, ok := reg.Person(e, ""); ok {
			return SubjectPerson + ":" + store.PlainSlug(s), SubjectPerson, ""
		}
	}
	if reg != nil && name != "" {
		var typ, slug string
		hits := 0
		ask := func(t string) {
			s, ok := "", false
			if t == SubjectPerson {
				s, ok = reg.Person(e, name)
			} else {
				s, ok = reg.Slug(t, name)
			}
			if !ok {
				return
			}
			hits++
			if typ == "" || t == prefers {
				typ, slug = t, store.PlainSlug(s) // one given before slugs were plain is not
			}
		}
		for _, t := range []string{SubjectPerson, SubjectCompany, SubjectProject, SubjectGroup} {
			ask(t)
		}
		if hits == 0 {
			ask(SubjectTopic)
		}
		switch {
		case hits == 1 && typ == SubjectGroup:
			return SubjectTopic + ":group-" + slug, typ, ""
		case hits == 1 || hits > 1 && typ == prefers:
			return typ + ":" + slug, typ, ""
		default:
			unresolved = name
		}
	}
	words := ""
	if name != "" {
		words = store.PlainSlug(name)
	} else {
		words = subjectOf(e)
	}
	if words == "" {
		words = "general"
	}
	return SubjectTopic + ":" + clip(words, 60), "", unresolved
}

// preferredType is the subject type a write's writer gave, or else the one
// its category points to, if any.
func preferredType(e MemoryEntry) string {
	if e.Record.Type != "" {
		return e.Record.Type
	}
	switch strings.ToLower(strings.TrimSpace(e.Category)) {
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
