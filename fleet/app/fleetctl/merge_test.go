package fleetctl

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// mergeFleetd answers a merge as running, then as merged on the second look; it keeps what it was asked.
type mergeFleetd struct {
	mu    sync.Mutex
	asked []fleetapi.MergeRequest
	looks int
	gets  []string
}

func (m *mergeFleetd) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	mg := fleetapi.Merge{ID: 4, Project: "shop", Item: "cart", Branch: "fleet/agent-03/cart", State: "running", Review: "passed", CI: "pending"}
	switch r.Method {
	case "POST":
		var in fleetapi.MergeRequest
		_ = json.NewDecoder(r.Body).Decode(&in)
		m.asked = append(m.asked, in)
		if in.Queue {
			mg.State, mg.CI = "waiting", "pending"
		}
		_ = json.NewEncoder(w).Encode(mg)
	case "GET":
		m.gets = append(m.gets, r.URL.RawQuery)
		if m.looks++; m.looks >= 2 {
			mg.State, mg.CI, mg.MergeCommit = "merged", "passed", "abc123"
		}
		_ = json.NewEncoder(w).Encode([]fleetapi.Merge{mg})
	}
}

func mergeEnv(t *testing.T, h http.Handler) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	t.Setenv("FLEETD_URL", srv.URL)
	t.Setenv("FLEET_TOKEN", "full")
	t.Setenv("FLEET_AGENT_KEY", "")
	t.Setenv("FLEET_SANDBOX_KEY", "")
	t.Setenv("FLEET_AGENT", "lead-shop")
	mergePoll = time.Millisecond
}

func TestMergeQueueAsksForTheGatesOnly(t *testing.T) {
	fd := &mergeFleetd{}
	mergeEnv(t, fd)
	if err := mergeCmd([]string{"cart", "--project", "shop", "--queue"}); err != nil {
		t.Fatal(err)
	}
	if len(fd.asked) != 1 || !fd.asked[0].Queue || fd.asked[0].Task != "cart" || fd.asked[0].Project != "shop" || fd.asked[0].From != "lead-shop" {
		t.Fatalf("asked: %+v", fd.asked)
	}
	if len(fd.gets) != 0 {
		t.Fatalf("a queue waited: %v", fd.gets)
	}
}

func TestMergeWaitsWhileItsChecksRunAgain(t *testing.T) {
	fd := &mergeFleetd{}
	mergeEnv(t, fd)
	if err := mergeCmd([]string{"cart", "--project", "shop", "--json"}); err != nil {
		t.Fatal(err)
	}
	if len(fd.asked) != 1 || fd.asked[0].Queue || fd.looks != 2 || fd.gets[0] != "project=shop" {
		t.Fatalf("asked %+v, looked %d times: %v", fd.asked, fd.looks, fd.gets)
	}
}

func TestMergeTableShowsEachGate(t *testing.T) {
	var b bytes.Buffer
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	err := mergeTable(&b, []fleetapi.Merge{
		{ID: 1, Project: "shop", Item: "cart", Branch: "fleet/agent-03/cart", State: "waiting", Review: "failed", CI: "passed", Approval: 7,
			ReviewNote: "add a test", At: now.Add(-time.Minute)},
		{ID: 2, Project: "shop", Task: "t-9", Branch: "b", State: "merged", Review: "passed", CI: "skipped", MergeCommit: "0123456789abcdef", At: now},
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	out := b.String()
	for _, want := range []string{"ID", "APPROVAL", "cart", "waiting", "failed", "7", "review: add a test", "1m0s", "t-9", "at 0123456789ab"} {
		if !strings.Contains(out, want) {
			t.Errorf("table lacks %q:\n%s", want, out)
		}
	}
}

func TestMergeCancelAsksFleetdToEndTheMerge(t *testing.T) {
	var path string
	var in fleetapi.MergeRequest
	mergeEnv(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.Method + " " + r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&in)
		_ = json.NewEncoder(w).Encode(fleetapi.Merge{ID: 4, Project: "shop", Item: "cart", State: "cancelled"})
	}))
	if err := mergeCmd([]string{"cancel", "cart", "--project", "shop"}); err != nil {
		t.Fatal(err)
	}
	if path != "POST "+fleetapi.PathMerges+"/cancel" || in.Task != "cart" || in.Project != "shop" || in.Queue {
		t.Fatalf("asked %s %+v", path, in)
	}
}
