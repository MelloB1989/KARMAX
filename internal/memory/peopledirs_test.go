package memory

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

// peopleRig is memory over a GitLoom that keeps documents, with a directory
// of people in the store.
type peopleRig struct {
	t   *testing.T
	st  *endStore
	db  *store.Store
	f   *ManagerFactory
	m   *Manager
	log *observer.ObservedLogs
	ids map[string]string // name as created -> id
}

func newPeopleRig(t *testing.T, mode PeopleDirsMode) *peopleRig {
	t.Helper()
	t.Setenv("KARMAX_MEMORY_OUTBOX", "1")
	t.Setenv("KARMAX_MEMORY_RECONCILE", "")
	t.Setenv("KARMAX_MEMORY_CAPTURE", "")
	r := &peopleRig{t: t, st: &endStore{docs: map[string]endDoc{}}, ids: map[string]string{}}
	srv := httptest.NewServer(r.st)
	t.Cleanup(srv.Close)
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	core, logs := observer.New(zap.InfoLevel)
	r.db, r.log, r.f = db, logs, NewFactory(t.TempDir(), db, zap.New(core))
	t.Cleanup(r.f.StopAll)
	r.f.UseGitLoom(GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "agent"})
	r.f.UsePeopleDirs(mode, StoreRegister{DB: db})
	r.m = r.f.For("agent", "agent")
	return r
}

// person adds somebody to the directory, with logins "channel:id".
func (r *peopleRig) person(key, name string, companies []string, logins ...string) string {
	r.t.Helper()
	p, err := r.db.CreatePerson(store.Person{Name: name, Role: "colleague"})
	if err != nil {
		r.t.Fatal(err)
	}
	for _, c := range companies {
		if err := r.db.AddPersonCompany(p.ID, c); err != nil {
			r.t.Fatal(err)
		}
	}
	for _, l := range logins {
		ch, id, _ := strings.Cut(l, ":")
		if err := r.db.LinkHandle(store.PersonHandle{PersonID: p.ID, Channel: ch, ID: id, Verified: "test"}); err != nil {
			r.t.Fatal(err)
		}
	}
	r.ids[key] = p.ID
	return p.ID
}

func (r *peopleRig) alias(key, alias string) {
	r.t.Helper()
	if err := r.db.AddPersonAlias(r.ids[key], alias); err != nil {
		r.t.Fatal(err)
	}
}

// save files a note and returns where it went.
func (r *peopleRig) save(e MemoryEntry) string {
	r.t.Helper()
	if e.Source.Channel == "" {
		e.Source = Internal("t")
	}
	before := r.paths()
	if _, err := r.m.Save(context.Background(), e); err != nil {
		r.t.Fatal(err)
	}
	if err := r.f.FlushOutbox(context.Background()); err != nil {
		r.t.Fatal(err)
	}
	for _, p := range r.paths() {
		if !slices.Contains(before, p) {
			return p
		}
	}
	for p, d := range r.docs() {
		if strings.Contains(d, e.Content) {
			return p
		}
	}
	r.t.Fatalf("%q went nowhere", e.Content)
	return ""
}

func (r *peopleRig) docs() map[string]string {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	out := map[string]string{}
	for p, d := range r.st.docs {
		out[p] = d.content
	}
	return out
}

func (r *peopleRig) paths() []string {
	var out []string
	for p := range r.docs() {
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

func (r *peopleRig) tags(path string) []string {
	r.st.mu.Lock()
	defer r.st.mu.Unlock()
	return r.st.docs[path].Tags
}

func about(who, text string) MemoryEntry {
	return MemoryEntry{Content: text, Category: "relationship", Tags: []string{who}, Importance: 2}
}

func fromChat(e MemoryEntry, channel, handle string) MemoryEntry {
	e.Source = ChatSource(channel, "", handle, handle, "m-"+shortHash(e.Content)[:6], time.Now())
	return e
}

func TestOffFilesAsToday(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOff)
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	if got := r.save(about("Omar Haddad", "Omar Haddad leads the payments team.")); got != "facts/people/omar-haddad.md" {
		t.Fatalf("off filed at %s", got)
	}
}

func TestShadowFilesAsTodayAndLogsTheFolder(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsShadow)
	r.person("omar", "Omar Haddad", nil)
	if got := r.save(about("Omar Haddad", "Omar Haddad leads the payments team.")); got != "facts/people/omar-haddad.md" {
		t.Fatalf("shadow filed at %s", got)
	}
	logged := r.log.FilterMessage("memory: people dir (shadow)").All()
	if len(logged) != 1 || logged[0].ContextMap()["would"] != "facts/people/omar-haddad/facts.md" {
		t.Fatalf("%+v", logged)
	}
}

