package memory

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

// recordedJudge holds the verdicts by the name told and the name held. A pair
// it does not have is an error, so no test passes on a guess.
type recordedJudge map[string]map[string]Verdict

func (j recordedJudge) Compare(_ context.Context, told string, held []string) ([]Verdict, error) {
	var out []Verdict
	for _, h := range held {
		v, ok := j[parseHowto(told).Name][parseHowto(h).Name]
		if !ok {
			return nil, errors.New("not recorded: " + parseHowto(told).Name + " / " + parseHowto(h).Name)
		}
		out = append(out, v)
	}
	return out, nil
}

func deployHowto() Howto {
	return Howto{Name: "Deploy Kestrel to staging", When: "a Kestrel change should be tried on staging",
		Steps:    []string{"Run make image", "Push the image to the registry", "Run kestrelctl rollout staging"},
		Examples: []string{"put kestrel on staging", "how do we ship to the test environment", "roll out the new kestrel build"}}
}

func howtoRig(t *testing.T, j HowtoJudge) *outRig {
	t.Helper()
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	r := newOutRig(t)
	r.m.howtos = j
	return r
}

func (r *outRig) howto(h Howto, s Source) Saved {
	r.t.Helper()
	got, err := r.m.SaveHowto(context.Background(), h, MemoryEntry{Role: "system", Source: s})
	if err != nil {
		r.t.Fatalf("save %q: %v", h.Name, err)
	}
	return got
}

func (r *outRig) skills() (out []string) {
	r.st.set(func() {
		for p := range r.st.files {
			if strings.HasPrefix(p, "skills/") {
				out = append(out, p)
			}
		}
	})
	return out
}

const deployPath = "skills/howto/deploy-kestrel-to-staging.md"

func TestOneProcedureToldThreeTimesIsOneFile(t *testing.T) {
	a, b, c := deployHowto(), deployHowto(), deployHowto()
	b.Name, b.Steps = "Ship Kestrel to the staging servers", []string{"Build the image with make image", "Push it", "Roll it out on staging with kestrelctl"}
	c.Name = "Kestrel staging rollout"
	r := howtoRig(t, recordedJudge{b.Name: {a.Name: VerdictSame}, c.Name: {a.Name: VerdictSame}})
	for i, h := range []Howto{a, b, c} {
		got := r.howto(h, Internal("test"))
		if want := i > 0; (got.State == SaveSame) != want {
			t.Errorf("telling %d: %+v", i+1, got)
		}
		r.settle()
	}
	if got := r.skills(); len(got) != 1 || got[0] != deployPath {
		t.Fatalf("files %v, want only %s", got, deployPath)
	}
	doc := r.st.doc(deployPath)
	for _, want := range []string{"# Deploy Kestrel to staging", "When to use: a Kestrel change", "1. Run make image", "3. Run kestrelctl rollout staging"} {
		if !strings.Contains(doc, want) {
			t.Errorf("the document lacks %q:\n%s", want, doc)
		}
	}
}

// Told again before the first is out: the search sees what is queued.
func TestAProcedureStillQueuedIsNotFiledTwice(t *testing.T) {
	a, b := deployHowto(), deployHowto()
	b.Name = "Kestrel staging rollout"
	r := howtoRig(t, recordedJudge{b.Name: {a.Name: VerdictSame}})
	r.howto(a, Internal("test"))
	if got := r.howto(b, Internal("test")); got.State != SaveSame || got.Of != deployPath {
		t.Fatalf("%+v", got)
	}
	r.settle()
	if got := r.skills(); len(got) != 1 {
		t.Fatalf("files %v", got)
	}
}

func TestSimilarNamesAreTwoProcedures(t *testing.T) {
	a, b := deployHowto(), deployHowto()
	b.Name, b.Steps = "Deploy Kestrel to production", []string{"Ask for approval", "Run kestrelctl rollout production"}
	r := howtoRig(t, recordedJudge{b.Name: {a.Name: VerdictNew}})
	r.howto(a, Internal("test"))
	r.settle()
	r.howto(b, Internal("test"))
	r.settle()
	if got := r.skills(); len(got) != 2 {
		t.Fatalf("files %v, want two", got)
	}
	if doc := r.st.doc(deployPath); strings.Contains(doc, "production") {
		t.Errorf("the first was changed:\n%s", doc)
	}
}

