package builtin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/memory"
)

// The files were written by 7c3a9fdf, before a record was asked for: never
// update them to make a change pass.
func TestIngestIsOfferedAsItWasWithTheFactCheckOffAndInShadow(t *testing.T) {
	for _, v := range []string{"", "shadow"} {
		t.Setenv("KARMAX_MEMORY_FACTCHECK", v)
		for name, howtos := range map[string]string{"manifest.json": "", "manifest_howtos.json": "1"} {
			t.Setenv("KARMAX_MEMORY_SKILLS", howtos)
			m := (&MemoryIngestTool{}).Manifest()
			got, err := json.Marshal([]string{m.Name, m.Description, string(m.Parameters)})
			if err != nil {
				t.Fatal(err)
			}
			p := filepath.Join("testdata", "ingest", name)
			if os.Getenv("UPDATE_PROMPT_GOLDEN") != "" {
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, got, 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			want, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Errorf("%s: the tool is not what it was, with the switch %q:\n%s", name, v, got)
			}
		}
	}
}

func TestIngestTakesARecordWithTheFactCheck(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_FACTCHECK", "fields")
	for howtos, kinds := range map[string]int{"": 8, "1": 9} {
		t.Setenv("KARMAX_MEMORY_SKILLS", howtos)
		var schema struct {
			Properties map[string]struct {
				Enum []string `json:"enum"`
			} `json:"properties"`
			Required []string `json:"required"`
		}
		if err := json.Unmarshal((&MemoryIngestTool{}).Manifest().Parameters, &schema); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{"subject", "subject_type", "kind", "field"} {
			if _, ok := schema.Properties[p]; !ok {
				t.Errorf("howtos %q: no %s", howtos, p)
			}
		}
		if got := schema.Properties["kind"].Enum; len(got) != kinds {
			t.Errorf("howtos %q: kinds %v", howtos, got)
		}
		if want := map[string]int{"": 2, "1": 0}[howtos]; len(schema.Required) != want {
			t.Errorf("howtos %q: required %v", howtos, schema.Required)
		}
	}
	in := map[string]any{"subject": "Priya Raman", "subject_type": "person", "kind": "profile", "field": "employer"}
	if got := recordGiven(in); got != (memory.RecordHint{Subject: "Priya Raman", Type: "person", Kind: "profile", Field: "employer"}) {
		t.Errorf("%+v", got)
	}
	for _, v := range []string{"", "shadow"} {
		t.Setenv("KARMAX_MEMORY_FACTCHECK", v)
		if got := recordGiven(in); got != (memory.RecordHint{}) {
			t.Errorf("%q: %+v", v, got)
		}
	}
}
