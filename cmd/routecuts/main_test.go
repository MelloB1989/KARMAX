package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/workroute"
)

// files writes a made-up day: a delivery, a lift, and each once more.
func files(t *testing.T) options {
	t.Helper()
	dir := t.TempDir()
	at := time.Date(2026, 1, 5, 9, 0, 0, 0, time.UTC)
	var events, labels bytes.Buffer
	for i, text := range []string{"the delivery is short", "the lift is stuck", "delivery: two boxes came", "lift works now", "delivery complete"} {
		at = at.Add(30 * time.Minute)
		e := bus.WithConversation(bus.NewEvent(bus.EventCommsMessage, "", map[string]any{
			"channel_type": "whatsapp", "channel_id": "ops", "karmax_channel_id": "acme", "account": "acme", "message_id": fmt.Sprintf("m%d", i),
			"sender_id": "u1", "sender_name": "Asha", "content": text, "is_group": true, "timestamp": at.Format(time.RFC3339)}),
			bus.Conversation{Channel: "whatsapp", ID: "acme/ops", Person: "Asha"})
		_ = json.NewEncoder(&events).Encode(map[string]any{"id": fmt.Sprintf("e%d", i), "kind": e.Kind, "at": at, "payload": e.Payload, "meta": e.Meta})
	}
	for _, l := range []string{`{"event":"e1","same":[]}`, `{"event":"e2","same":["e0"]}`, `{"event":"e3","same":["e1"]}`, `{"event":"e4","same":["e0"],"maybe":["e2"]}`} {
		labels.WriteString(l + "\n")
	}
	o := options{events: filepath.Join(dir, "e"), labels: filepath.Join(dir, "l"), cache: filepath.Join(dir, "a"), maxTokens: 1e6, policy: workroute.Tuned}
	for path, b := range map[string][]byte{o.events: events.Bytes(), o.labels: labels.Bytes()} {
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return o
}

// model joins what shares the word "delivery" at .9 and "lift" at .8.
func model(calls *int, fail int) askFunc {
	return func(_ context.Context, state any, _ jev.Questions) (*jev.Result, error) {
		*calls++
		if *calls == fail {
			return nil, errors.New("402")
		}
		raw, _ := json.Marshal(state)
		var st struct {
			NewEvent struct{ Says string } `json:"new_event"`
			Items    []struct {
				ID       string
				Messages []struct{ Says string }
			} `json:"open_items"`
		}
		_ = json.Unmarshal(raw, &st)
		res := &jev.Result{Model: "jev-test", Usage: jev.Usage{InputTokens: 100, OutputTokens: 5}, Answers: jev.Answers{"item": {Choice: "none"}}}
		for _, it := range st.Items {
			p := .1
			for word, is := range map[string]float64{"delivery": .9, "lift": .8} {
				if strings.Contains(st.NewEvent.Says, word) && strings.Contains(it.Messages[0].Says, word) {
					p = is
					res.Answers["item"] = jev.Answer{Choice: it.ID}
				}
			}
			res.Answers[it.ID] = jev.Answer{Noul: p}
		}
		return res, nil
	}
}

func TestCuts(t *testing.T) {
	o := files(t)
	do := func(ask askFunc) (string, error) {
		var out bytes.Buffer
		err := run(t.Context(), o, ask, &out)
		return out.String(), err
	}
	has := func(what, out string, all ...string) {
		t.Helper()
		for _, s := range all {
			if !strings.Contains(out, s) {
				t.Errorf("%s: no %q in\n%s", what, s, out)
			}
		}
	}

	out, err := do(nil)
	if err != nil {
		t.Fatal(err)
	}
	has("a dry run", out, "5 of 5 events do not say", "NOT asked: 4 questions", "missed    3 of    3")
	if _, err := os.Stat(o.cache); !errors.Is(err, os.ErrNotExist) {
		t.Error("a dry run wrote answers")
	}

	// It stops at the first failure, keeps what was paid, and goes on.
	calls := 0
	if _, err := do(model(&calls, 3)); err == nil || calls != 3 {
		t.Fatalf("%d calls, %v", calls, err)
	}
	// Unasked questions are priced at the real mean of those answered.
	if out, err = do(nil); err != nil {
		t.Fatal(err)
	}
	has("a dry run on two answers", out, "about 210 tokens at 105 each, the mean of the 2 answered ones")
	calls = 0
	out, err = do(model(&calls, 0))
	if err != nil {
		t.Fatal(err)
	}
	has("a run", out, "2 answers from the cache", fmt.Sprintf("%d calls paid for, %d tokens", calls, 105*calls))
	line := func(name string) string {
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, name) {
				return strings.TrimSpace(strings.TrimPrefix(l, name))
			}
		}
		t.Fatalf("no line %q in\n%s", name, out)
		return ""
	}
	has("the run's own cuts", line("this run"), "right    2", "missed    1 of    3", "right at least 100.0%")
	if line("join 0.84, after 0.70") != line("this run") {
		t.Errorf("the same cuts give other figures:\n%s", out)
	}
	has("a lower cut finds the lift", line("join 0.80, after 0.70"), "right    3", "missed    0 of    3")
	has("a higher one loses all", line("join 0.92, after 0.70"), "right    0", "missed    3 of    3")

	was := calls
	if out, err = do(nil); err != nil || calls != was || strings.Contains(out, "NOT asked") {
		t.Errorf("a second run asks again: %v\n%s", err, out)
	}

	o.maxTokens, o.cache = 1, o.cache+"2"
	if _, err := do(model(&calls, 0)); err == nil || !strings.Contains(err.Error(), "-max-tokens") || calls != was {
		t.Errorf("the token limit: %v, %d calls", err, calls-was)
	}
}
