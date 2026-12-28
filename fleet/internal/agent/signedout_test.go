package agent

import (
	"errors"
	"testing"
)

func TestARelayWhoseLoginIsRefusedSaysSo(t *testing.T) {
	t.Parallel()
	refused := `{"type":"assistant","error":"authentication_failed","message":{"content":[{"type":"text","text":"Please run /login"}]}}
{"type":"result","subtype":"success","is_error":true,"result":"Please run /login","api_error_status":401}`
	for name, tc := range map[string]struct {
		out  string
		want bool
	}{
		"refused":           {refused, true},
		"not logged in":     {notLoggedIn, true},
		"status alone":      {`{"type":"result","is_error":true,"result":"API Error","api_error_status":403}`, true},
		"a limit":           {accountLimit, false},
		"overloaded":        {`{"type":"result","is_error":true,"result":"API Error: 529","api_error_status":529}`, false},
		"no credit":         {noCredit, false},
		"words of its own":  {`{"type":"result","is_error":false,"result":"Please run /login","api_error_status":null}`, false},
		"sent all the same": {relaySaid("agent-03", "x", true) + refused, false},
	} {
		if err := sent([]byte(tc.out), "agent-03", "x"); errors.Is(err, ErrSignedOut) != tc.want {
			t.Errorf("%s: %v", name, err)
		}
	}
}
