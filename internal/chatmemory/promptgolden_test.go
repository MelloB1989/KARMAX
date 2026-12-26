package chatmemory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// golden compares got with testdata/prompts/<name>, or writes it when
// UPDATE_PROMPT_GOLDEN is set. The files were written by 7c3a9fdf, before a
// record was asked for: never update them to make a change pass.
func golden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", "prompts", name)
	if os.Getenv("UPDATE_PROMPT_GOLDEN") != "" {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("%s: the prompt is not what it was:\n%s", name, got)
	}
}

func extractPrompt(t *testing.T) string {
	t.Helper()
	h := newHarness(t, Config{OperatorIDs: []string{"555@lid"}})
	h.chat("1@g.us", "Contoso core", true, msg("a", "1@g.us", "555@lid", "the call is at 2pm", t0, false))
	if _, err := h.s.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	return h.ask.prompts[0]
}

func capturePrompt(t *testing.T) string {
	t.Helper()
	t.Setenv("KARMAX_TIMEZONE", "UTC")
	var prompt string
	m := liveModel{ask: func(_ context.Context, p string) (string, error) {
		prompt = p
		return `{"facts":[]}`, nil
	}}
	at := time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)
	if _, err := m.Propose(context.Background(), Stretch{Dir: "/home/op/code/kite", Turns: []Turn{{At: at, Text: "we deploy on Fridays"}}}); err != nil {
		t.Fatal(err)
	}
	return prompt
}

func TestPromptsAreAsTheyWereWithEverythingOffAndInShadow(t *testing.T) {
	for _, k := range []string{"KARMAX_MEMORY_FACTCHECK", "KARMAX_MEMORY_PEOPLE_DIRS", "KARMAX_MEMORY_FACTS", "KARMAX_MEMORY_SKILLS"} {
		t.Setenv(k, "")
	}
	for _, v := range []string{"", "shadow"} { // shadow changes nothing that is saved
		t.Setenv("KARMAX_MEMORY_FACTCHECK", v)
		t.Setenv("KARMAX_MEMORY_SKILLS", "")
		golden(t, "extract.txt", extractPrompt(t))
		golden(t, "capture.txt", capturePrompt(t))
		t.Setenv("KARMAX_MEMORY_SKILLS", "1")
		golden(t, "capture_howtos.txt", capturePrompt(t))
	}
}

// With the fact check the prompts ask for a record; with people's folders
// alone, for the kind their files go by and nothing else.
func TestPromptsAskForARecordWithTheFactCheck(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", "shadow")
	for _, v := range []string{"", "shadow"} {
		t.Setenv("KARMAX_MEMORY_FACTCHECK", v)
		if p := extractPrompt(t); !strings.Contains(p, "\nkind: ") || !strings.Contains(p, `"kind":"…"`) || strings.Contains(p, "subject_type") {
			t.Errorf("people's folders, fact check %q:\n%s", v, p)
		}
	}
	t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", "")
	for _, v := range []string{"fields", "on"} {
		t.Setenv("KARMAX_MEMORY_FACTCHECK", v)
		for name, p := range map[string]string{"extract": extractPrompt(t), "capture": capturePrompt(t)} {
			for _, want := range []string{"\nkind: ", "\nsubject_type: ", "\nfield: ", `"kind":"…"`, `"subject_type":"…"`, `"field":"…"`, "employer"} {
				if strings.Count(p, want) != 1 {
					t.Errorf("%s, %s: %q is there %d times:\n%s", v, name, want, strings.Count(p, want), p)
				}
			}
			if strings.Contains(p, "%!") || strings.Contains(p, "%[") {
				t.Errorf("%s: a verb was left in the prompt:\n%s", name, p)
			}
		}
	}
}

func TestARecordIsReadFromTheModelsAnswer(t *testing.T) {
	ops, err := parseOps(`{"ops":[{"op":"add","fact":"Priya works at Contoso","subject":"Priya Raman","category":"relationship","kind":"Profile","subject_type":"person","field":"employer"},
		{"op":"add","fact":"Kite ships on Friday","subject":"Kite","category":"project","kind":"nonsense","subject_type":"planet","field":"mood"}]}`)
	if err != nil || len(ops) != 2 {
		t.Fatalf("%v %v", ops, err)
	}
	ps, err := parseProposals(`{"facts":[{"fact":"Kite deploys on Fridays","subject":"kite","basis":"said","kind":"rule","subject_type":"project","field":""}]}`)
	if err != nil || len(ps) != 1 {
		t.Fatalf("%v %v", ps, err)
	}
	h := newHarness(t, Config{})
	t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", "")
	t.Setenv("KARMAX_MEMORY_FACTCHECK", "fields")
	e, _ := h.s.entry(ops[0], memory.Source{})
	if want := (memory.RecordHint{Type: "person", Kind: "profile", Field: "employer"}); e.Record != want || e.Part != "" {
		t.Errorf("%+v, part %q", e.Record, e.Part)
	}
	if e, _ := h.s.entry(ops[1], memory.Source{}); e.Record != (memory.RecordHint{}) {
		t.Errorf("words outside the lists were kept: %+v", e.Record)
	}
	if got := memory.RecordOf("", ps[0].Kind, ps[0].RecordHints); got != (memory.RecordHint{Type: "project", Kind: "rule"}) {
		t.Errorf("%+v", got)
	}
	for _, v := range []string{"", "shadow"} {
		t.Setenv("KARMAX_MEMORY_FACTCHECK", v)
		if e, _ := h.s.entry(ops[0], memory.Source{}); e.Record != (memory.RecordHint{}) || e.Part != "" {
			t.Errorf("%q: %+v, part %q", v, e.Record, e.Part)
		}
	}
	t.Setenv("KARMAX_MEMORY_PEOPLE_DIRS", "on")
	if e, _ := h.s.entry(ops[0], memory.Source{}); e.Part != "profile" {
		t.Errorf("the folders lost their kind: %q", e.Part)
	}
}
