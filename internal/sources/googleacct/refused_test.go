package googleacct

import (
	"errors"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
)

// Only a clear refusal by Google lets a message be sent again.
func TestWhatIsAClearRefusal(t *testing.T) {
	for out, want := range map[string]bool{
		`{"error": {"code": 403, "message": "caller lacks permission"}}`: true,
		`googleapi: Error 400: Invalid To header, invalidArgument`:       true,
		`{"error":{"code":404,"message":"not found"}}`:                   true,
		`googleapi: Error 429: Too many requests`:                        true,
		`{"error":{"code":408,"message":"request timeout"}}`:             false,
		`{"error":{"code":503,"message":"backend error"}}`:               false,
		`googleapi: Error 500: Internal error encountered.`:              false,
		`Post "https://example.test": EOF`:                               false,
		`sent 450 bytes, then nothing`:                                   false,
		``:                                                               false,
	} {
		var says interface{ NotSent() bool }
		err := error(classify(Gws, "send", 1, nil, []byte(out), errors.New("exit status 1")))
		if !errors.As(err, &says) || says.NotSent() != want {
			t.Errorf("%q: refused %v, want %v", out, !want, want)
		}
	}
	for code, want := range map[string]bool{"channel_not_found": true, "ratelimited": true, "internal_error": false, "fatal_error": false, "": false} {
		if comms.SlackRefused(code) != want {
			t.Errorf("slack %q: refused %v, want %v", code, !want, want)
		}
	}
}
