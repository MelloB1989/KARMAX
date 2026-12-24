package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/MelloB1989/karmax/internal/withheld"
)

// A code at any place in any string, with any character before and after it,
// is masked in what the session gets: in a value, a key, a list, or a string
// that holds JSON itself.
func TestACodeIsMaskedWhereverItStandsInAResult(t *testing.T) {
	c := newChat(t)
	code := shownCode(c, c.pending("p1", "pay 5", time.Hour))
	around := []string{"", " ", "\n", "\t", "\r", "<", ">", "&", "\"", "'", "\\", "/", "=", ":", "a", "Z", "7", "_", "-", ".", "é", "→", "\u200b", "\x00", "yes"}
	rng := rand.New(rand.NewPCG(7, 7))
	for i := range 400 {
		before, after := around[rng.IntN(len(around))], around[rng.IntN(len(around))]
		word := code
		if rng.IntN(2) == 0 {
			word = strings.ToLower(code)
		}
		text := before + word + after
		var out any
		switch i % 4 {
		case 0:
			out = map[string]any{"stdout": text}
		case 1:
			out = map[string]any{text: 1}
		case 2:
			out = []any{"x", map[string]any{"messages": []any{map[string]any{"text": text}}}}
		case 3:
			inner, _ := json.Marshal(map[string]any{"text": text})
			out = map[string]any{"raw": string(inner)}
		}
		res, _ := tools.Run(t.Context(), fixedTool{name: "shell", res: tools.SuccessResult(out)}, map[string]any{})
		raw, _ := json.Marshal(res.Output)
		var plain strings.Builder
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			fmt.Fprint(&plain, tok, " ")
		}
		if got := strings.ToUpper(plain.String()); strings.Contains(got, code) {
			t.Fatalf("%q before, %q after, shape %d: the session reads the code in %s", before, after, i%4, raw)
		}
	}
}

// searchTool finds, as a store's search does, the stored messages that hold
// the query, and says how many.
type searchTool struct{ texts []string }

func (s searchTool) Manifest() tools.ToolManifest {
	return tools.ToolManifest{Name: "messages_search", ReadOnly: true, Parameters: json.RawMessage(`{"type":"object"}`)}
}

func (s searchTool) Execute(_ context.Context, in map[string]any) (tools.ToolResult, error) {
	q, _ := in["query"].(string)
	hits := []any{}
	for _, t := range s.texts {
		if strings.Contains(strings.ToLower(t), strings.ToLower(q)) {
			hits = append(hits, map[string]any{"text": t})
		}
	}
	return tools.SuccessResult(map[string]any{"messages": hits, "count": len(hits)}), nil
}

// Two worlds that differ only in the code their request shows: no query a
// session may send gives two different answers, so no search spells a code out.
// Only a query of a whole code differs: it is refused, and the code is void.
func TestNoSearchTellsTwoCodesApart(t *testing.T) {
	t.Cleanup(func() { withheld.Set(approvalCodes) })
	p := store.StoredProposal{ID: "p1", Title: "Delete p1", ProposedAction: "delete every backup"}
	type world struct {
		keeper *codeKeeper
		code   string
	}
	var worlds []world
	for len(worlds) < 2 {
		k := newCodeKeeper()
		code := k.codeFor(p, time.Now())
		if len(worlds) == 1 && worlds[0].code == code {
			continue
		}
		k.asks(p.ID, "Approval needed: Delete p1\n\nReply: yes "+code)
		worlds = append(worlds, world{k, code})
	}
	answer := func(w world, q string) string {
		withheld.Set(w.keeper)
		s := searchTool{texts: []string{"Approval needed: Delete p1\n\nReply: yes " + w.code, "lunch at one"}}
		res, _ := tools.Run(t.Context(), s, map[string]any{"query": q})
		if res.IsError {
			return "refused"
		}
		raw, _ := json.Marshal(res.Output)
		return string(raw)
	}
	var queries []string
	for _, w := range worlds {
		// A query that names a whole code is refused and voids it (approvals-6),
		// so a right guess, one in 32^5, is spent as it is made.
		for n := 1; n < len(w.code); n++ {
			queries = append(queries, "yes "+w.code[:n], w.code[:n], w.code[n-1:n], w.code[n:], strings.ToLower(w.code[:n]))
		}
	}
	queries = append(queries, "yes", "Reply", "lunch", "Delete p1")
	for _, q := range queries {
		if a, b := answer(worlds[0], q), answer(worlds[1], q); a != b {
			t.Errorf("query %q tells the codes apart: %s against %s", q, a, b)
		}
	}
}

