package memory

import (
	"encoding/json"
	"fmt"
	gitloom "github.com/GitLoomHQ/gitloom-go/gitloom"
	"strings"
	"testing"
	"time"
)

func entry(category, content string, tags []string, importance int) MemoryEntry {
	return MemoryEntry{
		ID: "e1", Category: category, Content: content, Tags: tags,
		Importance: importance, CreatedAt: time.Date(2026, 7, 19, 10, 0, 0, 0, time.UTC),
	}
}

func TestCategoryBecomesATopicDirectory(t *testing.T) {
	// The directory IS the topic in GitLoom, so a flat category column has to
	// become a place in the tree or navigation has nothing to navigate.
	cases := map[string]string{
		"relationship": "facts/people/",
		"project":      "facts/projects/",
		"decision":     "facts/decisions/",
		"preference":   "facts/operator/",
		"user_info":    "facts/operator/",
		"self":         "facts/operator/",
		"org":          "facts/org/",
		"rule":         "rules/",
		"meeting":      "incidents/meetings/",
		"":             "facts/context/",
	}
	for category, wantPrefix := range cases {
		got := PathFor(entry(category, "Omer runs delivery at Contoso.", []string{"omer"}, 2), nil)
		if !strings.HasPrefix(got, wantPrefix) {
			t.Errorf("category %q filed at %q, want under %q", category, got, wantPrefix)
		}
		if !strings.HasSuffix(got, ".md") {
			t.Errorf("path %q must end in .md", got)
		}
	}
}

func TestTasksBecomeExpirableIncidents(t *testing.T) {
	// Tasks are the one category that is time-bound, and incidents/ is the only
	// tier GitLoom will ever expire. Filing them under facts/ makes March's
	// to-do list permanent.
	got := PathFor(entry("task", "Send the Contoso invoice.", []string{"contoso"}, 3), nil)
	if !strings.HasPrefix(got, "incidents/2026/07/") {
		t.Errorf("task filed at %q, want a date-sharded incident", got)
	}
}

func TestImportanceBecomesConfidence(t *testing.T) {
	if confidenceFor(1, false) >= confidenceFor(4, false) {
		t.Error("higher importance must map to higher confidence")
	}
	// A pinned memory is one the operator asserted, not one an extractor
	// guessed, so it is certain whatever level it was filed at.
	if confidenceFor(1, true) != 1.0 {
		t.Errorf("pinned confidence = %v, want 1.0", confidenceFor(1, true))
	}
	for imp := 1; imp <= 4; imp++ {
		if c := confidenceFor(imp, false); c < 0 || c > 1 {
			t.Errorf("importance %d gave confidence %v, outside [0,1]", imp, c)
		}
	}
}

func TestSubjectDrivesTheFilename(t *testing.T) {
	e := entry("relationship", "Omar Haddad is aware of KARMAX.",
		[]string{"omar", "karmax", "relationship"}, 3)
	got := PathFor(e, nil)
	if got != "facts/people/omar.md" {
		t.Errorf("path = %q, want facts/people/omar.md", got)
	}

	// Tags that name the filing system rather than the subject make useless
	// filenames — every relationship memory would land on the same file.
	// "loop" is the worst of them: 184 entries carry it first.
	generic := entry("relationship", "Idris built the optimizations.",
		[]string{"relationship", "high", "loop", "idris"}, 2)
	if p := PathFor(generic, nil); !strings.Contains(p, "idris") {
		t.Errorf("path %q was built from a generic tag instead of the subject", p)
	}
}

func TestOneSubjectIsOneFile(t *testing.T) {
	e := entry("project", "Fabrikam is the VAPT product.", []string{"fabrikam"}, 3)
	// Deterministic: re-running a migration must overwrite, not duplicate.
	if PathFor(e, nil) != PathFor(e, nil) {
		t.Error("PathFor is not deterministic")
	}

	// Two memories about one subject deliberately share a path — they are
	// folded into one file as separate sections. Hash-suffixing them instead
	// scattered 684 entries across 477 near-duplicate files and gave
	// navigation nothing to navigate.
	other := entry("project", "Fabrikam moved to Fargate for VAPT extraction.", []string{"fabrikam"}, 3)
	if PathFor(e, nil) != PathFor(other, nil) {
		t.Error("two memories about one subject should share a file")
	}
}

