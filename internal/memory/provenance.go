package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Where each fact came from.
//
// GitLoom keeps one document per subject, and a subject is talked about in
// many chats, so who may be told a fact cannot be a property of its document.
// It is kept per fact, in memory_sources, under a hash of the fact's text. The
// document carries one audience tag for readers that only see tags; once its
// facts come from different places, that tag is the operator's.
//
// A fact with no row came from somewhere unrecorded and is the operator's
// only. That is also what is left if this database is lost.

func shortHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:16])
}

// docKey names a document in memory_sources and memory_history; a section's
// handle names its document.
func docKey(namespace, handle string) string {
	file, _, _ := strings.Cut(handle, "#")
	return shortHash(namespace, file)
}

// factHash is a fact's text without its spacing or the category prefix KARMAX
// puts on it.
func factHash(text string) string {
	return shortHash(strings.Join(strings.Fields(prefixRe.ReplaceAllString(text, "")), " "))
}

// docFact is one fact of a document: the opening text, which has no header,
// or a "## " section.
type docFact struct{ header, body string }

func (f docFact) text() string {
	if f.body == "" {
		return f.header
	}
	return f.body
}

func splitFacts(doc string) []docFact {
	var out []docFact
	header, body := "", []string{}
	flush := func() {
		if f := (docFact{header, strings.TrimSpace(strings.Join(body, "\n"))}); f != (docFact{}) {
			out = append(out, f)
		}
	}
	for _, l := range strings.Split(doc, "\n") {
		if strings.HasPrefix(l, "## ") {
			flush()
			header, body = strings.TrimSpace(strings.TrimPrefix(l, "## ")), nil
			continue
		}
		body = append(body, l)
	}
	flush()
	return out
}

func joinFacts(facts []docFact) string {
	parts := make([]string, 0, 2*len(facts))
	for _, f := range facts {
		if f.header != "" {
			parts = append(parts, "## "+f.header)
		}
		if f.body != "" {
			parts = append(parts, f.body)
		}
	}
	return strings.Join(parts, "\n\n")
}

// textsOf are a text's facts, as a document holding it would be split.
func textsOf(text string) []string {
	var out []string
	for _, f := range splitFacts(text) {
		out = append(out, f.text())
	}
	return out
}

func hashesOf(texts []string) map[string]bool {
	out := make(map[string]bool, len(texts))
	for _, t := range texts {
		out[factHash(t)] = true
	}
	return out
}

// removeFacts is doc without these facts, and whether any was there.
func removeFacts(doc string, was []string) (string, bool) {
	if len(was) == 0 {
		return doc, false
	}
	gone := hashesOf(was)
	facts := splitFacts(doc)
	kept := slices.DeleteFunc(slices.Clone(facts), func(f docFact) bool { return gone[factHash(f.text())] })
	if len(kept) == len(facts) {
		return doc, false
	}
	return joinFacts(kept), true
}

// replaceFacts puts body where the first of these facts stands and removes the
// rest; false when none is there.
func replaceFacts(doc string, was []string, body, header string) (string, bool) {
	gone := hashesOf(was)
	facts := splitFacts(doc)
	at := slices.IndexFunc(facts, func(f docFact) bool { return gone[factHash(f.text())] })
	if at < 0 {
		return doc, false
	}
	now := docFact{header, body}
	if facts[at].header == "" {
		now.header = ""
	}
	out := append(slices.Clone(facts[:at]), now)
	for _, f := range facts[at+1:] {
		if !gone[factHash(f.text())] {
			out = append(out, f)
		}
	}
	return joinFacts(out), true
}

const audiencePrefix = "aud:"

// audienceTag is an audience as a tag. A chat is hashed: its key can be longer
// than a tag may be, and case matters in it.
func audienceTag(audience string) string {
	switch audience {
	case "", AudienceOperator, AudienceBoundary:
		return audiencePrefix + firstNonEmpty(audience, AudienceOperator)
	}
	return audiencePrefix + "chat-" + shortHash(audience)[:16]
}

