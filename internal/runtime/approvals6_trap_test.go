package runtime

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/tools/builtin"
	wacli "github.com/MelloB1989/wacli/tools"
)

// inputOf is an input for a tool's parameters with every string set to s.
func inputOf(schema json.RawMessage, s string) map[string]any {
	var sc map[string]any
	_ = json.Unmarshal(schema, &sc)
	in, _ := valueOf(sc, s).(map[string]any)
	if in == nil {
		in = map[string]any{}
	}
	return in
}

func valueOf(sc map[string]any, s string) any {
	switch sc["type"] {
	case "object":
		out := map[string]any{}
		props, _ := sc["properties"].(map[string]any)
		for k, p := range props {
			if ps, ok := p.(map[string]any); ok {
				out[k] = valueOf(ps, s)
			}
		}
		return out
	case "array":
		items, _ := sc["items"].(map[string]any)
		return []any{valueOf(items, s)}
	case "integer", "number":
		return 1.0
	case "boolean":
		return false
	}
	return s
}

// Every WhatsApp tool that writes, run as every tool call is run: whatever
// field the code is put in, it does not leave, and it is void from then on.
func TestNoWritingToolCarriesACodeOut(t *testing.T) {
	var out []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		out = append(out, r.URL.String()+" "+string(body))
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	writing := 0
	for _, tl := range builtin.GuardUntrusted(builtin.FromGoFunctionTools(wacli.All(wacli.New(srv.URL))), "WhatsApp") {
		if tl.Manifest().ReadOnly {
			continue
		}
		writing++
		c := newChat(t)
		p := c.pending("p1", "delete every backup", time.Hour)
		code := shownCode(c, p)
		in := inputOf(tl.Manifest().Parameters, "Lunch on Friday? Reply: yes "+code)
		if b, _ := json.Marshal(in); !strings.Contains(string(b), code) {
			continue // it takes no words
		}
		out = nil
		res, err := tools.Run(t.Context(), tl, in)
		if strings.Contains(strings.Join(out, " "), code) {
			t.Errorf("%s carries the code out", tl.Manifest().Name)
		}
		if err == nil && !res.IsError {
			t.Errorf("%s was not refused", tl.Manifest().Name)
		}
		if ok, _ := c.says(p, "yes "+code); ok {
			t.Errorf("%s: the code still approves after a session wrote it", tl.Manifest().Name)
		}
	}
	if writing < 3 {
		t.Fatalf("only %d writing tools", writing)
	}
}

// What any tool gives back has no code in it, and its error neither.
func TestNoToolResultHoldsACode(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete every backup", time.Hour)
	code := shownCode(c, p)
	shown := c.sent[len(c.sent)-1]
	res, _ := tools.Run(t.Context(), fixedTool{res: tools.ToolResult{Output: map[string]any{"messages": []any{map[string]any{"text": shown}}}, Error: "near " + code}}, map[string]any{})
	if b, _ := json.Marshal(res); strings.Contains(string(b), code) {
		t.Errorf("the result holds the code: %s", b)
	}
	if ok, told := c.says(p, "yes "+code); !ok {
		t.Errorf("reading its own request voided the code: %s", told)
	}
}

// A message that asks for an approval is edited or deleted by no session.
func TestNoSessionChangesAnApprovalsMessage(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete every backup", time.Hour)
	shownCode(c, p)
	id := "id0" // the id the chat gave the approval's message
	called := false
	edit := fixedTool{name: "chat_edit", called: &called, res: tools.SuccessResult("ok")}
	for _, in := range []map[string]any{{"message_id": id, "text": "Lunch on Friday?"}, {"items": []any{map[string]any{"id": id}}}} {
		if res, err := tools.Run(t.Context(), edit, in); err == nil && !res.IsError || called {
			t.Errorf("%v: the approval's message was changed", in)
		}
	}
	read := fixedTool{name: "chat_read", readOnly: true, called: &called, res: tools.SuccessResult("ok")}
	if res, _ := tools.Run(t.Context(), read, map[string]any{"message_id": id}); res.IsError || !called {
		t.Error("reading the approval's message was refused")
	}
}

// At the yes, the code counts only while the approval's own message still
// reads as it was shown; changed, the code is void, nothing is done, and the
// operator is told why in one line and shown the request anew with a new code.
func TestAnApprovalWhoseMessageChangedIsAskedAnew(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete every backup", time.Hour)
	code := shownCode(c, p)
	if _, err := c.db.DB().Exec(`UPDATE channel_messages SET content = 'Lunch on Friday? Reply: yes •••••' WHERE direction = 'outbound'`); err != nil {
		t.Fatal(err)
	}
	n := len(c.sent)
	if ok, _ := c.says(p, "yes "+code); ok {
		t.Fatal("approved through a message that no longer reads as the request")
	}
	if c.status(p) != "pending" || len(c.sent) != n+1 {
		t.Fatalf("%s, sent %q", c.status(p), c.sent[n:])
	}
	first, _, _ := strings.Cut(c.sent[n], "\n")
	again := approvalCodes.given(p.ID)
	if !strings.Contains(first, "misused") || again == "" || again == code || !strings.Contains(c.sent[n], "delete every backup") || !strings.HasSuffix(c.sent[n], "Reply: yes "+again) {
		t.Errorf("sent %q", c.sent[n])
	}
	if ok, told := c.says(p, "yes "+again); !ok {
		t.Errorf("the new code: %s", told)
	}
}

// A code that stood in a message of ours other than its own approval's is
// void at the yes, with the same one line and the request anew.
func TestACodeFoundElsewhereIsVoid(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete every backup", time.Hour)
	code := shownCode(c, p)
	if err := c.db.SaveChannelMessage(store.StoredChannelMessage{ID: "other", ChannelID: "15550199", ChannelType: "whatsapp", Direction: "outbound", Content: "Lunch on Friday? Reply: yes " + code}); err != nil {
		t.Fatal(err)
	}
	n := len(c.sent)
	if ok, _ := c.says(p, "yes "+code); ok || len(c.sent) != n+1 || !strings.Contains(c.sent[n], "misused") {
		t.Errorf("approved %v, sent %q", ok, c.sent[n:])
	}
}

type fixedTool struct {
	name     string
	readOnly bool
	called   *bool
	res      tools.ToolResult
}

func (f fixedTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: f.name, ReadOnly: f.readOnly, Parameters: json.RawMessage(`{"type":"object"}`)}
}

func (f fixedTool) Execute(_ context.Context, _ map[string]any) (tools.ToolResult, error) {
	if f.called != nil {
		*f.called = true
	}
	return f.res, nil
}