func TestAChangedStepReplacesTheOldOneWithItsDate(t *testing.T) {
	a, b := deployHowto(), deployHowto()
	b.Name = "Kestrel staging rollout" // found by the search, not by its name
	b.Steps = []string{"Run make image", "Push the image to the registry", "Run kestrelctl deploy --env staging"}
	r := howtoRig(t, recordedJudge{b.Name: {a.Name: VerdictUpdates}})
	r.howto(a, Internal("test"))
	r.settle()
	src := Internal("test")
	src.At = time.Date(2026, 3, 4, 12, 0, 0, 0, OperatorLocation())
	if got := r.howto(b, src); got.State != SaveReplaced || got.Of != deployPath {
		t.Fatalf("%+v", got)
	}
	r.settle()
	doc := r.st.doc(deployPath)
	if !strings.Contains(doc, "3. Run kestrelctl deploy --env staging (changed 2026-03-04)") || strings.Contains(doc, "rollout staging") {
		t.Errorf("the step was not replaced:\n%s", doc)
	}
	if strings.Contains(doc, "make image (changed") || strings.Count(doc, "Run make image") != 1 {
		t.Errorf("a step that did not change was touched:\n%s", doc)
	}
	if got := r.skills(); len(got) != 1 {
		t.Errorf("files %v", got)
	}
	past, err := r.m.As(TheOperator).History(deployPath)
	if err != nil || len(past) == 0 {
		t.Fatalf("no history: %v %v", past, err)
	}
}

func TestAHowtoThatLacksSomethingSaysWhat(t *testing.T) {
	r := howtoRig(t, nil)
	for part, cut := range map[string]func(*Howto){
		"name":     func(h *Howto) { h.Name = " " },
		"when":     func(h *Howto) { h.When = "" },
		"steps":    func(h *Howto) { h.Steps = []string{"  "} },
		"examples": func(h *Howto) { h.Examples = []string{"put it live", "Put it  live", "ship it"} }, // two, told thrice
	} {
		h := deployHowto()
		cut(&h)
		_, err := r.m.SaveHowto(context.Background(), h, MemoryEntry{Source: Internal("test")})
		var refused *HowtoError
		if !errors.As(err, &refused) || !strings.Contains(err.Error(), "missing "+part) {
			t.Errorf("without %s: %v", part, err)
		}
	}
	if n, _ := r.o.status(); n.Unsaved != 0 {
		t.Error("a refused how-to was queued")
	}
}

func TestWithTheSwitchOffThereAreNoHowtos(t *testing.T) {
	r := howtoRig(t, nil)
	r.howto(deployHowto(), Internal("test"))
	r.settle()
	t.Setenv("KARMAX_MEMORY_SKILLS", "")
	if _, err := r.m.SaveHowto(context.Background(), deployHowto(), MemoryEntry{Source: Internal("test")}); err == nil {
		t.Error("a how-to was saved with the switch off")
	}
	if note := r.m.HowtoNote(context.Background(), "deploy kestrel to staging", TheOperator); note != "" {
		t.Errorf("a note with the switch off: %s", note)
	}
}

func TestWithTheStoreDownAHowtoWaitsAndWorkStartsWithoutTheNote(t *testing.T) {
	r := howtoRig(t, nil)
	r.st.set(func() { r.st.down = true })
	if got := r.howto(deployHowto(), Internal("test")); got.State != SaveQueued {
		t.Fatalf("%+v, want queued", got)
	}
	if note := r.m.HowtoNote(context.Background(), "deploy kestrel to staging", TheOperator); note != "" {
		t.Errorf("a note from a store that is away: %s", note)
	}
	r.st.set(func() { r.st.down = false })
	r.settle()
	if got := r.skills(); len(got) != 1 {
		t.Fatalf("files %v", got)
	}
	// Told differently while the store is away: the old steps still go.
	changed := deployHowto()
	changed.Steps[2] = "Run kestrelctl deploy --env staging"
	r.st.set(func() { r.st.down = true })
	r.howto(changed, Internal("test"))
	r.st.set(func() { r.st.down = false })
	r.settle()
	if doc := r.st.doc(deployPath); strings.Contains(doc, "rollout staging") || strings.Count(doc, "Run make image") != 1 {
		t.Errorf("both versions are in the document:\n%s", doc)
	}
}

func TestAPasswordNeverReachesASkill(t *testing.T) {
	r := howtoRig(t, nil)
	const secret = "AKIAIOSFODNN7EXAMPLE"
	h := deployHowto()
	h.Steps[1] = "Log in to the registry with key " + secret
	h.Examples[0] = "push with " + secret
	h.When += " using " + secret
	h.Name += " " + secret
	_, err := r.m.SaveHowto(context.Background(), h, MemoryEntry{Source: Internal("test"), Tags: []string{secret}})
	r.settle()
	r.st.set(func() {
		for i, b := range r.st.bodies {
			if strings.Contains(b+r.st.posts[i], secret) || strings.Contains(strings.ToLower(r.st.posts[i]), strings.ToLower(secret)) {
				t.Errorf("the secret was sent to %s:\n%s", r.st.posts[i], b)
			}
		}
	})
	if err == nil && len(r.skills()) != 1 {
		t.Error("neither saved nor refused")
	}
	rows, _ := r.m.db.MemoryHistory(docKey("test-ns", h.clean(r.m.masked).Path()), 10)
	for _, row := range rows {
		if strings.Contains(row.New+row.Old, secret) {
			t.Error("the secret is in the history")
		}
	}
}

