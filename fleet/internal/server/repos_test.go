package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
)

func (f *fake) Repos() ([]fleetapi.RepoState, error) {
	return []fleetapi.RepoState{{Name: "app", State: "untrusted", Reason: "config sets url.<sha256:ab>.insteadof"}}, nil
}

func (f *fake) RepoConfig(name string) (fleetapi.RepoConfig, error) {
	return fleetapi.RepoConfig{Name: name, Keys: []string{"config: core.bare=false"}, Digest: "d1"}, nil
}

func (f *fake) TrustRepo(name, by, digest string, _ time.Time) (fleetapi.RepoState, error) {
	f.calls = append(f.calls, "trust "+name+" "+by+" "+digest)
	return fleetapi.RepoState{Name: name, State: "trusted", TrustedBy: by}, nil
}

func TestRepoTrustIsTheOperatorsOwn(t *testing.T) {
	t.Parallel()
	f := &fake{}
	h := Handler(f, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	rec := do(t, h, "GET", fleetapi.PathRepos, "full", "")
	var rs []fleetapi.RepoState
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &rs) != nil || len(rs) != 1 || rs[0].State != "untrusted" {
		t.Fatalf("ls: %d %s", rec.Code, rec.Body)
	}
	op := `{"repo":"app","from":"operator","digest":"d1"}`
	for _, tok := range []string{"relay", "console"} {
		for _, c := range []struct{ method, path, body string }{{"GET", fleetapi.PathRepos, ""}, {"GET", fleetapi.PathRepoConfig + "?repo=app", ""}, {"POST", fleetapi.PathRepoTrust, op}} {
			if rec := do(t, h, c.method, c.path, tok, c.body); rec.Code != 403 {
				t.Errorf("%s %s: %d %s", tok, c.path, rec.Code, rec.Body)
			}
		}
	}
	// A session that is not the operator's own, an agent with its identity,
	// is refused even with the full token.
	if rec := do(t, h, "POST", fleetapi.PathRepoTrust, "full", `{"repo":"app","from":"lead-p1"}`); rec.Code != 403 {
		t.Errorf("a lead: %d %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequest("POST", fleetapi.PathRepoTrust, strings.NewReader(op))
	req.Header.Set("Authorization", "Bearer full")
	req.Header.Set(identity.Header, "agent-03.x")
	arec := httptest.NewRecorder()
	h.ServeHTTP(arec, req)
	if arec.Code != 403 {
		t.Errorf("an agent's identity: %d %s", arec.Code, arec.Body)
	}
	if len(f.calls) != 0 {
		t.Fatalf("trusted for a refused caller: %v", f.calls)
	}
	rec = do(t, h, "POST", fleetapi.PathRepoTrust, "full", op)
	var st fleetapi.RepoState
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &st) != nil || st.State != "trusted" || strings.Join(f.calls, ";") != "trust app operator d1" {
		t.Fatalf("operator: %d %s %v", rec.Code, rec.Body, f.calls)
	}
}
