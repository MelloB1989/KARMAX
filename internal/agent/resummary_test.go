package agent

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
)

// A message is deleted after a compaction summed it up: the summary is made
// again before the next turn, and neither model is sent the words any more.
func TestTheModelNeverReadsADeletedMessageInASummary(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		asked = append(asked, string(body))
		mu.Unlock()
		text := "OK"
		if strings.Contains(string(body), "Summarize the following") {
			text = "ben eats at 1"
			if strings.Contains(string(body), "4471B") {
				text += "; the code is 4471B"
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"m","type":"message","role":"assistant","model":"claude-test","stop_reason":"end_turn",
"content":[{"type":"text","text":"`+text+`"}],"usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	defer srv.Close()
	t.Setenv("ANTHROPIC_BASE_URL", srv.URL)
	t.Setenv("ANTHROPIC_API_KEY", "k-test")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	a := replyTestAgent(t)
	a.def.ID = "a"
	m, err := NewMainModelSession(MainModelConfig{Provider: "anthropic", Model: "claude-test", MaxTokens: 100}, nil, a.store, "a", zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	a.summaryModel = NewSummaryModel(SummaryModelConfig{Provider: "anthropic", Model: "claude-test"}, zap.NewNop())
	const said = "the code is 4471B"
	ctx := comms.WithTurn(context.Background(), "m1")
	if _, _, err := m.ProcessMessageWithheld(withPlaces(ctx, "ana: "+said, []store.Place{{Event: "m1", Len: len("ana: " + said)}}), "ana: "+said, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{"ben: lunch at 1", "ben: or 2"} {
		if _, _, err := m.ProcessMessageWithheld(comms.WithTurn(context.Background(), "m2"), w, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	mark := m.Refresh()
	compacted, err := a.summaryModel.Compact(context.Background(), m.GetHistory(), mark, 2, a.store, "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	m.SetHistory(*compacted)
	if err := a.store.ScrubWords(store.Scrub{Chat: "C1", EventIDs: []string{"m1"}, Words: []string{said}, Since: time.Now().Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	asked = nil
	mu.Unlock()
	a.remakeSummaries(context.Background())
	if _, _, err := m.ProcessMessageWithheld(context.Background(), "and now?", nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(asked) != 2 || !strings.Contains(asked[1], "ben eats at 1") {
		t.Errorf("asked %q", asked)
	}
	for _, q := range asked {
		if strings.Contains(q, "4471B") {
			t.Errorf("the model is sent the deleted words: %s", q)
		}
	}
}

// Every message's place in a batch's prompt is where it stands.
func TestABatchKnowsWhereEachMessageStands(t *testing.T) {
	t.Setenv("KARMAX_COMMS_REVISIONS", "1")
	words := []string{"one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve"}
	for _, n := range []int{3, len(words)} { // each in full, and a line each
		batchStands(t, words[:n])
	}
}

func batchStands(t *testing.T, said []string) {
	t.Helper()
	var events []bus.Event
	for _, w := range said {
		events = append(events, bus.NewEvent(bus.EventCommsMessage, "a", map[string]any{"channel_id": "C1", "sender_name": "ana", "content": "word " + w}))
	}
	prompt, places := batchPlaces(events, nil)
	if len(places) != len(events) {
		t.Fatalf("%d places for %d messages", len(places), len(events))
	}
	stored := strings.TrimSpace(prompt)
	places = placesIn(withPlaces(context.Background(), prompt, places), stored)
	for i, p := range places {
		if before, after := stored[p.At-1], stored[p.At+p.Len:]; before != ' ' && before != '\n' || !strings.HasPrefix(after, "\n") || strings.Contains(stored[p.At:p.At+p.Len], "### ") {
			t.Errorf("message %d of %d stands across other text: %q", i, len(said), stored[p.At:p.At+p.Len])
		}
		words, _ := events[i].Payload["content"].(string)
		if at := stored[p.At : p.At+p.Len]; p.Event != events[i].ID || !strings.Contains(at, words) || strings.Count(at, "word ") != strings.Count(at, words) {
			t.Errorf("message %d stands at %q", i, at)
		}
	}
	if placesIn(withPlaces(context.Background(), prompt, places), "another text") != nil {
		t.Error("places in a text that is not the prompt")
	}
}
