// Package panics keeps a panic in a goroutine from ending fleetd. net/http
// recovers a handler's own goroutine only, not those the handler starts.
package panics

import (
	"errors"
	"fmt"
	"runtime/debug"
)

// ErrPanicked is what whoever asked is told; the rest is in the log.
var ErrPanicked = errors.New("fleetd failed on this request: its log says why")

// Caught is f's error; when f panics, that is logged and it is ErrPanicked.
func Caught(what string, logf func(string, ...any), f func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			Log(what, logf, p)
			err = ErrPanicked
		}
	}()
	return f()
}

// Log writes a recovered panic to the log; call it where it was recovered.
func Log(what string, logf func(string, ...any), p any) {
	logf("panic in %s: %q\n%s", what, fmt.Sprint(p), debug.Stack())
}
