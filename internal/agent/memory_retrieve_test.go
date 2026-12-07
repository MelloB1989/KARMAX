package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
)

// fakeRecall is one memory: what a search finds, what its agent answers, and
// what it was asked.
type fakeRecall struct {
	hits     []memory.SearchResult
	answer   memory.Answered
	answerOn error

	searches []memory.SearchOpts
	asked    []string
}

func (f *fakeRecall) SearchSemanticWith(_ string, _ int, opts memory.SearchOpts) ([]memory.SearchResult, error) {
	f.searches = append(f.searches, opts)
	return f.hits, nil
}

func (f *fakeRecall) Answer(_ context.Context, q string, _ int) (memory.Answered, error) {
	f.asked = append(f.asked, q)
	return f.answer, f.answerOn
}

func dated(id, text string, happened time.Time) memory.SearchResult {
	return memory.SearchResult{Entry: memory.MemoryEntry{ID: id, Content: text, OccurredAt: happened, CreatedAt: happened.Add(time.Hour)}}
}

// retrieveTool is memory.retrieve over the given memories, counting what its
// retriever sub-agent was asked.
func retrieveTool(asked *[]string, windows *[]memory.Window, fail error, stores ...recallIn) *memoryRetrieveTool {
	return &memoryRetrieveTool{
		read: func(context.Context) []recallIn { return stores },
		retriever: func(ctx context.Context, q string) (string, error) {
			*asked = append(*asked, q)
			*windows = append(*windows, memory.WindowFrom(ctx))
			return "the retriever's answer", fail
		},
	}
}

func output(t *testing.T, tool *memoryRetrieveTool, in map[string]any) map[string]any {
	t.Helper()
	res, err := tool.Execute(context.Background(), in)
	if err != nil || res.IsError {
		t.Fatalf("err %v, tool error %q", err, res.Error)
	}
	out, _ := res.Output.(map[string]any)
	return out
}

// Asked plainly, memory.retrieve is a search and nothing else: no agent of
// either kind is started, and each memory comes back with its dates.
func TestMemoryRetrieveIsADirectSearchUnlessAskedForMore(t *testing.T) {
	org := &fakeRecall{hits: []memory.SearchResult{dated("facts/projects/harbour.md", "The harbour review moved to Friday.", time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC))}}
	var asked []string
	var windows []memory.Window
	tool := retrieveTool(&asked, &windows, nil, recallIn{store: org, label: "org"})
	for _, in := range []map[string]any{{"query": "harbour review"}, {"query": "harbour review", "agentic": false}, {"query": "harbour review", "agentic": "no"}} {
		out := output(t, tool, in)
		text, _ := out["results"].(string)
		if out["mode"] != "search" || !strings.Contains(text, "The harbour review moved to Friday.") {
			t.Fatalf("%v: output %v", in, out)
		}
		if !strings.Contains(text, "facts/projects/harbour.md (org, happened 2026-11-02, stored ") {
			t.Errorf("the memory is not listed with whose it is and its dates: %q", text)
		}
	}
	if len(org.asked) != 0 || len(asked) != 0 || len(org.searches) != 3 {
		t.Errorf("store agent asked %d times, retriever %d, searches %d; want 0, 0, 3", len(org.asked), len(asked), len(org.searches))
	}
}

// A time range narrows the direct search itself.
func TestMemoryRetrieveSearchesWithinTheRangeItIsGiven(t *testing.T) {
	org := &fakeRecall{}
	var asked []string
	var windows []memory.Window
	out := output(t, retrieveTool(&asked, &windows, nil, recallIn{store: org, label: "org"}),
		map[string]any{"query": "harbour", "since": "2026-03-02", "until": "2026-03-04"})
	if len(org.searches) != 1 || org.searches[0].Since.IsZero() || !org.searches[0].Until.After(org.searches[0].Since.Add(48*time.Hour)) {
		t.Fatalf("searched with %+v", org.searches)
	}
	if out["results"] != "no matching memories" {
		t.Errorf("output %v", out)
	}
}

