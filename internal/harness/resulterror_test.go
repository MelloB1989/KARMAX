package harness

import (
	"strings"
	"testing"
)

// The CLI flags a failed turn is_error while its subtype still says "success",
// and the reason is only in result. "harness error: success" named nothing.
func TestAFailedResultReportsItsRealMessage(t *testing.T) {
	cases := []struct {
		name string
		ev   event
		want string
	}{
		{"the message", event{Type: "result", Subtype: "success", IsError: true, Result: "Prompt is too long"},
			"harness error: Prompt is too long"},
		{"status and message", event{Type: "result", Subtype: "success", IsError: true, APIErrorState: "529", Result: "Overloaded"},
			"harness error: 529: Overloaded"},
		{"only a subtype", event{Type: "result", Subtype: "error_max_turns", IsError: true},
			"harness error: error_max_turns"},
		{"nothing said", event{Type: "result", Subtype: "success", IsError: true},
			"harness error: the turn failed and gave no reason"},
	}
	for _, c := range cases {
		var turn Turn
		turn.absorb(c.ev)
		if turn.Err == nil || turn.Err.Error() != c.want {
			t.Errorf("%s: Err = %v, want %q", c.name, turn.Err, c.want)
		}
	}
}

func TestALongFailureMessageIsBounded(t *testing.T) {
	var turn Turn
	turn.absorb(event{Type: "result", IsError: true, Result: strings.Repeat("é", 5000)})
	if n := len([]rune(turn.Err.Error())); n > 600 {
		t.Errorf("error is %d characters long", n)
	}
	if !strings.HasPrefix(turn.Err.Error(), "harness error: éé") || strings.ContainsRune(turn.Err.Error(), '\uFFFD') {
		t.Errorf("error was cut badly: %.60q", turn.Err.Error())
	}
}