func TestMergeMakesAddressableSections(t *testing.T) {
	older := entry("project", "Fabrikam is the VAPT product.", []string{"fabrikam"}, 2)
	older.CreatedAt = time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	newer := entry("project", "Fabrikam moved VAPT extraction to Fargate.", []string{"fabrikam", "aws"}, 3)

	m := Merge("facts/projects/fabrikam.md", []MemoryEntry{older, newer}, []string{"uses: facts/projects/aws.md"})

	// Each fact becomes its own ## header, which GitLoom indexes as a separately
	// addressable sub-node — that is what lets retrieval cite a section.
	if n := strings.Count(m.Content, "## "); n != 2 {
		t.Errorf("%d sections, want 2:\n%s", n, m.Content)
	}
	for _, want := range []string{"2026-06-01", "Fargate", "VAPT product"} {
		if !strings.Contains(m.Content, want) {
			t.Errorf("merged body lost %q", want)
		}
	}
	// The file is dated by its most recent fact: a subject discussed yesterday
	// must not rank as if the conversation stopped when the file was started.
	if got := occurredOf(t, m); !got.Equal(newer.CreatedAt) {
		t.Errorf("occurred = %v, want the newest entry's", got)
	}
	// Confidence is the highest claim in the file, not the first.
	if m.Confidence != confidenceFor(3, false) {
		t.Errorf("confidence = %v, want the strongest entry's", m.Confidence)
	}
	if len(m.Related) != 1 {
		t.Errorf("related = %v", m.Related)
	}
}

func TestAppendSectionNeverDropsWhatIsStored(t *testing.T) {
	existing := "## 2026-06-01 — Fabrikam is the VAPT product\n\nFabrikam is the VAPT product."
	incoming := gitloom.NewMemory{
		Path:    "facts/projects/fabrikam.md",
		Content: "Fabrikam now runs extraction on Fargate.",
	}

	got := AppendSection(existing, incoming, time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC), nil)
	// A hosted write replaces the whole file, so anything this drops is gone.
	if !strings.Contains(got.Content, "VAPT product") {
		t.Errorf("appending destroyed the existing content:\n%s", got.Content)
	}
	if !strings.Contains(got.Content, "Fargate") {
		t.Error("the new memory was not appended")
	}
	if n := strings.Count(got.Content, "## "); n != 2 {
		t.Errorf("%d sections, want 2", n)
	}

	// Re-delivering the same memory must leave the file untouched. The outbox
	// retries on every failure, so without this a flaky network appends the
	// same fact once per attempt.
	twice := AppendSection(got.Content, incoming, time.Date(2026, 8, 1, 10, 0, 0, 0, time.UTC), nil)
	if twice.Content != got.Content {
		t.Errorf("a retried delivery changed the file:\n%s", twice.Content)
	}
}

func TestTagsBecomeCues(t *testing.T) {
	// The highest-leverage part of the mapping: KARMAX's tags were filter
	// labels that were never searched. As cues they get embedded, which is how
	// a memory is found by a question that shares none of its words.
	e := entry("relationship", "Omer Haddad runs day-to-day delivery at Contoso. He is the main contact.",
		[]string{"omer", "contoso", "relationship"}, 3)
	cues := cuesFor(e)
	if len(cues) == 0 {
		t.Fatal("no cues were derived")
	}
	for _, c := range cues {
		if genericTags[strings.ToLower(c)] {
			t.Errorf("cue %q describes the filing system, not the subject", c)
		}
	}
	if len(cues) > 5 {
		t.Errorf("%d cues; GitLoom expects 2-5", len(cues))
	}
}

