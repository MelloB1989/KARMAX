package worktest_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/work/worktest"
)

// The fake and a real GitLoom must answer these the same. The real one is
// tried only with GITLOOM_STATE_URL and GITLOOM_STATE_KEY set; it is given
// the fake's namespace, and keys under a boundary of the run's own.
func TestStateContractFake(t *testing.T) {
	srv := worktest.NewStateServer(t, time.Now)
	contract(t, srv.URL, worktest.StateKey, worktest.StateNamespace)
}

func TestStateContractReal(t *testing.T) {
	base, key := os.Getenv("GITLOOM_STATE_URL"), os.Getenv("GITLOOM_STATE_KEY")
	if base == "" || key == "" {
		t.Skip("GITLOOM_STATE_URL and GITLOOM_STATE_KEY not set")
	}
	contract(t, base, key, worktest.StateNamespace)
}

type answer struct {
	status int
	body   map[string]any
}

func (a answer) code() string {
	e, _ := a.body["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

func contract(t *testing.T, base, key, ns string) {
	b := fmt.Sprintf("c%d", time.Now().UnixNano()) // this run's boundary
	call := func(method, path string, q url.Values, body, auth string) answer {
		t.Helper()
		if q == nil {
			q = url.Values{}
		}
		if _, ok := q["namespace"]; !ok {
			q.Set("namespace", ns)
		}
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, _ := http.NewRequest(method, base+path+"?"+q.Encode(), rd)
		if auth != "-" {
			if auth == "" {
				auth = key
			}
			req.Header.Set("Authorization", "Bearer "+auth)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var m map[string]any
		_ = json.NewDecoder(res.Body).Decode(&m)
		return answer{res.StatusCode, m}
	}
	put := func(k, ver, body string) answer {
		q := url.Values{}
		if ver != "" {
			q.Set("if_version", ver)
		}
		return call("PUT", "/v1/state/"+k, q, body, "")
	}
	row := func(extra string) string {
		return `{"boundary":"` + b + `","value":{"n":1},"expires_at":null` + extra + `}`
	}
	expect := func(what string, a answer, status int, code string) {
		t.Helper()
		if a.status != status || a.code() != code {
			t.Errorf("%s: %d %q %v, want %d %q", what, a.status, a.code(), a.body, status, code)
		}
	}
	past := `,"purge_after":"2020-01-01T00:00:00Z"`

	// Credentials: the gateway answers before the API, without the envelope.
	expect("no token", call("GET", "/v1/state", nil, "", "-"), 401, "")
	expect("bad token", call("GET", "/v1/state", nil, "", "gl_not_a_key"), 403, "")
	expect("unknown route", call("DELETE", "/v1/state/"+b+"/k/1", nil, "", ""), 404, "")

	// Keys and versions.
	expect("two segments", put(b+"/k", "0", row("")), 400, "invalid_key")
	expect("bad character", put(b+"/k/a%20b", "0", row("")), 400, "invalid_key")
	expect("no version", put(b+"/k/1", "", row("")), 428, "version_required")
	expect("bad version", put(b+"/k/1", "x", row("")), 400, "invalid_version")
	expect("negative version", put(b+"/k/1", "-1", row("")), 400, "invalid_version")
	expect("create", put(b+"/k/1", "0", row("")), 200, "")
	expect("escaped slashes", put(b+"%2Fk%2F2", "0", row("")), 200, "")
	expect("value naming another boundary", put(b+"/k/3", "0",
		`{"boundary":"`+b+`","value":{"boundary":"elsewhere"},"expires_at":null}`), 200, "")

	// A row past its purge time is gone at once: hidden, and created anew by
	// if_version=0 with its version going on.
	expect("create purged", put(b+"/k/4", "0", row(past)), 200, "")
	expect("get purged", call("GET", "/v1/state/"+b+"/k/4", nil, "", ""), 404, "state_not_found")
	a := put(b+"/k/4", "1", row(""))
	expect("replace purged by version", a, 409, "conflict")
	if cur, ok := a.body["current"]; !ok || cur != nil {
		t.Errorf("replace purged: current %v, want null", a.body["current"])
	}
	a = put(b+"/k/4", "0", row(""))
	if expect("recreate purged", a, 200, ""); a.body["version"] != float64(2) {
		t.Errorf("recreated purged row: version %v, want 2", a.body["version"])
	}

	// Listing: a bad limit is refused; a full page always has a cursor, even
	// when nothing follows, and the page after it is empty.
	for _, l := range []string{"0", "-5", "x"} {
		expect("limit "+l, call("GET", "/v1/state", url.Values{"limit": {l}}, "", ""), 400, "invalid_limit")
	}
	a = call("GET", "/v1/state", url.Values{"prefix": {b + "/"}, "limit": {"4"}}, "", "")
	items, _ := a.body["items"].([]any)
	if expect("list", a, 200, ""); len(items) != 4 || a.body["next"] != b+"/k/4" {
		t.Fatalf("full page: %d items, next %v", len(items), a.body["next"])
	}
	a = call("GET", "/v1/state", url.Values{"prefix": {b + "/"}, "limit": {"4"}, "after": {b + "/k/4"}}, "", "")
	items, _ = a.body["items"].([]any)
	if len(items) != 0 || a.body["next"] != "" {
		t.Errorf("page after the last: %v", a.body)
	}
	a = call("GET", "/v1/state", url.Values{"prefix": {b + "/"}, "limit": {"9"}}, "", "")
	if items, _ = a.body["items"].([]any); len(items) != 4 || a.body["next"] != "" {
		t.Errorf("short page: %d items, next %v", len(items), a.body["next"])
	}
}
