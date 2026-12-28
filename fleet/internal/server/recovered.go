package server

import (
	"bufio"
	"io"
	"log"
	"net"
	"net/http"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/panics"
)

// recovered answers a panic of h with a 500 and a line in the log. A response
// already begun can say nothing more: its connection is cut. Every listener's
// handler is in it, so it also tells caches to keep no answer (noStore).
func recovered(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := &begunWriter{ResponseWriter: w, public: publicFile(r.URL.Path)}
		b.noStore(http.StatusOK) // for an answer that net/http begins itself: a flush, or none written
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
			writeErr(b, http.StatusInternalServerError, panics.ErrPanicked)
		}()
		h.ServeHTTP(b, r)
	})
}

// begunWriter remembers whether a response was begun, or its connection taken.
type begunWriter struct {
	http.ResponseWriter
	begun  bool
	public bool // a file that is the same for everybody
}

// publicFile says whether a path is the installer's or a build's: whoever asks gets the same.
func publicFile(path string) bool {
	return path == "/install.sh" || path == "/install.ps1" || path == "/install.yaml" || strings.HasPrefix(path, "/dl/")
}

// noStore is set as the answer begins, over what a handler, an extension or
// net/http made of the header: an answer is for the person who asked, and a
// phone that kept one showed it to the next person after a 304.
func (b *begunWriter) noStore(code int) {
	if !b.public || code >= 400 {
		b.Header().Set("Cache-Control", "no-store")
	}
}

func (b *begunWriter) Unwrap() http.ResponseWriter { return b.ResponseWriter }

func (b *begunWriter) WriteHeader(code int) {
	if !b.begun {
		b.noStore(code)
	}
	if code >= 200 || code == http.StatusSwitchingProtocols {
		b.begun = true
	}
	b.ResponseWriter.WriteHeader(code)
}

// begin is a body's first bytes with no WriteHeader before them: a 200.
func (b *begunWriter) begin() {
	if !b.begun {
		b.noStore(http.StatusOK)
	}
	b.begun = true
}

func (b *begunWriter) Write(p []byte) (int, error) {
	b.begin()
	return b.ResponseWriter.Write(p)
}

// ReadFrom keeps sendfile for downloads.
func (b *begunWriter) ReadFrom(r io.Reader) (int64, error) {
	b.begin()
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
