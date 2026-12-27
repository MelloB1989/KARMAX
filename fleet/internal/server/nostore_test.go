package server

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

var wildcard = regexp.MustCompile(`\{[^}]*\}`)

// ask sends one request and gives the answer as it was begun. A long wait or a stream ends soon.
func ask(h http.Handler, ip, token, method, path string, header ...string) *http.Response {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	r := httptest.NewRequest(method, "http://100.64.0.1:7878"+path, strings.NewReader("{}")).WithContext(ctx)
	r.RemoteAddr = ip + ":40000"
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	func() {
		defer func() { // a response already begun is cut
			if p := recover(); p != nil && p != http.ErrAbortHandler {
				panic(p)
			}
		}()
		h.ServeHTTP(rec, r)
	}()
	return rec.Result()
}

func kept(t *testing.T, what string, res *http.Response) {
	t.Helper()
	if got := res.Header.Values("Cache-Control"); len(got) != 1 || got[0] != "no-store" {
		t.Errorf("%s: %d with Cache-Control %q", what, res.StatusCode, got)
	}
}

// No cache keeps an answer of any route, whoever asks and whatever it says:
// a phone showed one person's board to another.
func TestNoAnswerIsStored(t *testing.T) {
	// Not parallel: it silences the process's log.
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	m := newMemberRig(t, "")
	routes := routeIndex(t, m.api)
	if len(routes) < 100 {
		t.Fatalf("%d routes", len(routes))
	}
	for _, rt := range routes {
		method, path, _ := strings.Cut(rt.Route, " ")
		path = wildcard.ReplaceAllString(path, "x")
		kept(t, "the operator's "+rt.Route, ask(m.api, "127.0.0.1", "full", method, path))
		kept(t, "a waiting "+rt.Route, ask(m.api, "127.0.0.1", "full", method, path+"?wait=10ms"))
		kept(t, "nobody's "+rt.Route, ask(m.api, "127.0.0.1", "", method, path))
		for _, ip := range []string{opIP, adaIP, eveIP, robotIP} {
			kept(t, ip+"'s "+rt.Route, ask(m.h, ip, "", method, path))
		}
	}
	for _, path := range []string{"/", "/v1/none", "/healthz"} {
		kept(t, path, ask(m.api, "127.0.0.1", "full", "GET", path))
		kept(t, path, ask(m.h, opIP, "", "GET", path))
	}
}

// What a handler, an extension or net/http does to the header changes nothing.
func TestNoStoreIsOverWhatAHandlerSets(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)
	for name, h := range map[string]http.HandlerFunc{
		"its own": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Cache-Control", "public, max-age=60")
			w.WriteHeader(304)
		},
		"with a body": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Cache-Control", "public")
			_, _ = io.WriteString(w, "x")
		},
		"cleared":        func(w http.ResponseWriter, _ *http.Request) { clear(w.Header()); w.WriteHeader(500) },
		"nothing":        func(http.ResponseWriter, *http.Request) {},
		"a flush":        func(w http.ResponseWriter, _ *http.Request) { _ = http.NewResponseController(w).Flush() },
		"a panic":        func(http.ResponseWriter, *http.Request) { panic("x") },
		"a file missing": func(w http.ResponseWriter, r *http.Request) { http.ServeFile(w, r, "/none/there") },
	} {
		kept(t, name, ask(recovered(h), "127.0.0.1", "", "GET", "/v1/x"))
	}
}

func TestAnUnchangedInboxIsNotStored(t *testing.T) {
	m := newNotifyRig(t)
	first := ask(m.h, adaIP, "", "GET", fleetapi.PathNotifications)
	kept(t, "the inbox", first)
	res := ask(m.h, adaIP, "", "GET", fleetapi.PathNotifications+"?wait=10ms", "If-None-Match", first.Header.Get("ETag"))
	if res.StatusCode != http.StatusNotModified {
		t.Fatalf("not a 304: %d", res.StatusCode)
	}
	kept(t, "a 304", res)
}

// The installer and the builds are everybody's.
func TestPublicFilesMayBeStored(t *testing.T) {
	dist := t.TempDir()
	if err := os.WriteFile(filepath.Join(dist, "fleetctl-linux-amd64"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := Tailnet(http.NotFoundHandler(), tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878", Dist: dist})
	for _, path := range []string{"/install.sh", "/install.ps1", "/dl/fleetctl-linux-amd64"} {
		res := ask(h, opIP, "", "GET", path)
		if got := res.Header.Get("Cache-Control"); res.StatusCode != 200 || got != "" {
			t.Errorf("%s: %d with Cache-Control %q", path, res.StatusCode, got)
		}
	}
	kept(t, "a build that is not there", ask(h, opIP, "", "GET", "/dl/none"))
}
