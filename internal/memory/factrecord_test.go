package memory

import (
	"path/filepath"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/store"
)

// fakeSubjects is a register of slugs by type and name.
type fakeSubjects map[string]string

func (f fakeSubjects) Slug(typ, name string) (string, bool) {
	s, ok := f[typ+"|"+name]
	return s, ok
}

func (f fakeSubjects) Person(_ MemoryEntry, name string) (string, bool) {
	return f.Slug(SubjectPerson, name)
}

func (fakeSubjects) Unresolved(string, string, string, time.Time) {}

func TestFactRecordOfEntry(t *testing.T) {
	at := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	until := time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)
	reg := fakeSubjects{
		"person|Ram Kumar": "ram-kumar",
		"company|Acme":     "acme",
		"project|Acme":     "acme-site",
		"person|Both":      "both",
		"company|Both":     "both-co",
		"person|Bad":       "Not A Slug",
	}
	chat := Source{Channel: "whatsapp", Conversation: "acct/123", Audience: "chat:123", Boundary: "work", At: at}
	cases := []struct {
		name string
		e    MemoryEntry
		reg  SubjectRegister
		want FactRecord
	}{
		{
			name: "a person the register knows, from a chat",
			e:    MemoryEntry{Content: "[relationship][high] Ram Kumar works at Acme", Category: "relationship", Tags: []string{"Ram Kumar", "relationship"}, Source: chat},
			reg:  reg,
			want: FactRecord{Subject: "person:ram-kumar", Kind: "profile", Text: "Ram Kumar works at Acme", Said: "2026-03-04",
				Src: "whatsapp:acct/123", Aud: "chat-" + shortHash("chat:123")[:16], Boundary: "work", Known: true, Type: "person"},
		},
		{
			name: "a name two types know goes to the one the category points to",
			e:    MemoryEntry{Content: "the site ships in May", Category: "project", Tags: []string{"Acme"}, Source: Internal("loop:x")},
			reg:  reg,
			want: FactRecord{Subject: "project:acme-site", Kind: "fact", Text: "the site ships in May", Src: "loop:x", Aud: "operator", Known: true, Type: "project"},
		},
		{
			name: "two types and no category to choose: nobody, a topic",
			e:    MemoryEntry{Content: "Both is fine", Category: "context", Tags: []string{"Both"}},
			reg:  reg,
			want: FactRecord{Subject: "topic:both", Kind: "fact", Text: "Both is fine", Aud: "operator", Unresolved: "Both"},
		},
		{
			name: "a slug GitLoom would not take is made one it does",
			e:    MemoryEntry{Content: "x", Category: "people", Tags: []string{"Bad"}},
			reg:  reg,
			want: FactRecord{Subject: "person:not-a-slug", Kind: "profile", Text: "x", Aud: "operator", Known: true, Type: "person"},
		},
		{
			name: "no register: every subject is a topic; person: tags say who said it",
			e:    MemoryEntry{Content: "prefers tea", Category: "preference", Tags: []string{"person:ram-kumar", "Ram Kumar"}, OccurredAt: at},
			want: FactRecord{Subject: "topic:ram-kumar", Kind: "preference", Text: "prefers tea", Said: "2026-03-04", Aud: "operator"},
		},
		{
			name: "a dated task with an end is an event over a span",
			e:    MemoryEntry{Content: "on leave", Category: "task", Tags: []string{"leave"}, OccurredAt: at, ExpiresAt: &until, Source: Source{Audience: AudienceBoundary, Boundary: "home"}},
			want: FactRecord{Subject: "topic:leave", Kind: "event", Text: "on leave", Said: "2026-03-04", Valid: "2026-03-04..2026-05-01", Aud: "boundary", Boundary: "home"},
		},
		{
			name: "an end alone is an open start",
			e:    MemoryEntry{Content: "the code is 4411", Category: "feedback", Tags: []string{"door code"}, ExpiresAt: &until},
			want: FactRecord{Subject: "topic:door-code", Kind: "rule", Text: "the code is 4411", Valid: "..2026-05-01", Aud: "operator"},
		},
		{
			name: "no tags: the subject is taken from the words",
			e:    MemoryEntry{Content: "decided to move the office", Category: "decision"},
			want: FactRecord{Subject: "topic:" + subjectOf(MemoryEntry{Content: "decided to move the office", Category: "decision"}), Kind: "decision", Text: "decided to move the office", Aud: "operator"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := recordOf(c.e, c.reg); got != c.want {
				t.Errorf("recordOf:\n got %+v\nwant %+v", got, c.want)
			}
		})
	}
}

func TestFactRecordSubjectIsValidForGitLoom(t *testing.T) {
	// GitLoom takes lowercase letters, digits and hyphens after the type.
	for _, tags := range [][]string{{"Ümlaut Name!"}, {"   "}, {"a/b/c"}, {"ராம்"}, nil} {
		r := recordOf(MemoryEntry{Content: "something about it", Tags: tags}, nil)
		typ, slug, _ := cutSubject(r.Subject)
		if typ != SubjectTopic || slug == "" || slugify(slug) != slug || len(slug) > 60 {
			t.Errorf("tags %q: subject %q is not one GitLoom takes", tags, r.Subject)
		}
	}
}

func cutSubject(s string) (typ, slug string, ok bool) {
	for i := range s {
		if s[i] == ':' {
			return s[:i], s[i+1:], true
		}
	}
	return "", s, false
}

func TestFactCheckFromEnv(t *testing.T) {
	for v, want := range map[string]FactCheckMode{"": FactCheckOff, "shadow": FactCheckShadow, "fields": FactCheckFields, "on": FactCheckOn, "1": FactCheckOn, "maybe": FactCheckOff} {
		t.Setenv("KARMAX_MEMORY_FACTCHECK", v)
		if got := FactCheckFromEnv(); got != want {
			t.Errorf("KARMAX_MEMORY_FACTCHECK=%q: %v, want %v", v, got, want)
		}
	}
}

// on runs as fields until the check decides: GitLoom's check is asked beside
// each save either way, and off asks nothing.
func TestFactCheckIsAskedUnlessOff(t *testing.T) {
	for v, asks := range map[string]bool{"": false, "shadow": true, "fields": true, "on": true} {
		t.Setenv("KARMAX_MEMORY_FACTCHECK", v)
		db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		m := NewManager("a", "ns", t.TempDir(), db, zap.NewNop())
		m.UseGitLoom(GitLoomConfig{APIKey: "k", BaseURL: "http://192.0.2.1", Namespace: "ns"})
		if got := m.factShadow != nil; got != asks {
			t.Errorf("KARMAX_MEMORY_FACTCHECK=%q: the check is asked %v, want %v", v, got, asks)
		}
	}
}
