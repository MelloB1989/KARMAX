package attention

import (
	"strconv"
	"strings"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/sources"
)

// subjectKeys are the Data keys that name what an event is about. A
// preference matches on whichever of them an event carries, so a source that
// names its subjects this way needs nothing here to be learned about.
var subjectKeys = []string{
	"subject", "project", "repo", "person", "from", "sender", "author",
	"channel", "space", "calendar", "resource", "alarm", "component", "service",
}

// personKeys are the subject keys that name a person who wrote.
var personKeys = []string{"sender", "from", "author", "person"}

// primaryOrder ranks the subject keys by how well each says who or what an
// item came from: a person, then the thing that fired, then where it was.
var primaryOrder = append(append([]string(nil), personKeys...),
	"alarm", "component", "service", "resource", "repo", "project", "calendar", "space", "channel", "subject")

// primaryKey is the subject key that names who or what an item came from.
func primaryKey(subjects map[string]string) string {
	for _, k := range primaryOrder {
		if strings.TrimSpace(subjects[k]) != "" {
			return k
		}
	}
	return ""
}

// ItemFromEvent is an event's turn as an attention item: what it was about,
// with its source's mark and its screening as evidence. Body and NeedsYou are
// the caller's, who knows what the turn did.
func ItemFromEvent(evt bus.Event) Item {
	it := Item{ID: "event:" + evt.ID, Source: string(evt.Kind), At: evt.Timestamp}
	if src, ok := sources.FromBusEvent(evt); ok {
		it.Source, it.Type = src.Source, src.Type
		it.At = src.At
		it.SourceUrgent = src.Urgent || src.Critical
		it.Critical = src.Critical
		it.ExpiresAt = src.Expires
		it.Condition, it.Clears = src.Condition, src.Clears
		it.Backlog = src.Backlog
		it.Title = src.Title
		if it.Title == "" {
			it.Title = oneLine(src.Summary, 160)
		}
		it.Subjects = subjectsOf(src.Data)
		if src.Account != "" {
			if it.Subjects == nil {
				it.Subjects = map[string]string{}
			}
			it.Subjects["account"] = src.Account
		}
		if src.Key != "" {
			it.Thread = src.Source + ":" + src.Key
		}
		// A person wrote: a reply would answer it, so silence after a page
		// about it says something.
		for _, k := range personKeys {
			if it.Subjects[k] != "" {
				it.Asks = true
			}
		}
	} else {
		for _, k := range []string{"title", "summary", "content", "message"} {
			if s, _ := evt.Payload[k].(string); strings.TrimSpace(s) != "" {
				it.Title = oneLine(s, 160)
				break
			}
		}
		if route, _ := evt.Payload["route"].(string); route != "" {
			it.Subjects = map[string]string{"route": route}
		}
	}
	if it.Title == "" {
		it.Title = string(evt.Kind)
	}
	if action := evt.Meta[bus.MetaReflexAction]; action != "" {
		it.Screened = true
		it.Escalate = action == "escalate"
		it.Urgency, _ = strconv.ParseFloat(evt.Meta[bus.MetaReflexUrgency], 64)
	}
	return it
}

// subjectsOf picks what an event is about out of its data: for each subject
// key, the readable name when there is one, else the value.
func subjectsOf(data map[string]any) map[string]string {
	out := map[string]string{}
	for _, k := range subjectKeys {
		for _, field := range []string{k + "_display_name", k + "_name", k} {
			if s, _ := data[field].(string); strings.TrimSpace(s) != "" {
				out[k] = strings.TrimSpace(s)
				break
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
