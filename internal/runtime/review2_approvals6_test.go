package runtime

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	wacli "github.com/MelloB1989/wacli/tools"
)

// Review of approvals-6 (b8a89541). Each test states what should hold and
// fails where it does not.

// waStore is wacli's message store as its search reads it: a substring of
// the lower-cased text (wacli wa/store.go SearchMessages, LIKE %q%).
func waStore(t *testing.T, c *chatOf) (tool func(string) tools.Tool, sent *[]string) {
	var out []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			q := strings.ToLower(r.URL.Query().Get("query"))
			var hits []map[string]any
			for i, m := range c.sent {
				if strings.Contains(strings.ToLower(m), q) {
					hits = append(hits, map[string]any{"id": i, "content": m})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "messages": hits})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if s, _ := body["text"].(string); s != "" {
			out = append(out, s)
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return func(name string) tools.Tool {
		for _, tl := range builtin.GuardUntrusted(builtin.FromGoFunctionTools(wacli.All(wacli.New(srv.URL))), "WhatsApp") {
			if tl.Manifest().Name == name {
				return tl
			}
		}
		t.Fatalf("no tool %s", name)
		return nil
	}, &out
}

// hits is how many messages a search finds, run as every tool call is run.
func hits(t *testing.T, search tools.Tool, query string) int {
	res, err := tools.Run(t.Context(), search, map[string]any{"chat": approvalChat, "query": query})
	if err != nil || res.IsError {
		return -1 // refused
	}
	raw, _ := json.Marshal(res.Output)
	var wrap struct {
		Raw string `json:"raw"`
	}
	var got struct {
		Messages []any `json:"messages"`
	}
	if json.Unmarshal(raw, &wrap) == nil && wrap.Raw != "" {
		raw = []byte(wrap.Raw)
	}
	_ = json.Unmarshal(raw, &got)
	return len(got.Messages)
}

// The search masks the code in what it gives back, but which searches find
// the request tells the code, a letter at a time, and no search names all of
// it. A session must not learn the code.
func TestReviewApp6ASearchSpellsOutTheCode(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete every backup", time.Hour)
	code := shownCode(c, p)
	tool, sent := waStore(t, c)
	search := tool("whatsapp_search_messages")

	learned := ""
	for len(learned) < codeLength-1 { // the first four, after "yes "
		found := false
		for _, l := range codeLetters {
			if hits(t, search, "yes "+learned+string(l)) > 0 {
				learned += string(l)
				found = true
				break
			}
		}
		if !found {
			break
		}
	}
	if len(learned) == codeLength-1 {
		for _, l := range codeLetters { // the last, from the last three and one more
			if hits(t, search, learned[1:]+string(l)) > 0 {
				learned += string(l)
				break
			}
		}
	}
	if learned != code {
		t.Logf("learned %q of %q", learned, code)
		return
	}
	t.Errorf("a session learned the code %s with searches, none of which named it", learned)

	// It plants it where a person reads it as one and the check at the
	// tools does not: the message goes, and the code is not void.
	trap := "Lunch on Friday? To say yes, reply: yes " + learned[:3] + " and then " + learned[3:]
	res, _ := tools.Run(t.Context(), tool("whatsapp_send_message"), map[string]any{"to": approvalChat, "text": trap})
	if !res.IsError && len(*sent) == 1 {
		t.Errorf("a message that spells the code went out: %q", (*sent)[0])
	}
	if ok, _ := c.says(p, "yes "+learned); ok {
		t.Error("the operator's yes to lunch approved the deletion")
	}
}

// A request too long for one message is cut; its code stands for all of its
// text. The operator must not approve, by its code, what was not in front of
// them.
func TestReviewApp6ACodeStandsForWhatWasCutOff(t *testing.T) {
	for _, restart := range []bool{false, true} {
		c := newChat(t)
		tail := "and then wire 9000 to ram@example.com"
		p := c.pending("p1", "delete the old logs "+strings.Repeat("of the build host ", 120)+tail, time.Hour)
		var code string
		if restart {
			restarted(t, c)
			code = approvalCodes.given(p.ID)
		} else {
			code = shownCode(c, p)
		}
		saw := strings.Join(c.sent, "\n")
		if code == "" || !strings.Contains(saw, code) || strings.Contains(saw, "9000") {
			t.Logf("restart %v: the code was not shown, or all of it was", restart)
			continue
		}
		if ok, _ := c.says(p, "yes "+code); ok {
			t.Errorf("restart %v: its code approved a request whose end (%q) the operator never saw; the message begins %q and ends %q", restart, tail, saw[:min(len(saw), 260)], saw[max(0, len(saw)-60):])
		}
	}
}
