package memory

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/bus"
)

// Whom a note is about is one answer: the fact check's register and the
// folders give the same person for the same note.
func TestPersonAndPlaceAgree(t *testing.T) {
	const zed, omar, group = "zed@s.whatsapp.net", "omar@s.whatsapp.net", "1@g.us"
	chat := func(id, person string) Source { return ChatSource("whatsapp", "", id, person, "", time.Now()) }
	read := func(id, writer string, operator bool) Source {
		s := chat(id, "")
		s.Writer, s.WriterOperator = writer, operator
		return s
	}
	space := ChatSource("gchat", "", "spaces/1", "", "", time.Now())
	space.Group = true
	for _, c := range []struct {
		where string
		src   Source
		name  string
		want  string // "" is nobody, or the operator, who has no folder
	}{
		{"unknown direct chat", read(zed, zed, false), "Omar", ""},
		{"unknown direct chat", read(zed, zed, false), "Omar bhai", ""},
		{"unknown direct chat", read(zed, zed, false), "Omar Haddad", "omar-haddad"},
		{"unknown direct chat", read(zed, zed, false), "Yara", ""}, // a full name of one word
		{"unknown direct chat, said", chat(zed, zed), "Omar", ""},
		{"unknown direct chat, said", chat(zed, zed), "Yara", ""},
		{"a chat that does not say who wrote", chat(zed, ""), "Omar", ""},
		{"known direct chat", read(omar, omar, false), "Omar", "omar-haddad"},
		{"known direct chat", read(omar, omar, false), "Yara", "yara"},
		{"known direct chat, said", chat(omar, omar), "Omar", "omar-haddad"},
		{"known direct chat, no writer", chat(omar, ""), "Omar", "omar-haddad"},
		{"group", read(group, "", false), "Omar", "omar-haddad"},
		{"group", read(group, "", false), "Yara", ""},
		{"group", read(group, "", false), "Omar Haddad", "omar-haddad"},
		{"group, said by a stranger", chat(group, zed), "Omar", "omar-haddad"},
		{"group, said by somebody known", chat(group, omar), "Yara", "yara"},
		{"a space", space, "Omar", "omar-haddad"},
		{"operator alone, to a stranger", read(zed, "", true), "Omar", "omar-haddad"},
		{"operator alone, to a stranger", read(zed, "", true), "Yara", "yara"},
		{"operator alone, to a stranger", read(zed, "", true), "Quinn", ""},
		{"operator alone, in a group", read(group, "", true), "Omar", "omar-haddad"},
		{"the operator's own", Internal("t"), "Omar", "omar-haddad"},
	} {
		for _, cat := range []string{"relationship", "context", "project"} {
			r := newPeopleRig(t, PeopleDirsOn)
			r.person("omar", "Omar Haddad", nil, "whatsapp:"+omar)
			r.alias("omar", "Omar")
			r.person("yara", "Yara", nil, "whatsapp:yara@s.whatsapp.net")
			reg := &StoreSubjects{DB: r.db, People: StoreRegister{DB: r.db}, Operator: []string{"Quinn"}}
			r.f.UseSubjects(reg)
			e := MemoryEntry{Content: c.name + " is moving to Delhi in May.", Category: cat, Tags: []string{c.name}, Source: c.src}
			person, _ := reg.Person(e, c.name)
			placed := e
			var folder string
			if got := r.m.peopleDirs().place(&placed); len(got) > 0 {
				folder = got[0].Slug
			}
			if person != c.want || folder != c.want {
				t.Errorf("%s, %q (%s): the register says %q, the folder is %q; want %q", c.where, c.name, cat, person, folder, c.want)
			}
		}
	}
}