// settleAudience gives a document's tags the audience it has with a fact from
// s in it. existing are the tags of the document the fact joins, nil when the
// fact starts one. No tag means the operator's.
func settleAudience(tags []string, existing *gitloom.StoredMemory, s Source) []string {
	tag := audienceTag(s.audience())
	operators := audienceTag(AudienceOperator)
	if existing != nil {
		was := ""
		for _, t := range userTags(existing) {
			if strings.HasPrefix(t, audiencePrefix) {
				was = t
			}
		}
		switch {
		case was == tag:
		case was == "":
			tag = ""
		default:
			tag = operators
		}
	} else if tag == operators {
		tag = ""
	}
	tags = slices.DeleteFunc(slices.Clone(tags), func(t string) bool { return strings.HasPrefix(t, audiencePrefix) })
	if tag == "" {
		return tags
	}
	return unionTags(tags, []string{tag})
}

// tags are what a source adds to a memory so that it can be found by its work.
func (s Source) tags() []string {
	if s.Item == "" {
		return s.Refs
	}
	return append([]string{"work:" + s.Item}, s.Refs...)
}

// sourceRow is the record of one fact's source.
func (m *Manager) sourceRow(handle, text string, s Source, now time.Time) *store.MemorySourceRow {
	s.Audience = s.audience()
	raw, _ := json.Marshal(s)
	doc, fact := docKey(m.namespace, handle), factHash(text)
	return &store.MemorySourceRow{ID: shortHash(doc, fact, s.Audience, s.Boundary), Doc: doc, Fact: fact,
		Audience: s.Audience, Boundary: s.Boundary, Source: string(raw), At: now.UnixMilli()}
}

// recordSource keeps where a stored fact came from. A failure costs only that
// others may not be told the fact, so it does not fail the write.
func (m *Manager) recordSource(handle, text string, s Source) {
	if err := m.db.AddMemorySource(*m.sourceRow(handle, text, s, time.Now())); err != nil {
		m.log.Warn("memory: could not record where a fact came from; it stays the operator's only", zap.String("path", handle), zap.Error(err))
	}
}

// factSources are the recorded sources by document and fact.
type factSources map[string]map[string][]Source

func (m *Manager) factSources(handles []string) (factSources, error) {
	docs := make([]string, 0, len(handles))
	for _, h := range handles {
		docs = append(docs, docKey(m.namespace, h))
	}
	slices.Sort(docs)
	rows, err := m.db.MemorySources(slices.Compact(docs))
	if err != nil {
		return nil, err
	}
	out := factSources{}
	for _, r := range rows {
		var s Source
		if json.Unmarshal([]byte(r.Source), &s) != nil {
			continue
		}
		if out[r.Doc] == nil {
			out[r.Doc] = map[string][]Source{}
		}
		out[r.Doc][r.Fact] = append(out[r.Doc][r.Fact], s)
	}
	return out, nil
}

// SourceOfFacts is the source of a fact made from the memories at these
// handles, such as a merge of duplicates: what they share, for the narrowest
// of their audiences. Ask before the originals are forgotten.
func (m *Manager) SourceOfFacts(handles []string) Source {
	unknown := Source{Audience: AudienceOperator}
	known, err := m.factSources(handles)
	if err != nil || len(handles) == 0 {
		return unknown
	}
	var of []Source
	for _, h := range handles {
		if known[docKey(m.namespace, h)] == nil {
			return unknown
		}
		e, err := m.Load(context.Background(), h)
		if err != nil || e == nil {
			return unknown
		}
		for _, f := range splitFacts(e.Content) {
			got := known[docKey(m.namespace, h)][factHash(f.text())]
			if len(got) == 0 {
				return unknown
			}
			// Said in several places, it was given to each of them; what is made
			// from it may only go where all of its parts were.
			of = append(of, Narrowest(got...))
		}
	}
	return Narrowest(of...)
}
