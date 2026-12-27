package fleetctl

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Each event of an answer is with the client before the API writes the next:
// the engine holds nothing back, whatever the request has in it.
func TestEngineHoldsNoEventBack(t *testing.T) {
	var rules strings.Builder
	for i := range 400 {
		fmt.Fprintf(&rules, "- rule %d: item %d is handled on day %d by desk %d.\n", i, i*7, i%7+1, i%4+1)
	}
	use := func(id, file string) map[string]any {
		return map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "thinking", "thinking": "I look at it.", "signature": "c2ln"},
			map[string]any{"type": "tool_use", "id": id, "name": "Read", "input": map[string]any{"file_path": file}}}}
	}
	result := func(id string) map[string]any {
		return map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": id, "content": rules.String()}}}
	}
	ask := map[string]any{"role": "user", "content": "What do the files say?"}
	tools := []any{map[string]any{"name": "Read", "description": "Reads a file.", "input_schema": map[string]any{"type": "object", "properties": map[string]any{"file_path": map[string]any{"type": "string"}}}}}
	for name, body := range map[string]map[string]any{
		"plain":      {"messages": []any{ask}},
		"tool round": {"messages": []any{ask, use("toolu_1", "a.md"), result("toolu_1"), use("toolu_2", "b.md"), result("toolu_2")}, "tools": tools, "thinking": map[string]any{"type": "adaptive"}},
	} {
		for _, zip := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, gzip %v", name, zip), func(t *testing.T) {
				t.Parallel()
				read := make(chan struct{}, 1)
				upstream, hits := fakeAnthropic(t, func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					out, flush := io.Writer(w), w.(http.Flusher).Flush
					if zip {
						w.Header().Set("Content-Encoding", "gzip")
						z := gzip.NewWriter(w)
						defer z.Close()
						out, flush = z, func() { z.Flush(); w.(http.Flusher).Flush() }
					}
					event := func(s string) bool {
						kind, _, _ := strings.Cut(strings.TrimPrefix(s, `{"type":"`), `"`)
						fmt.Fprintf(out, "event: %s\ndata: %s\n\n", kind, s)
						flush()
						select {
						case <-read:
							return true
						case <-time.After(20 * time.Second):
						case <-r.Context().Done():
						}
						return false
					}
					ok := event(`{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[],"usage":{"input_tokens":5,"output_tokens":1}}}`) &&
						event(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
					for i := 0; ok && i < 40; i++ {
						ok = event(fmt.Sprintf(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"word %d "}}`, i))
					}
					_ = ok && event(`{"type":"message_stop"}`)
				})
				addr := startEngine(t, upstream)
				body["model"], body["max_tokens"], body["stream"] = "claude-test", 4096, true
				b, _ := json.Marshal(body)
				req, _ := http.NewRequestWithContext(t.Context(), "POST", "http://"+addr+"/v1/messages?beta=true", strings.NewReader(string(b)))
				for k, v := range claudeHeaders {
					req.Header.Set(k, v)
				}
				req.Header.Set("Accept-Encoding", "gzip")
				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				in := io.Reader(resp.Body)
				if resp.Header.Get("Content-Encoding") == "gzip" {
					if in, err = gzip.NewReader(resp.Body); err != nil {
						t.Fatal(err)
					}
				}
				n, lines := 0, bufio.NewScanner(in)
				for lines.Scan() {
					if strings.HasPrefix(lines.Text(), "data: ") {
						n++
						read <- struct{}{}
					}
				}
				if n != 43 {
					t.Errorf("%d of 43 events came before the next was written: %v", n, lines.Err())
				}
				t.Logf("sent on %d of %d bytes, %s", len(hits()[0].body), len(b), resp.Header.Get("x-cave-optimization"))
			})
		}
	}
}