// What the operator alone wrote to a stranger who may have their first name.
func TestTheOperatorsNameInWhatTheyWroteAlone(t *testing.T) {
	_, reg := subjectStore(t)
	reg.Operator = []string{"Quinn", "Quinn Harper", "15550009999"}
	src := ChatSource("whatsapp", "", "zed@s.whatsapp.net", "", "", time.Now())
	src.WriterOperator = true
	own := ChatSource("whatsapp", "", "15550009999@s.whatsapp.net", "", "", time.Now())
	own.WriterOperator = true
	for _, c := range []struct {
		src        Source
		name, text string
		want       bool
	}{
		{src, "Quinn", "Quinn moves in May.", false},
		{src, "Quinn ji", "Quinn ji moves in May.", false},
		{src, "Quinn", "I met Quinn in May.", false},
		{src, "Quinn", "I am moving in May.", true},
		{src, "Quinn", "The operator (Quinn) moves in May.", true},
		{src, "Quinn", "Quinn Harper moves in May.", true},
		{src, "Quinn Harper", "Quinn moves in May.", true},
		{src, "operator", "Moves in May.", true},
		{own, "Quinn", "Quinn moves in May.", true},
	} {
		slug, ok := reg.Person(MemoryEntry{Content: c.text, Category: "relationship", Source: c.src}, c.name)
		if got := ok && slug == "operator"; got != c.want {
			t.Errorf("%q in %q: the operator %v, want %v", c.name, c.text, got, c.want)
		}
	}
}

// A known name that names nobody where it was said is not listed as nobody's,
// and gives nobody a folder.
func TestAStrangersOneWordNameIsNotCounted(t *testing.T) {
	for _, mode := range []PeopleDirsMode{PeopleDirsShadow, PeopleDirsOn} {
		r := newPeopleRig(t, mode)
		id := r.person("omar", "Omar Haddad", nil, "whatsapp:omar@s.whatsapp.net")
		r.alias("omar", "Omar")
		r.save(fromChat(about("Omar", "Omar is moving."), "whatsapp", "zed@s.whatsapp.net"))
		if got, err := r.db.UnresolvedNames(); err != nil || len(got) != 0 {
			t.Errorf("listed %+v, %v", got, err)
		}
		if slug, has, err := r.db.PersonSlug(id); err != nil || has {
			t.Errorf("given the folder %q, %v", slug, err)
		}
	}
}

// With the folders off nothing asks whom a name means: a note goes where it
// went, whatever its source says of the chat, and nothing is counted. In shadow
// it goes there too.
func TestWhoAChatIsWithChangesNothingWhenOff(t *testing.T) {
	for _, mode := range []PeopleDirsMode{PeopleDirsOff, PeopleDirsShadow} {
		for _, name := range []string{"Omar", "Quinn"} {
			var paths []string
			for _, says := range []bool{false, true} {
				r := newPeopleRig(t, mode)
				r.person("omar", "Omar Haddad", nil, "whatsapp:omar@s.whatsapp.net")
				r.alias("omar", "Omar")
				e := about(name, name+" is moving to Delhi in May.")
				e.Source = ChatSource("whatsapp", "", "zed@s.whatsapp.net", "", "", time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
				if says {
					e.Source.Writer, e.Source.WriterOperator, e.Source.Group = "zed@s.whatsapp.net", true, true
				}
				paths = append(paths, r.save(e))
				if got, err := r.db.UnresolvedNames(); err != nil || mode == PeopleDirsOff && len(got) != 0 {
					t.Errorf("%v: listed %+v, %v", mode, got, err)
				}
			}
			if paths[0] != paths[1] || strings.HasPrefix(paths[0], "facts/people/omar-haddad/") {
				t.Errorf("%v, %s: filed at %v", mode, name, paths)
			}
		}
	}
}

// The record keeps it for the list of 'memory open' alone; read back, it is no Group.
func TestAGroupIsSaidByTheEventAndStoredForTheListAlone(t *testing.T) {
	for audience, want := range map[string]bool{"group": true, "dm": false, "": false} {
		s := SourceOf(bus.Event{Kind: bus.EventCommsMessage, Payload: map[string]any{
			"channel_type": "slack", "channel_id": "C1", "sender_id": "U1", "audience": audience}})
		if s.Group != want {
			t.Errorf("audience %q: group %v", audience, s.Group)
		}
		raw, err := json.Marshal(s)
		if err != nil || strings.Contains(string(raw), `"group":true`) != want {
			t.Errorf("stored as %s, %v", raw, err)
		}
		var back Source
		if err := json.Unmarshal(raw, &back); err != nil || back.Group || back.InGroup != want {
			t.Errorf("read back as %+v, %v", back, err)
		}
	}
}