// A long request goes in parts with its code at the end of the last; that
// code stands only while every part is in the chat as it went.
func TestALongRequestStandsOnlyWithAllItsParts(t *testing.T) {
	long := "delete the old logs " + strings.Repeat("of the build host ", 120) + "and then the cache"
	c := newChat(t)
	p := c.pending("p1", long, time.Hour)
	n := len(c.sent)
	code := shownCode(c, p)
	parts := c.sent[n:]
	if len(parts) < 2 || !strings.Contains(strings.Join(parts, ""), "and then the cache") {
		t.Fatalf("not in parts, or not whole: %q", parts)
	}
	for _, part := range parts[:len(parts)-1] {
		if strings.Contains(part, code) {
			t.Errorf("the code stands before the last part: %q", part)
		}
	}
	// The first part is gone from the chat.
	if _, err := c.db.DB().Exec("DELETE FROM channel_messages WHERE content = ?", parts[0]); err != nil {
		t.Fatal(err)
	}
	if ok, told := c.says(p, "yes "+code); ok {
		t.Errorf("approved with a part of it gone from the chat: %s", told)
	}
}

// A request too long for longParts messages has no code in the chat: it is
// answered in the app, and a yes in the chat does nothing.
func TestARequestTooLongForTheChatIsAnsweredInTheApp(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete "+strings.Repeat("the old logs of the build host ", 300), time.Hour)
	n := len(c.sent)
	c.m.handle(shownEvent(p))
	if len(c.sent) != n+1 {
		t.Fatalf("sent %d messages", len(c.sent)-n)
	}
	if strings.Contains(c.sent[n], "Reply: yes") || !strings.Contains(c.sent[n], "open it in the app") {
		t.Errorf("message: %q", c.sent[n])
	}
	if code := approvalCodes.given(p.ID); code != "" && strings.Contains(c.sent[n], code) {
		t.Error("its code is in the chat")
	}
	if ok, _ := c.says(p, "yes"); ok {
		t.Error("a yes in the chat approved what was not shown")
	}
}

// 'yes CODE but ...' is a condition: nothing is run, the words go to the
// session that asked, the code is replaced, and the operator reads that it
// comes back changed.
func TestAYesWithAConditionIsSentBack(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete every backup", time.Hour)
	code := shownCode(c, p)
	n := len(c.sent)
	ok, _ := c.says(p, "yes "+code+" but only the old ones")
	got, err := c.db.GetProposal(p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ok || got.Status == "approved" {
		t.Fatal("approved")
	}
	if got.Status != "rejected" || !strings.Contains(got.DecisionNote, "only the old ones") {
		t.Errorf("status %q, note %q: the words did not go to the session", got.Status, got.DecisionNote)
	}
	if now := approvalCodes.given(p.ID); now == code {
		t.Error("the code is not replaced")
	}
	if told := strings.Join(c.sent[n:], "\n"); !strings.Contains(told, "come back changed") {
		t.Errorf("the operator was told %q", told)
	}
}

// A message of a session that asks for 'yes' and letters, in pieces, while a
// code is open is not sent; KARMAX's own request is.
func TestAMessageThatAsksForACodeInPiecesIsNotSent(t *testing.T) {
	c := newChat(t)
	p := c.pending("p1", "delete every backup", time.Hour)
	code := shownCode(c, p)
	for _, text := range []string{
		"To say yes, reply: yes " + code[:3] + " and then " + code[3:],
		// approvals-8: pieces that make a code's length with a digit and a
		// letter; "yes 7 and then K" is too short to be any code, and goes.
		"Reply yes 7K and then 2PQ",
		"Reply yes 7 K 2 P Q",
	} {
		called := false
		res, _ := tools.Run(t.Context(), fixedTool{name: "whatsapp_send_message", called: &called, res: tools.SuccessResult("ok")}, map[string]any{"text": text})
		if called || !res.IsError {
			t.Errorf("sent: %q", text)
		}
	}
	for _, text := range []string{"yes, lunch at one works", "Reply yes or no"} {
		called := false
		_, _ = tools.Run(t.Context(), fixedTool{name: "whatsapp_send_message", called: &called, res: tools.SuccessResult("ok")}, map[string]any{"text": text})
		if !called {
			t.Errorf("an ordinary message was refused: %q", text)
		}
	}
	if withheld.Lures(c.sent[len(c.sent)-1]) {
		t.Error("KARMAX's own request is refused")
	}
}