// Two people of one first name: the first name alone is nobody's, each full
// name is its own folder, and the chat a note came from tells them apart.
func TestTwoPeopleOfOneFirstName(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("haddad", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	r.person("farouk", "Omar Farouk", nil, "whatsapp:15550002222@s.whatsapp.net")
	r.alias("haddad", "Omar")
	r.alias("farouk", "Omar")
	if got := r.save(about("Omar Haddad", "Omar Haddad leads the payments team.")); got != "facts/people/omar-haddad/facts.md" {
		t.Fatalf("got %s", got)
	}
	if got := r.save(about("Omar Farouk", "Omar Farouk is a supplier of cables.")); got != "facts/people/omar-farouk/facts.md" {
		t.Fatalf("got %s", got)
	}
	if got := r.save(about("Omar", "Omar is moving to Pune.")); got != "facts/people/omar.md" {
		t.Fatalf("a first name of two people went to %s", got)
	}
	if u, _ := r.db.UnresolvedNames(); len(u) != 1 || u[0].Key != "omar" {
		t.Fatalf("not counted: %+v", u)
	}
	// In Omar Farouk's own chat, "Omar" is him.
	got := r.save(fromChat(about("Omar", "Omar ships on Fridays only."), "whatsapp", "15550002222@s.whatsapp.net"))
	if got != "facts/people/omar-farouk/facts.md" {
		t.Fatalf("in his own chat: %s", got)
	}
	if !slices.Contains(r.tags(got), "person:omar-farouk") {
		t.Fatalf("no person tag: %v", r.tags(got))
	}
}

// One person with three names and two numbers has one folder.
func TestOnePersonWithThreeNamesAndTwoNumbers(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("ravi", "Ravi Kumar Shastri", nil, "whatsapp:15550003333@s.whatsapp.net", "phone:+15550004444")
	r.alias("ravi", "RK")
	r.alias("ravi", "Ravi bhaiya")
	want := "facts/people/ravi-kumar-shastri/"
	for _, e := range []MemoryEntry{
		about("Ravi Kumar Shastri", "Ravi Kumar Shastri is the landlord of the office."),
		about("RK", "RK wants the rent by the fifth."),
		about("Ravi bhai", "Ravi bhai collects the rent in cash."),
		fromChat(MemoryEntry{Content: "He prefers calls after 6 pm.", Category: "relationship"}, "whatsapp", "15550003333@s.whatsapp.net"),
		fromChat(MemoryEntry{Content: "He answers the phone only on weekdays.", Category: "relationship"}, "phone", "+15550004444"),
	} {
		if got := r.save(e); !strings.HasPrefix(got, want) {
			t.Fatalf("%q went to %s", e.Content, got)
		}
	}
	var in []string
	for _, p := range r.paths() {
		if strings.HasPrefix(p, "facts/people/") && !strings.HasPrefix(p, want) {
			in = append(in, p)
		}
	}
	if len(in) > 0 {
		t.Fatalf("scattered: %v", in)
	}
}

// Hinglish nicknames: an honorific is not part of the name, and a nickname
// two people share names neither.
func TestHinglishNicknames(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("priya", "Priya Nair", nil)
	r.person("pinky", "Pinky Arora", nil)
	r.alias("priya", "Pihu")
	r.alias("pinky", "Chhotu")
	r.alias("priya", "Chhotu")
	for name, want := range map[string]string{
		"Pihu didi":   "facts/people/priya-nair/facts.md",
		"Priya ji":    "facts/people/priya-ji.md", // a first name is no alias
		"Pinky Arora": "facts/people/pinky-arora/facts.md",
		"Chhotu":      "facts/people/chhotu.md",
	} {
		if got := r.save(about(name, name+" said something worth keeping.")); got != want {
			t.Errorf("%s went to %s, want %s", name, got, want)
		}
	}
}

// An unknown sender gets no folder: what they say is filed as today.
func TestAnUnknownSenderGetsNoFolder(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	got := r.save(fromChat(MemoryEntry{Content: "Sells used laptops.", Category: "relationship", Tags: []string{"laptop guy"}}, "whatsapp", "15550009999@s.whatsapp.net"))
	if got != "facts/people/laptop-guy.md" {
		t.Fatalf("got %s", got)
	}
	if u, _ := r.db.UnresolvedNames(); len(u) != 1 || u[0].Key != "laptop guy" {
		t.Fatalf("%+v", u)
	}
	// A first name with no handle makes no folder either.
	r.person("sam", "Sam", nil)
	if got := r.save(about("Sam", "Sam fixes bikes.")); got != "facts/people/sam.md" {
		t.Fatalf("a first name made a folder: %s", got)
	}
}

// A colleague telling about another: the note is about who it names, not who
// said it.
func TestAColleagueAboutAnother(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	r.person("priya", "Priya Nair", nil, "whatsapp:15550005555@s.whatsapp.net")
	got := r.save(fromChat(about("Priya Nair", "Priya Nair is on leave next week."), "whatsapp", "15550001111@s.whatsapp.net"))
	if got != "facts/people/priya-nair/facts.md" {
		t.Fatalf("got %s", got)
	}
}

// A note mainly about a project stays with the project, tagged and linked to
// the person.
func TestAProjectNoteStaysWithTheProject(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("omar", "Omar Haddad", []string{"acme", "globex"})
	got := r.save(MemoryEntry{Content: "Kite launch moved to March; Omar Haddad owns the release.", Category: "project", Tags: []string{"kite", "Omar Haddad"}})
	if got != "facts/projects/kite.md" {
		t.Fatalf("got %s", got)
	}
	if !slices.Contains(r.tags(got), "person:omar-haddad") {
		t.Fatalf("no person tag: %v", r.tags(got))
	}
	r.st.mu.Lock()
	rel := r.st.docs[got].Related
	r.st.mu.Unlock()
	if !slices.Contains(rel, "facts/people/omar-haddad/profile.md") {
		t.Fatalf("not linked: %v", rel)
	}
}

// Which file of the folder.
func TestTheKindPicksTheFile(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.f.UseScopes(ScopesOn)
	r.person("omar", "Omar Haddad", []string{"acme", "globex"})
	for kind, want := range map[string]string{
		KindProfile: "profile", KindTrait: "personality", KindPreference: "personality", KindRule: "rules",
		KindFact: "facts", KindState: "facts", KindEvent: "history", KindDecision: "decisions", "": "facts", "nonsense": "facts",
	} {
		e := about("Omar Haddad", "Omar Haddad, a note of kind "+kind+".")
		e.Part, e.Source = kind, Internal("t")
		if got := r.save(e); got != "facts/people/omar-haddad/"+want+".md" {
			t.Errorf("kind %q went to %s", kind, got)
		}
	}
	// Short-lived things stay under incidents/, by person.
	end := time.Now().Add(48 * time.Hour)
	got := r.save(MemoryEntry{Content: "Omar Haddad is at the Delhi office until Thursday.", Category: "context", Tags: []string{"Omar Haddad"}, ExpiresAt: &end, EndsApart: true})
	if !strings.HasPrefix(got, "incidents/") || !strings.Contains(got, "/omar-haddad-until-") {
		t.Fatalf("got %s", got)
	}
}

func TestPathForWithoutAPersonIsUnchanged(t *testing.T) {
	e := MemoryEntry{Content: "x", Category: "relationship", Tags: []string{"Omar"}}
	if got := PathFor(e, nil); got != "facts/people/omar.md" {
		t.Fatal(got)
	}
	e.Person, e.Part = "omar-haddad", KindRule
	if got := PathFor(e, nil); got != "facts/people/omar-haddad/rules.md" {
		t.Fatal(got)
	}
}

// A node of a person's folder is named for the person, not for its file.
func TestAFolderNodeIsNamedForThePerson(t *testing.T) {
	if got := graphTitleFor("", "facts/people/omar-haddad/profile.md"); got != "omar haddad (profile)" {
		t.Fatal(got)
	}
	if got := graphTitleFor("", "facts/projects/kite.md"); got != "kite" {
		t.Fatal(got)
	}
	for path, ok := range map[string]bool{
		"facts/people/omar-haddad/rules.md#x": true, "facts/people/omar.md": false, "facts/people/omar-haddad/profile-part-2.md": true,
		"facts/people/omar-haddad/notes.md": false, "facts/people/a/b/profile.md": false, "facts/projects/kite/profile.md": false,
	} {
		if _, _, got := PersonOfPath(path); got != ok {
			t.Errorf("PersonOfPath(%q) = %v", path, got)
		}
	}
}

// Shadow works a folder out and gives none, and somebody known only by a
// number has none in any mode, nor is the number logged.
func TestR10ShadowGivesNoFolder(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsShadow)
	id := r.person("n", "", nil, "whatsapp:15550001111@s.whatsapp.net")
	r.save(fromChat(MemoryEntry{Content: "The office is closed on Friday.", Category: "relationship", Importance: 2}, "whatsapp", "15550001111@s.whatsapp.net"))
	if slug, has, _ := r.db.PersonSlug(id); has {
		t.Fatalf("shadow gave a folder for good: %q", slug)
	}
	omar := r.person("omar", "Omar Haddad", nil)
	r.save(about("Omar Haddad", "Omar Haddad leads the payments team."))
	if slug, has, _ := r.db.PersonSlug(omar); has {
		t.Fatalf("shadow gave a folder for good: %q", slug)
	}
	if n := r.log.FilterMessage("memory: people dir (shadow)").Len(); n != 1 {
		t.Fatalf("%d lines logged, want the one about Omar Haddad", n)
	}
}

