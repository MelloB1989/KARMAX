package server

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/archive"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// panicking is a fleet with a fault in what two of its routes call.
type panicking struct{ *fake }

func (panicking) Cleanup(context.Context, bool, time.Time) (fleetapi.CleanupReport, error) {
	var none *fleetapi.CleanupReport
	return *none, nil
}

func (panicking) Archives(time.Time) ([]*archive.Manifest, error) { panic("a fault\nof ours") }

// A handler's panic is a 500 and a line in the log, in its own goroutine
// (archives) and in one it waits for (cleanup), which net/http does not recover.
func TestAHandlersPanicIsA500(t *testing.T) {
	// Not parallel: it reads the process's log.
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	h := Handler(panicking{&fake{}}, Tokens{Full: "full"}, nil)
	for _, c := range []struct{ method, path, body, said string }{
		{"POST", "/v1/cleanup", "{}", "panic in the cleanup: "},
		{"GET", "/v1/archives", "", `panic in GET /v1/archives: "a fault\nof ours"`},
	} {
		logged.Reset()
		r := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
		r.Header.Set("Authorization", "Bearer full")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "its log says why") {
			t.Errorf("%s: %d %s", c.path, w.Code, w.Body)
		}
		if !strings.Contains(logged.String(), c.said) {
			t.Errorf("%s: logged %q", c.path, logged.String())
		}
	}
}

// A response already begun is cut, never ended as if it were whole.
func TestAPanicCutsAResponseBegun(t *testing.T) {
	// Not parallel: it silences the process's log.
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	srv := httptest.NewServer(recovered(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "half")
		_ = http.NewResponseController(w).Flush()
		panic("then no more")
	})))
	defer srv.Close()
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, err := io.ReadAll(resp.Body); err == nil {
		t.Fatalf("read to its end: %q", b)
	}
}