// agentic=true asks the store's own agent, once, and returns its answer with
// the dated memories it rests on. The direct search is not also paid for.
func TestMemoryRetrieveAsksTheStoresAgentWhenToldTo(t *testing.T) {
	for _, flag := range []any{true, "true"} {
		org := &fakeRecall{answer: memory.Answered{Answer: "It moved to Friday, after the audit slipped.", Steps: 3,
			Sources: []memory.SearchResult{dated("facts/projects/harbour.md", "The harbour review moved to Friday.", time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC))}}}
		var asked []string
		var windows []memory.Window
		out := output(t, retrieveTool(&asked, &windows, nil, recallIn{store: org, label: "org"}),
			map[string]any{"query": "why did the harbour review move?", "agentic": flag})
		if out["mode"] != "agentic" || out["answer"] != "It moved to Friday, after the audit slipped." || out["results"] != out["answer"] || out["searches"] != 3 {
			t.Fatalf("output %v", out)
		}
		if src, _ := out["sources"].(string); !strings.Contains(src, "happened 2026-11-02") || !strings.Contains(src, "The harbour review moved to Friday.") {
			t.Errorf("the answer came without its dated sources: %q", src)
		}
		if len(org.asked) != 1 || len(org.searches) != 0 || len(asked) != 0 {
			t.Errorf("store agent asked %d times, searches %d, retriever %d; want 1, 0, 0", len(org.asked), len(org.searches), len(asked))
		}
	}
}

// The store's agent reads one memory and takes no time range. A question with
// a range, or asked while helping somebody, goes to KARMAX's retriever, which
// honours both.
func TestAnAgenticQuestionTheStoresAgentCannotTakeGoesToTheRetriever(t *testing.T) {
	org, theirs := &fakeRecall{}, &fakeRecall{}
	var asked []string
	var windows []memory.Window
	out := output(t, retrieveTool(&asked, &windows, nil, recallIn{store: org, label: "org"}),
		map[string]any{"query": "what was agreed?", "agentic": true, "since": "2026-03-02"})
	if out["answer"] != "the retriever's answer" || out["results"] != out["answer"] || len(org.asked) != 0 || len(asked) != 1 {
		t.Fatalf("output %v, store agent asked %d, retriever %d", out, len(org.asked), len(asked))
	}
	if windows[0].Since.IsZero() || !strings.Contains(asked[0], "Only memories about events since 2026-03-02") {
		t.Errorf("the range did not reach the retriever: window %+v, question %q", windows[0], asked[0])
	}

	asked, windows = nil, nil
	out = output(t, retrieveTool(&asked, &windows, nil, recallIn{store: org, label: "org"}, recallIn{store: theirs, label: "this person"}),
		map[string]any{"query": "what did they ask for?", "agentic": true})
	if out["answer"] != "the retriever's answer" || len(org.asked)+len(theirs.asked) != 0 || len(asked) != 1 {
		t.Errorf("output %v, store agents asked %d, retriever %d", out, len(org.asked)+len(theirs.asked), len(asked))
	}
}

// A store with no agent, or whose agent fails, is not the end of the
// question: the retriever takes it, and if that fails too the caller still
// gets the direct search, told what happened.
func TestAFailedAgenticSearchStillAnswers(t *testing.T) {
	org := &fakeRecall{answerOn: memory.ErrNoAgent,
		hits: []memory.SearchResult{dated("facts/projects/harbour.md", "The harbour review moved to Friday.", time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC))}}
	var asked []string
	var windows []memory.Window
	out := output(t, retrieveTool(&asked, &windows, nil, recallIn{store: org, label: "org"}), map[string]any{"query": "harbour", "agentic": true})
	if out["mode"] != "agentic" || out["answer"] != "the retriever's answer" || len(org.searches) != 0 {
		t.Fatalf("output %v, searches %d", out, len(org.searches))
	}

	out = output(t, retrieveTool(&asked, &windows, errors.New("the model is down"), recallIn{store: org, label: "org"}), map[string]any{"query": "harbour", "agentic": true})
	text, _ := out["results"].(string)
	note, _ := out["note"].(string)
	if out["mode"] != "search" || !strings.Contains(text, "The harbour review moved to Friday.") || !strings.Contains(note, "the model is down") {
		t.Errorf("output %v", out)
	}
}