func TestANumberNamesNoFolder(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	for name, login := range map[string]string{
		"":                           "whatsapp:15550001111@s.whatsapp.net",
		"+1 (555) 000-2222":          "phone:+15550002222",
		"15550003333@s.whatsapp.net": "whatsapp:15550003333@s.whatsapp.net",
		"U0OMAR1":                    "slack:U0OMAR1",
	} {
		id := r.person(name, name, nil, login)
		if f, ok := (StoreRegister{DB: r.db}).Folder(id); ok {
			t.Errorf("%q has the folder %q", name, f.Slug)
		}
	}
}

func TestALogPathHoldsNoNumber(t *testing.T) {
	from := Source{Channel: "slack", Person: "U0OMAR1"}
	for path, want := range map[string]string{
		"facts/people/1-555-000-1111.md":                       "facts/people/(number).md",
		"facts/people/u0omar1.md":                              "facts/people/(id).md",
		"incidents/2026/11/omar-haddad-until-2026-11-30.md":    "incidents/2026/11/omar-haddad-until-2026-11-30.md",
		"facts/people/omar-haddad/facts.md#2026-11-30-planned": "facts/people/omar-haddad/facts.md#2026-11-30-planned",
	} {
		if got := logPath(path, from); got != want {
			t.Errorf("logPath(%q) = %q, want %q", path, got, want)
		}
	}
}

