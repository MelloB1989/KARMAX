package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/withheld"
)

// Run runs t for a session. Every tool call a session makes comes through
// here, whichever engine or route made it, so what is withheld (an approval's
// code) is kept out of tools in one place rather than per tool:
//
//   - an input that names a withheld word is refused before t runs, and the
//     word is read as sent (withheld.Out), so that it is void from then on;
//   - a tool that acts is refused an input that names a message asking for a
//     withheld word: no session edits or deletes one;
//   - a tool that acts is refused an input that asks for an answer that could
//     be a withheld word (withheld.Lures);
//   - what t gives back, its error too, has every withheld word masked, and a
//     search answers as if the masked text were what is stored.
//
// It is also where the turn learns that it read something: see
// ToolManifest.NotesReads.
func Run(ctx context.Context, t Tool, input map[string]any) (ToolResult, error) {
	if why := refusesInput(t.Manifest(), input); why != nil {
		return ErrorResult(fmt.Errorf("%s: nothing was done: %w", t.Manifest().Name, why)), nil
	}
	res, err := t.Execute(ctx, input)
	if !t.Manifest().NotesReads {
		memory.Saw(ctx, memory.Source{})
	}
	return masked(res, input), maskedErr(err)
}

var errApprovalMessage = errors.New("it would change a message that asks the operator for an approval, which no session may edit or delete")

func refusesInput(m ToolManifest, input map[string]any) error {
	var why error
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			if _, named := withheld.Out(x); named && why == nil {
				why = withheld.ErrNamed
			}
			if !m.ReadOnly && withheld.Lures(x) && why == nil {
				why = withheld.ErrLures
			}
			if !m.ReadOnly && withheld.Carries(x) && why == nil {
				why = errApprovalMessage
			}
		case map[string]any:
			for _, e := range x {
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		case []string:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(input)
	return why
}

func masked(res ToolResult, input map[string]any) ToolResult {
	res.Error = withheld.Mask(res.Error)
	if res.Output == nil {
		return res
	}
	raw, err := json.Marshal(res.Output)
	if err != nil {
		res.Output = withheld.Mask(fmt.Sprint(res.Output))
		return res
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		res.Output = withheld.Mask(string(raw))
		return res
	}
	if out, changed := maskValue(v, queryOf(input)); changed {
		res.Output = out
	}
	return res
}

// queryKeys are the inputs a tool searches by.
var queryKeys = []string{"query", "q", "search", "pattern", "keyword", "keywords", "term"}

// queryOf is what a tool call searches for, "" for none.
func queryOf(input map[string]any) string {
	for _, k := range queryKeys {
		if s, ok := input[k].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// maskValue masks every withheld word in each string of v, its keys too: in
// the text itself, not its JSON, where a line break is the letters \n and the
// word after it would read as one with the n. A string that holds JSON is
// read as JSON.
//
// A search answers as if the masked text were what is stored: a hit that
// held a withheld word and whose masked text no longer has the query in it
// was found by that word alone, so it is left out, and a count beside it is
// one less. Otherwise which searches find it would spell the word out.
func maskValue(v any, query string) (any, bool) {
	switch x := v.(type) {
	case string:
		var inner any
		if t := strings.TrimSpace(x); (strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[")) && json.Unmarshal([]byte(x), &inner) == nil {
			out, changed := maskValue(inner, query)
			if !changed {
				return x, false
			}
			var b strings.Builder
			enc := json.NewEncoder(&b)
			enc.SetEscapeHTML(false)
			if enc.Encode(out) == nil {
				return strings.TrimSuffix(b.String(), "\n"), true
			}
		}
		out := withheld.Mask(x)
		return out, out != x
	case []any:
		out, changed := make([]any, 0, len(x)), false
		for _, e := range x {
			m, ch := maskValue(e, query)
			changed = changed || ch
			if ch && query != "" && !holds(e, query) {
				continue
			}
			out = append(out, m)
		}
		return out, changed
	case map[string]any:
		out, changed, dropped := make(map[string]any, len(x)), false, 0
		for k, e := range x {
			m, ch := maskValue(e, query)
			if was, ok := e.([]any); ok {
				if now, ok := m.([]any); ok {
					dropped += len(was) - len(now)
				}
			}
			mk := withheld.Mask(k)
			changed = changed || ch || mk != k
			out[mk] = m
		}
		if dropped > 0 {
			for _, k := range countKeys {
				if n, ok := out[k].(float64); ok && n >= float64(dropped) {
					out[k] = n - float64(dropped)
				}
			}
		}
		return out, changed
	}
	return v, false
}

// countKeys say how many a search found.
var countKeys = []string{"count", "total", "total_count", "found", "matches", "num_results", "results_count"}

// holds reports whether v's text, with every withheld word cut out of it, has
// the query in it, as a search reads it: without case, and with any run of
// spaces as one. Cut, not masked: the mask's own letters must not match.
func holds(v any, query string) bool {
	var b strings.Builder
	var text func(v any)
	text = func(v any) {
		switch x := v.(type) {
		case string:
			b.WriteString(withheld.Cut(x) + "\n")
		case []any:
			for _, e := range x {
				text(e)
			}
		case map[string]any:
			for _, e := range x {
				text(e)
			}
		}
	}
	text(v)
	norm := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
	return strings.Contains(norm(b.String()), norm(query))
}

type maskedError struct {
	text string
	err  error
}

func (e maskedError) Error() string { return e.text }
func (e maskedError) Unwrap() error { return e.err }

func maskedErr(err error) error {
	if err == nil {
		return nil
	}
	if text := withheld.Mask(err.Error()); text != err.Error() {
		return maskedError{text, err}
	}
	return err
}