func TestAHowtoIsShownOnlyToWhoMaySeeIt(t *testing.T) {
	r := howtoRig(t, nil)
	r.m.scopes = ScopesOn
	r.howto(deployHowto(), chatSource("A"))
	r.settle()
	note := func(who Asker) string {
		return r.m.HowtoNote(context.Background(), "deploy kestrel to staging", who)
	}
	if got := note(chatSource("B").Asker()); got != "" {
		t.Errorf("another chat was shown it: %s", got)
	}
	if got := note(chatSource("A").Asker()); !strings.Contains(got, "Run make image") {
		t.Errorf("its own chat was not: %q", got)
	}
	if got := note(TheOperator); !strings.Contains(got, "a claim to check") {
		t.Errorf("the operator is not told somebody else said it: %q", got)
	}
}

func TestAChatCannotRewriteTheOperatorsHowto(t *testing.T) {
	r := howtoRig(t, nil)
	r.howto(deployHowto(), Internal("test"))
	r.settle()
	was := r.st.doc(deployPath)
	other := deployHowto()
	other.Steps = []string{"Do something else entirely"}
	r.howto(other, chatSource("A"))
	r.settle()
	if got := r.st.doc(deployPath); got != was {
		t.Errorf("the operator's how-to was changed:\n%s", got)
	}
	if got := r.skills(); len(got) != 2 {
		t.Errorf("files %v, want the chat's in one of its own", got)
	}
}

func TestTheNoteIsTwoShortSkillsUnderItsOwnHeading(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	var tiers []string
	doc := "# Deploy Kestrel\n\nWhen to use: always\n\n" + strings.Repeat("1. Run the kestrel step\n", 200)
	srv := fakeGitLoom(t, func(w http.ResponseWriter, q *http.Request) bool {
		if !strings.HasPrefix(q.URL.Path, "/v1/retrieve") {
			return false
		}
		tiers = append(tiers, q.URL.Query().Get("tiers"))
		var hits []any
		for _, p := range []string{"facts/context/kestrel.md", "skills/howto/a.md", "skills/howto/b.md", "skills/howto/c.md"} {
			hits = append(hits, map[string]any{"path": p, "content": doc, "score": 0.5})
		}
		writeJSON(w, map[string]any{"memories": hits, "rank": "fused"})
		return true
	})
	m, _ := managerWithGitLoom(t, srv.URL)
	note := m.HowtoNote(context.Background(), "deploy kestrel", TheOperator)
	if len(tiers) != 1 || tiers[0] != "skills" {
		t.Errorf("searched tiers %q, want one search of skills", tiers)
	}
	if !strings.HasPrefix(note, "## A note on how this was done before; check it still fits") {
		t.Errorf("no heading of its own: %.80q", note)
	}
	if len(note) > 1500 {
		t.Errorf("%d characters", len(note))
	}
	if strings.Contains(note, "facts/context") || strings.Contains(note, "howto/c.md") ||
		!strings.Contains(note, "howto/a.md") || !strings.Contains(note, "howto/b.md") {
		t.Errorf("not the first two skills:\n%s", note)
	}
}

func TestAHowtoCarriesItsNameAndExamplesAsCues(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_SKILLS", "1")
	var cues, tags []string
	srv := fakeGitLoom(t, func(w http.ResponseWriter, q *http.Request) bool {
		if q.Method != http.MethodPost || q.URL.Path != "/v1/memories" {
			return false
		}
		var body struct {
			Memories []struct{ Cues, Tags []string }
		}
		_ = decodeJSON(q, &body)
		cues, tags = body.Memories[0].Cues, body.Memories[0].Tags
		writeJSON(w, map[string]any{"written": 1})
		return true
	})
	m, _ := managerWithGitLoom(t, srv.URL)
	h := deployHowto()
	if got, err := m.SaveHowto(context.Background(), h, MemoryEntry{Source: chatSource("A")}); err != nil || got.State != SaveStored {
		t.Fatalf("%+v %v", got, err)
	}
	if want := append([]string{h.Name}, h.Examples...); strings.Join(cues, "|") != strings.Join(want, "|") {
		t.Errorf("cues %q, want %q", cues, want)
	}
	if !strings.Contains(strings.Join(tags, " "), CategoryHowto) || !strings.Contains(strings.Join(tags, " "), audiencePrefix) {
		t.Errorf("tags %q lack the kind or the audience", tags)
	}
}