func TestToGitLoomStripsKarmaxFormatting(t *testing.T) {
	e := entry("relationship", "[relationship][high] Omar Haddad is aware of KARMAX.",
		[]string{"omar"}, 3)
	m := ToGitLoom(e, "facts/people/omar.md", []string{"colleague: facts/people/quinn.md"})

	// The prefix is identical across hundreds of memories and is the first
	// thing BM25 sees, so leaving it in actively degrades ranking.
	if strings.HasPrefix(m.Content, "[") {
		t.Errorf("content still carries the category prefix: %q", m.Content)
	}
	if !strings.Contains(m.Content, "Omar Haddad") {
		t.Errorf("stripping removed real content: %q", m.Content)
	}
	// The date the memory is ABOUT. Losing it stamps six months of history
	// with today and every recency judgement afterwards is wrong.
	if got := occurredOf(t, m); !got.Equal(e.CreatedAt) {
		t.Errorf("occurred = %v, want %v", got, e.CreatedAt)
	}
	if len(m.Related) != 1 {
		t.Errorf("related = %v, want the one link", m.Related)
	}
	if m.Confidence != confidenceFor(3, false) {
		t.Errorf("confidence = %v", m.Confidence)
	}
}

func TestOnlyIncidentsCarryATTL(t *testing.T) {
	exp := time.Now().Add(72 * time.Hour)
	e := entry("task", "Ship the APK.", []string{"ev"}, 3)
	e.ExpiresAt = &exp

	if m := ToGitLoom(e, "incidents/2026/07/ship-apk.md", nil); m.TTL == "" {
		t.Error("an expiring task filed as an incident should carry its TTL")
	}
	// A fact about a person must not silently evaporate because the row it came
	// from happened to have an expiry set.
	if m := ToGitLoom(e, "facts/people/someone.md", nil); m.TTL != "" {
		t.Errorf("a facts/ memory must not carry a TTL, got %q", m.TTL)
	}
}

// occurredOf reads back the time a memory will be sent with.
func occurredOf(t *testing.T, m gitloom.NewMemory) time.Time {
	t.Helper()
	raw, err := json.Marshal(m.OccurredAt)
	if err != nil {
		t.Fatal(err)
	}
	var sec int64
	if err := json.Unmarshal(raw, &sec); err != nil {
		t.Fatalf("occurred_at = %s, want epoch seconds", raw)
	}
	return time.Unix(sec, 0)
}

func TestAppendSectionDatesTheHeaderInTheOperatorsZone(t *testing.T) {
	loc := time.FixedZone("x", 5*3600+1800)
	at := time.Date(2026, 8, 1, 21, 0, 0, 0, time.UTC) // 02:30 next day there
	got := AppendSection("## old\n\nbody", gitloom.NewMemory{Content: "A new fact."}, at, loc)
	if !strings.Contains(got.Content, "## 2026-08-02 — A new fact") {
		t.Errorf("header not dated in the zone:\n%s", got.Content)
	}
	undated := AppendSection("## old\n\nbody", gitloom.NewMemory{Content: "Another."}, time.Time{}, nil)
	if !strings.Contains(undated.Content, "## Another") {
		t.Errorf("a zero time must leave the header undated:\n%s", undated.Content)
	}
}

func TestEventTimePrefersWhenItHappened(t *testing.T) {
	wrote := time.Date(2026, 8, 5, 0, 0, 0, 0, time.UTC)
	said := time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)
	if got := EventTime(MemoryEntry{CreatedAt: wrote, OccurredAt: said}); !got.Equal(said) {
		t.Errorf("event time = %v, want when it happened", got)
	}
	if got := EventTime(MemoryEntry{CreatedAt: wrote}); !got.Equal(wrote) {
		t.Errorf("event time = %v, want the write time as the fallback", got)
	}
}

