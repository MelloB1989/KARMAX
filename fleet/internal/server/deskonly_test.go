package server

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// deskOnlyWant is every route of a desk host, written out: what is served is
// decided here once more.
var deskOnlyWant = []string{
	"GET /v1", "GET /v1/whoami", "GET /v1/about",
	"GET /v1/access", "POST /v1/access", "GET /v1/access/log", "GET /v1/access/check", "POST /v1/access/check", "GET /v1/access/explain",
	"GET /v1/desk", "POST /v1/desk", "PATCH /v1/desk/{name}", "DELETE /v1/desk/{name}", "POST /v1/desk/{name}/tell",
	"GET /v1/desk/dirs", "GET /v1/desk/file", "POST /v1/desk/paste",
	"POST /v1/desk/workspaces", "PATCH /v1/desk/workspaces/{id}", "DELETE /v1/desk/workspaces/{id}",
	"GET /v1/term/{worker}",
	"GET /v1/chat/profiles", "GET /v1/chat/folders", "GET /v1/chat/sessions", "POST /v1/chat/sessions",
	"GET /v1/chat/sessions/{id}", "PATCH /v1/chat/sessions/{id}", "DELETE /v1/chat/sessions/{id}",
	"GET /v1/chat/sessions/{id}/stream", "GET /v1/chat/sessions/{id}/messages", "POST /v1/chat/sessions/{id}/messages",
	"DELETE /v1/chat/sessions/{id}/messages/{message}", "POST /v1/chat/sessions/{id}/messages/{message}/out",
	"GET /v1/chat/sessions/{id}/tools/{call}", "POST /v1/chat/sessions/{id}/answer", "POST /v1/chat/sessions/{id}/read",
	"POST /v1/chat/sessions/{id}/settings", "POST /v1/chat/sessions/{id}/stop",
}

func deskOnlyRig(t *testing.T) (*fake, http.Handler) {
	t.Helper()
	f := &fake{}
	return f, Handler(DeskOnly(WithDesk(f, &fakeDesk{})), Tokens{Full: "full"}, nil)
}

func routesOf(t *testing.T, h http.Handler) []string {
	t.Helper()
	var idx []Route
	if rec := do(t, h, "GET", "/v1", "full", ""); rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &idx) != nil {
		t.Fatalf("index: %d %s", rec.Code, rec.Body)
	}
	out := make([]string, len(idx))
	for i, r := range idx {
		out[i] = r.Route
	}
	return out
}

// Every route of a whole fleetd that is not a desk's is a 404 on a desk host,
// does nothing, and is not in its index.
func TestADeskHostHasTheDesksRoutesAlone(t *testing.T) {
	t.Parallel()
	f, h := deskOnlyRig(t)
	got := routesOf(t, h)
	slices.Sort(got)
	want := slices.Sorted(slices.Values(deskOnlyWant))
	if !slices.Equal(got, want) {
		t.Fatalf("the index is\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	_, whole := setup(t)
	all := routesOf(t, whole)
	for _, p := range want {
		if !slices.Contains(all, p) {
			t.Errorf("%s: a desk host's own, which fleetd does not have", p)
		}
	}
	for _, p := range all {
		if slices.Contains(want, p) {
			continue
		}
		method, path, _ := strings.Cut(p, " ")
		f.calls = nil
		rec := do(t, h, method, wildcard.ReplaceAllString(path, "x"), "full", "{}")
		if rec.Code != 404 && rec.Code != 405 || len(f.calls) > 0 {
			t.Errorf("%s: %d %s, did %q", p, rec.Code, rec.Body, f.calls)
		}
	}
	for _, path := range []string{"/v1/files?chat=x", "/v1/files/read?path=/etc/passwd", "/v1/x/anything", "/install.sh", "/dl/fleetctl-linux-amd64"} {
		if rec := do(t, h, "GET", path, "full", ""); rec.Code != 404 {
			t.Errorf("GET %s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

// The desk's own routes that fleetd gets later must be put on the list, or left out on purpose.
func TestEveryRouteOfTheDeskIsDecided(t *testing.T) {
	t.Parallel()
	_, whole := setup(t)
	for _, p := range routesOf(t, whole) {
		_, path, _ := strings.Cut(p, " ")
		if one := "/v1/chat/sessions/{id}/"; strings.HasPrefix(path, one+"access") || path == one+"backup" {
			continue // a devpod's, which is a chat with an agent
		}
		if (strings.HasPrefix(path, "/v1/desk") || strings.HasPrefix(path, "/v1/chat/sessions") || strings.HasPrefix(path, "/v1/access")) && !deskRoutesOnly[p] {
			t.Errorf("%s is not served by a desk host: put it in deskRoutesOnly, or make it an exception here", p)
		}
	}
}

// Without a token a client learns that it is a desk host, and nothing of it.
func TestADeskHostSaysItsKind(t *testing.T) {
	t.Parallel()
	_, h := deskOnlyRig(t)
	_, whole := setup(t)
	for _, k := range []struct {
		h    http.Handler
		want any
	}{{h, "desk"}, {whole, nil}} {
		var got map[string]any
		rec := do(t, k.h, "GET", "/healthz", "", "")
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil || got["kind"] != k.want {
			t.Errorf("healthz: %d %s, want kind %v", rec.Code, rec.Body, k.want)
		}
	}
	var me map[string]any
	if rec := do(t, h, "GET", "/v1/whoami", "full", ""); json.Unmarshal(rec.Body.Bytes(), &me) != nil || me["memory"] != nil {
		t.Errorf("whoami offers a memory: %s", rec.Body)
	}
	if rec := do(t, h, "GET", "/v1/desk", "", ""); rec.Code != 401 {
		t.Errorf("the desk without a token: %d", rec.Code)
	}
}

// The second half of the promise: a request by another name than the host's is refused on every route.
func TestADeskHostTakesNoOtherName(t *testing.T) {
	t.Skip("task desk-hostname builds the check of the Host header for all of fleetd; it is merged here when it is there")
}