// A person registered by a first name only must not collect the notes about
// everybody else of that first name.
func TestR10ABareFirstNameInTheDirectory(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("haddad", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	r.person("short", "Omar", nil, "whatsapp:15550003333@s.whatsapp.net")
	if got := r.save(about("Omar", "Omar heads delivery at Fabrikam.")); strings.HasPrefix(got, "facts/people/omar/") {
		t.Fatalf("a bare first name two people have was filed at %s", got)
	}
}

// A note without a subject, told by one person about another.
func TestR10ANoteWithoutASubjectIsNotTheSenders(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	r.person("priya", "Priya Raman", nil, "whatsapp:15550002222@s.whatsapp.net")
	e := fromChat(MemoryEntry{Content: "Priya Raman leaves Contoso in June.", Category: "relationship", Importance: 2}, "whatsapp", "15550001111@s.whatsapp.net")
	if got := r.save(e); strings.HasPrefix(got, "facts/people/omar-haddad/") {
		t.Fatalf("a note about Priya was filed at %s", got)
	}
}

// What a text without a subject is about, when Omar Haddad says it.
func TestWhoATextIsAbout(t *testing.T) {
	r := newPeopleRig(t, PeopleDirsOn)
	omar := r.person("omar", "Omar Haddad", nil, "whatsapp:15550001111@s.whatsapp.net")
	r.person("priya", "Priya Raman", nil, "whatsapp:15550002222@s.whatsapp.net")
	p := r.m.peopleDirs()
	for text, another := range map[string]bool{
		"Prefers calls after 10.":                true, // nobody says whose
		"I prefer calls after 10.":               false,
		"I told Priya Raman about it.":           false,
		"She told Priya Raman about it.":         true,
		"Zoya leaves Contoso in June.":           true,
		"zoya leaves Contoso in June.":           true,
		"":                                       true,
		"He is on leave until Monday.":           false,
		"Omar Haddad told Priya Raman about it.": false,
		"Omar is on leave.":                      false,
		"Priya is on leave.":                     true,
		"Zoya told Omar Haddad about it.":        true,
		"Dr Zoya told Omar about it.":            true,
		"Yesterday Omar Haddad got a laptop.":    false,
		"The laptop is for Omar.":                false,
		"Zoya is on leave.":                      true,
		"Omar Siddiqui joined Contoso.":          true,
		"The office is closed on Friday.":        true,
	} {
		if got := p.aboutAnother(text, omar); got != another {
			t.Errorf("%q: %v", text, got)
		}
	}
}