func TestTagsKeepToTheServersRules(t *testing.T) {
	long := strings.Repeat("x", 90)
	got := unionTags([]string{"Old One"}, []string{"person:abc", long, "bad!tag", "old one"})
	for _, tag := range got {
		if len(tag) > 64 || strings.ContainsAny(tag, "!") {
			t.Errorf("tag %q breaks the server's rules and would refuse the write", tag)
		}
	}
	if len(got) != 4 {
		t.Errorf("got %v, want the old tag once plus three new", got)
	}

	// Past the cap the existing tags give way, not what this write is about.
	var old []string
	for i := 0; i < 40; i++ {
		old = append(old, fmt.Sprintf("t%d", i))
	}
	got = unionTags(old, []string{"chat:1"})
	if len(got) != 32 || got[len(got)-1] != "chat:1" {
		t.Errorf("len=%d last=%q; want 32 tags with the new one kept", len(got), got[len(got)-1])
	}
}

// A task is filed in the month it happened. A backfill writes August's
// commitments in October, and filing them by when they were written put them
// beside this month's live ones.
func TestATaskIsFiledInTheMonthItHappened(t *testing.T) {
	e := MemoryEntry{Category: "task", Tags: []string{"priya"}, Content: "Priya asked for repo access.",
		CreatedAt:  time.Date(2026, 10, 30, 21, 0, 0, 0, time.UTC),
		OccurredAt: time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC)}
	if got := PathFor(e, nil); got != "incidents/2026/08/priya.md" {
		t.Errorf("PathFor = %q, want incidents/2026/08/priya.md", got)
	}
}

// The categories sessions are told to use are the plural ones; filing them as
// unknown put every such fact in facts/context beside the loop logs.
func TestPluralCategoriesAreFiledWhereTheirSingularsAre(t *testing.T) {
	for cat, want := range map[string]string{
		"people": "facts/people", "person": "facts/people", "projects": "facts/projects",
		"decisions": "facts/decisions", "preferences": "facts/operator", "rules": "rules", "organisation": "facts/org",
	} {
		if got := topicFor(cat, time.Time{}); got != want {
			t.Errorf("topicFor(%q) = %q, want %q", cat, got, want)
		}
	}
}

func TestAPluralCategoryIsNotTheSubject(t *testing.T) {
	e := MemoryEntry{Category: "people", Tags: []string{"people"}, Content: "Omar moved to Fabrikam in October."}
	if got := PathFor(e, nil); got != "facts/people/omar.md" {
		t.Errorf("PathFor = %q, want facts/people/omar.md", got)
	}
}

func TestAMeetingIsOneFileNamedByItsDay(t *testing.T) {
	e := MemoryEntry{Category: "meeting", Tags: []string{"omar-lena"}, Content: "Meeting notes.",
		OccurredAt: time.Date(2026, 12, 13, 12, 30, 0, 0, time.UTC)}
	if got := PathFor(e, nil); got != "incidents/meetings/2026-12-13-omar-lena.md" {
		t.Errorf("PathFor = %q", got)
	}
	e.Tags = []string{"2026-12-12-ada-self-test"}
	if got := PathFor(e, nil); got != "incidents/meetings/2026-12-12-ada-self-test.md" {
		t.Errorf("a dated subject is not dated twice: %q", got)
	}
}

func TestARuleIsFiledInTheRulesTier(t *testing.T) {
	e := MemoryEntry{Category: "rule", Tags: []string{"privacy"}, Content: "Ada keeps people's details private."}
	if got := PathFor(e, nil); got != "rules/privacy.md" {
		t.Errorf("PathFor = %q", got)
	}
}

func TestSelfTopicIsConfigurable(t *testing.T) {
	if got := SelfTopic(); got != "facts/operator" {
		t.Fatalf("default SelfTopic = %q", got)
	}
	t.Setenv("GITLOOM_SELF_TOPIC", "facts/assistant/")
	if got := SelfTopic(); got != "facts/assistant" {
		t.Fatalf("SelfTopic = %q", got)
	}
	t.Setenv("GITLOOM_SELF_TOPIC", "../etc")
	if got := SelfTopic(); got != "facts/operator" {
		t.Fatalf("an unsafe folder was accepted: %q", got)
	}
}
