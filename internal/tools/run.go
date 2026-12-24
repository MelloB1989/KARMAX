package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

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
//   - what t gives back, its error too, has every withheld word masked.
func Run(ctx context.Context, t Tool, input map[string]any) (ToolResult, error) {
	if why := refusesInput(t.Manifest(), input); why != nil {
		return ErrorResult(fmt.Errorf("%s: nothing was done: %w", t.Manifest().Name, why)), nil
	}
	res, err := t.Execute(ctx, input)
	return masked(res), maskedErr(err)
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

func masked(res ToolResult) ToolResult {
	res.Error = withheld.Mask(res.Error)
	if res.Output == nil {
		return res
	}
	raw, err := json.Marshal(res.Output)
	if err != nil {
		res.Output = withheld.Mask(fmt.Sprint(res.Output))
		return res
	}
	if out := withheld.Mask(string(raw)); out != string(raw) {
		var v any
		if json.Unmarshal([]byte(out), &v) == nil {
			res.Output = v
		} else {
			res.Output = out
		}
	}
	return res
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
