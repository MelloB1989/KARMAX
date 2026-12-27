package fleetd

import (
	"net/http"
	"time"
)

// idleFor is how long a connection may wait for its next request. Clients of
// before keep one for two minutes: one that is closed first by fleetd may be
// closed under a request that is on its way.
const idleFor = 150 * time.Second

// newServer is an http.Server as each of fleetd's listeners has it. Both
// limits are of the time between requests: a long poll, a stream, a terminal
// and an upload take as long as they take.
func newServer(h http.Handler) *http.Server {
	return &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: idleFor}
}
