package server

import (
	"bufio"
	"io"
	"log"
	"net"
	"net/http"

	"github.com/MelloB1989/karmax/fleet/internal/panics"
)

// recovered answers a panic of h with a 500 and a line in the log. A response
// already begun can say nothing more: its connection is cut.
func recovered(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := &begunWriter{ResponseWriter: w}
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			if p == http.ErrAbortHandler {
				panic(p)
			}
			panics.Log(r.Method+" "+clip(r.URL.Path), log.Printf, p)
			if b.begun {
				panic(http.ErrAbortHandler)
			}
			clear(w.Header())
			writeErr(w, http.StatusInternalServerError, panics.ErrPanicked)
		}()
		h.ServeHTTP(b, r)
	})
}

// begunWriter remembers whether a response was begun, or its connection taken.
type begunWriter struct {
	http.ResponseWriter
	begun bool
}

func (b *begunWriter) Unwrap() http.ResponseWriter { return b.ResponseWriter }

func (b *begunWriter) WriteHeader(code int) {
	if code >= 200 || code == http.StatusSwitchingProtocols {
		b.begun = true
	}
	b.ResponseWriter.WriteHeader(code)
}

func (b *begunWriter) Write(p []byte) (int, error) {
	b.begun = true
	return b.ResponseWriter.Write(p)
}

// ReadFrom keeps sendfile for downloads.
func (b *begunWriter) ReadFrom(r io.Reader) (int64, error) {
	b.begun = true
	return io.Copy(b.ResponseWriter, r)
}

// Hijack is for the websockets, whose library does not look at Unwrap.
func (b *begunWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	c, rw, err := http.NewResponseController(b.ResponseWriter).Hijack()
	if err == nil {
		b.begun = true
	}
	return c, rw, err
}
