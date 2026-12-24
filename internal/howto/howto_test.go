package howto

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/pkg/loopkit"
	"go.uber.org/zap"
)

func deploy() memory.Howto {
	return memory.Howto{Name: "Deploy Kestrel", When: "a change is ready", Steps: []string{"Run make image"},
		Examples: []string{"ship kestrel", "put the build live", "release the new version"}}
}

// reading is a memory over a store that lists docs, newest first, and fails
// the test on any write.
func reading(t *testing.T, at time.Time, docs [][2]string) memory.Reader {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet && r.URL.Path != "/v1/namespaces" {
			t.Errorf("a dry run sent %s %s", r.Method, r.URL.Path)
		}
		var hits []any
		for _, d := range docs {
			doc := map[string]any{"path": d[0], "content": d[1], "updated_at": at.Unix()}
			if r.URL.Path == "/v1/memories" && r.URL.Query().Get("path") == d[0] {
				_ = json.NewEncoder(w).Encode(doc)
				return
			}
			hits = append(hits, doc)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"memories": hits})
	}))
	t.Cleanup(srv.Close)
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m := memory.NewManager("howtos", "ns", t.TempDir(), db, zap.NewNop())
	t.Cleanup(m.Stop)
	m.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns"})
	return m.As(memory.TheOperator)
}

func TestTheDryRunShowsWhatEachProcedureWouldBecome(t *testing.T) {
	mem := reading(t, time.Now().Add(-time.Hour), [][2]string{
		{"facts/context/a.md", "Deploying Kestrel\nmake image, then roll out"},
		{"facts/context/b.md", "Kestrel moved to Friday"},
		{"facts/context/c.md", "Renewing the certificate"},
		{"skills/howto/d.md", "Already a how-to"},
	})
	half := deploy()
	half.Name, half.Examples = "Renew the certificate", nil
	model := &Recorded{Other: []string{"Kestrel moved to Friday"},
		Forms: map[string]memory.Howto{"Deploying Kestrel": deploy(), "Renewing the certificate": half}}
	var out bytes.Buffer
	if err := DryRun(context.Background(), mem, model, 0, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"facts/context/a.md", "would become skills/howto/deploy-kestrel.md", "asked as: ship kestrel",
		"facts/context/c.md\n  not ready: how-to not saved: missing examples", "3 memories read, 2 are procedures, 1 of them not ready; nothing was written"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "b.md") {
		t.Errorf("a fact is listed:\n%s", out.String())
	}
	if err := DryRun(context.Background(), mem, &Recorded{}, 0, &out); !errors.Is(err, ErrNotRecorded) {
		t.Errorf("an answer that is not recorded was guessed: %v", err)
	}
}

func TestCompareTakesTheModelsAnswerAndNoOther(t *testing.T) {
	answer := "updates"
	m := New(func(_ context.Context, state any, qs loopkit.Questions) (*loopkit.Decision, error) {
		if len(qs) != 1 || state.(map[string]any)["told_now"] != "new text" {
			t.Errorf("asked %v about %v", qs, state)
		}
		return &loopkit.Decision{Answers: map[string]loopkit.Answer{"held_0": {Choice: answer}}}, nil
	}, nil)
	got, err := m.Compare(context.Background(), "new text", []string{"old text"})
	if err != nil || len(got) != 1 || got[0] != memory.VerdictUpdates {
		t.Fatalf("%v %v", got, err)
	}
	answer = "perhaps"
	if _, err := m.Compare(context.Background(), "new text", []string{"old text"}); err == nil {
		t.Error("an unknown answer was taken")
	}
}

func TestFormReadsTheReply(t *testing.T) {
	m := New(nil, func(context.Context, string) (string, error) {
		return "```json\n{\"name\":\"N\",\"when\":\"W\",\"steps\":[\"S\"],\"examples\":[\"A\",\"B\",\"C\"]}\n```", nil
	})
	h, err := m.Form(context.Background(), "x")
	if err != nil || h.Name != "N" || len(h.Examples) != 3 || h.Check() != nil {
		t.Fatalf("%+v %v", h, err)
	}
}

func TestADoubtWhetherATaskActsIsAYes(t *testing.T) {
	p, answered := 0.0, true
	m := New(func(context.Context, any, loopkit.Questions) (*loopkit.Decision, error) {
		d := &loopkit.Decision{Answers: map[string]loopkit.Answer{}}
		if answered {
			d.Answers["acts"] = loopkit.Answer{Noul: p}
		}
		return d, nil
	}, nil)
	for _, c := range []struct {
		p    float64
		want bool
	}{{0.05, false}, {0.4, true}, {0.9, true}} {
		p = c.p
		if got, err := m.Acts(context.Background(), "t", "h"); err != nil || got != c.want {
			t.Errorf("p=%v: %v %v", c.p, got, err)
		}
	}
	answered = false
	if _, err := m.Acts(context.Background(), "t", "h"); err == nil {
		t.Error("no answer was taken for one")
	}
}

func TestFromGivesOnlyACompleteProcedure(t *testing.T) {
	half := deploy()
	half.Steps = nil
	m := &Recorded{Other: []string{"a fact"}, Forms: map[string]memory.Howto{"whole": deploy(), "half": half}}
	for text, want := range map[string]bool{"whole": true, "half": false, "a fact": false} {
		if got, err := From(context.Background(), m, text); err != nil || (got != nil) != want {
			t.Errorf("%s: %+v %v", text, got, err)
		}
	}
	if _, err := From(context.Background(), m, "unknown"); err == nil {
		t.Error("a failed judgement was taken for no procedure")
	}
}
