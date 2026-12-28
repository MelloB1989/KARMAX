package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/internal/store"
)

// Where it is known from that a note's chat is of several people. An older
// record does not say it, and whoever makes a list may.
const (
	groupRecorded = "recorded with the note"
	groupByID     = "the chat's id"
	groupLater    = "a later note of the same chat"
	groupBefore   = "said when the note was opened before"
	groupSaid     = "said by who made the list (--groups)"
)

// knownGroups are chats known to be of several people, by WholeChat, each with
// where that is from.
type knownGroups map[string]string

type groupsKey struct{}

// withGroups is ctx for closedToAll with what is known beside the records.
func withGroups(ctx context.Context, g knownGroups) context.Context {
	return context.WithValue(ctx, groupsKey{}, g)
}

// why says where it is from that the chat of s is a group's, "" when that is
// not known. What was said by a person alone with KARMAX is never a group's.
func (g knownGroups) why(s Source) string {
	switch {
	case s.Direct:
		return ""
	case s.inGroup():
		return groupRecorded
	case s.several():
		return groupByID
	case s.Conversation == "":
		return ""
	}
	return g[s.WholeChat()]
}

// groupsKnown are the groups that the store's own records name, and those that
// whoever makes or opens a list says are groups: conversations as a source has
// them. One of these that the store knows for a direct chat's is an error.
func (m *Manager) groupsKnown(said []string) (knownGroups, error) {
	rows, err := m.db.MemorySourcesBefore(m.namespace, math.MaxInt64)
	if err != nil {
		return nil, err
	}
	out, alone := knownGroups{}, map[string]bool{}
	for _, c := range said {
		c = strings.TrimSpace(c)
		channel, id, ok := strings.Cut(strings.TrimPrefix(c, "conv:"), ":")
		if !ok || channel == "" || id == "" || !strings.HasPrefix(c, "conv:") || strings.ContainsAny(c, " \t\n") {
			return nil, fmt.Errorf("memory: %q is no conversation as a note's source has it, such as conv:gchat:<account>/spaces/<id>", c)
		}
		out[chatOf(c)] = groupSaid
	}
	for _, r := range rows {
		var s Source
		if json.Unmarshal([]byte(r.Source), &s) != nil || s.Conversation == "" {
			continue
		}
		chat := s.WholeChat()
		if s.Direct {
			alone[chat] = true
		} else if s.inGroup() {
			out[chat] = groupLater
		}
	}
	for chat := range alone {
		if out[chat] == groupSaid {
			return nil, fmt.Errorf("memory: %s is said to be a group, and the notes from it say that it is a direct chat", chat)
		}
		delete(out, chat)
	}
	return out, nil
}

// and is g with the groups that the basis of an open copy names.
func (g knownGroups) and(basis string) knownGroups {
	of := basisGroups(basis)
	for chat := range g {
		of[chat] = g[chat]
	}
	return of
}

// basisFor is the basis of a copy (store.MemoryCopy): that a person read it, and
// the chats of which it was known only from elsewhere that they are groups. The
// copy is judged by these for as long as it is open, and nothing else is.
func basisFor(read bool, chats []string) string {
	var out []string
	if read {
		out = append(out, store.CopyByReading)
	}
	for _, c := range chats {
		out = append(out, store.CopyOfGroup+c)
	}
	return strings.Join(out, " ")
}

func byReading(basis string) bool {
	return slices.Contains(strings.Fields(basis), store.CopyByReading)
}

func basisGroups(basis string) knownGroups {
	out := knownGroups{}
	for _, f := range strings.Fields(basis) {
		if chat, ok := strings.CutPrefix(f, store.CopyOfGroup); ok {
			out[chat] = groupBefore
		}
	}
	return out
}

// groupsOf says where it is from that the chats of these facts are groups, for
// the list, and which chats only g says it of.
func (m *Manager) groupsOf(ctx context.Context, id string, facts []string, g knownGroups) (from string, chats []string, err error) {
	at, _, err := m.stands(ctx, id)
	if err != nil {
		return "", nil, err
	}
	at, _, _ = strings.Cut(at, "#")
	known, err := m.sourcesOf([]string{docKey(m.namespace, at)})
	if err != nil {
		return "", nil, err
	}
	var whys []string
	for f, all := range known[docKey(m.namespace, at)] {
		if !slices.Contains(facts, f) {
			continue
		}
		for _, s := range all {
			why := g.why(s)
			if why != "" && !slices.Contains(whys, why) {
				whys = append(whys, why)
			}
			if chat := s.WholeChat(); why != "" && !s.inGroup() && !s.several() && !slices.Contains(chats, chat) {
				chats = append(chats, chat)
			}
		}
	}
	slices.Sort(whys)
	slices.Sort(chats)
	return strings.Join(whys, ", "), chats, nil
}

// openPart is one fact of a note.
type openPart struct{ hash, text string }

// partsOf are the facts of a note word for word, without their headers: whoever
// wrote a header may have taken it from another fact.
func partsOf(content string) []openPart {
	var out []openPart
	for _, t := range textsOf(prefixRe.ReplaceAllString(withoutLive(content), "")) {
		if p := (openPart{factHash(t), t}); openText(t) != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	return out
}
