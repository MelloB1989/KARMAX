package server

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const fakeKey = "sk-test-0123456789abcdef"

func (f *fake) SecretPut(name string, value []byte, allowShort bool, _ time.Time) (string, error) {
	if name == "bad name" {
		return "", fmt.Errorf("%w: secret name %q", daemon.ErrBadInput, name)
	}
	f.calls = append(f.calls, fmt.Sprintf("put %s %d", name, len(value)))
	if allowShort {
		return "secret " + name + " is never redacted", nil
	}
	return "", nil
}
func (f *fake) SecretWarning(name string) string {
	if name == "pin" {
		return "secret pin is never redacted"
	}
	return ""
}
func (f *fake) Secrets(time.Time) ([]ledger.SecretInfo, error) {
	return []ledger.SecretInfo{{Name: "openai", Grants: []ledger.Grant{{Task: "T1"}}}}, nil
}
func (f *fake) SecretGrant(name, task, agent, by string, ttl time.Duration, _ time.Time) error {
	f.calls = append(f.calls, fmt.Sprintf("grant %s %s %s %s %s", name, task, agent, by, ttl))
	return nil
}
func (f *fake) SecretGrantLead(name, task, agent, by string, ttl time.Duration, _ time.Time) error {
	f.calls = append(f.calls, fmt.Sprintf("grant to a lead's %s %s %s %s %s", name, task, agent, by, ttl))
	return nil
}
func (f *fake) SecretRevoke(name, task, agent string) error {
	if task == "T9" {
		return fmt.Errorf("%w: %s is not granted to T9", daemon.ErrNoGrant, name)
	}
	f.calls = append(f.calls, fmt.Sprintf("revoke %s %s %s", name, task, agent))
	return nil
}
func (f *fake) SecretGrantProject(name, project, by string, ttl time.Duration, _ time.Time) error {
	f.calls = append(f.calls, fmt.Sprintf("grant %s project %s %s %s", name, project, by, ttl))
	return nil
}
func (f *fake) SecretRevokeProject(name, project string) error {
	f.calls = append(f.calls, fmt.Sprintf("revoke %s project %s", name, project))
	return nil
}
func (f *fake) SecretAudit(name string, since time.Time) ([]ledger.Release, error) {
	f.calls = append(f.calls, fmt.Sprintf("audit %q %s", name, since.UTC().Format(time.RFC3339)))
	return []ledger.Release{{ID: 1, At: time.Unix(0, 0), Secret: "openai", Agent: "agent-02", Task: "T1", Via: "exec"}}, nil
}
func (f *fake) SecretRemove(name string) error {
	if name == "gone" {
		return fmt.Errorf("%w: gone", ledger.ErrNoSecret)
	}
	f.calls = append(f.calls, "rm "+name)
	return nil
}
func (f *fake) SecretRead(agent, name string, _ time.Time) ([]byte, error) {
	f.calls = append(f.calls, "read "+agent+" "+name)
	return []byte(fakeKey), nil
}

func putBody(name string) string {
	return fmt.Sprintf(`{"name":%q,"value":%q}`, name, base64.StdEncoding.EncodeToString([]byte(fakeKey)))
}

// The full scope keeps and grants secrets; nobody else touches them, and an
// agent reads one only as the agent its identity proves.
func TestSecretRoutesAreTheFullScopesAndAnAgentReadsOnlyAsAVerifiedAgent(t *testing.T) {
	t.Parallel()
	f, h := setup(t)
	routes := []struct{ method, path, body string }{
		{"POST", "/v1/secrets", putBody("openai")},
		{"GET", "/v1/secrets", ""},
		{"POST", "/v1/secrets/openai/grant", `{"task":"T1"}`},
		{"POST", "/v1/secrets/openai/revoke", `{"task":"T1"}`},
		{"POST", "/v1/secrets/openai/grant", `{"project":"karmax"}`},
		{"POST", "/v1/secrets/openai/revoke", `{"project":"karmax"}`},
		{"GET", "/v1/secrets/audit", ""},
		{"DELETE", "/v1/secrets/openai", ""},
	}
	for _, r := range routes {
		for _, tok := range []string{"relay", "console"} {
			if rec := do(t, h, r.method, r.path, tok, r.body); rec.Code != 403 {
				t.Errorf("%s %s as %s: %d", r.method, r.path, tok, rec.Code)
			}
		}
		if rec := do(t, h, r.method, r.path, "full", r.body); rec.Code != 200 {
			t.Errorf("%s %s as full: %d %s", r.method, r.path, rec.Code, rec.Body)
		}
	}
	// A relay token alone is no agent: the name an agent claims is not asked.
	for _, tok := range []string{"relay", "full", "console"} {
		rec := do(t, h, "POST", "/v1/secrets/openai/read", tok, `{"agent":"agent-03"}`)
		if rec.Code != 403 || strings.Contains(rec.Body.String(), fakeKey) {
			t.Errorf("read as %s: %d %s", tok, rec.Code, rec.Body)
		}
	}
	for _, c := range f.calls {
		if strings.HasPrefix(c, "read ") {
			t.Fatalf("a read reached the fleet without a verified agent: %v", f.calls)
		}
	}
}

func TestAMemberMayNotEvenListSecrets(t *testing.T) {
	t.Parallel()
	f, h, _ := tailnetSetup(t)
	for _, r := range []struct{ method, path, body string }{
		{"GET", "/v1/secrets", ""},
		{"POST", "/v1/secrets", putBody("openai")},
		{"POST", "/v1/secrets/openai/grant", `{"agent":"agent-03"}`},
		{"POST", "/v1/secrets/openai/read", ""},
		{"GET", "/v1/secrets/audit", ""},
		{"DELETE", "/v1/secrets/openai", ""},
	} {
		if rec := tdo(t, h, r.method, r.path, ramIP, "", r.body); rec.Code != 403 {
			t.Errorf("member %s %s: %d", r.method, r.path, rec.Code)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("a member's call reached the fleet: %v", f.calls)
	}
	// An operator on the tailnet has the full scope, and grants as themselves.
	if rec := tdo(t, h, "POST", "/v1/secrets/openai/grant", opIP, "", `{"agent":"agent-03","ttl":"2h"}`); rec.Code != 200 {
		t.Fatalf("operator grant: %d %s", rec.Code, rec.Body)
	}
	if want := "grant openai  agent-03 op@example.com 2h0m0s"; f.calls[0] != want {
		t.Fatalf("calls = %q, want %q", f.calls, want)
	}
}

func TestSecretRoutesPassWhatTheyAreGivenAndNeverAValueBack(t *testing.T) {
	t.Parallel()
	f, h := setup(t)
	do(t, h, "POST", "/v1/secrets", "full", putBody("openai"))
	do(t, h, "POST", "/v1/secrets/openai/grant", "full", `{"task":"T1","ttl":"90m"}`)
	do(t, h, "POST", "/v1/secrets/openai/revoke", "full", `{"agent":"agent-03"}`)
	do(t, h, "DELETE", "/v1/secrets/openai", "full", "")
	want := fmt.Sprintf("put openai %d|grant openai T1  operator 1h30m0s|revoke openai  agent-03|rm openai", len(fakeKey))
	if got := strings.Join(f.calls, "|"); got != want {
		t.Fatalf("calls = %s\nwant    %s", got, want)
	}
	if rec := do(t, h, "GET", "/v1/secrets", "full", ""); rec.Code != 200 || !strings.Contains(rec.Body.String(), `"openai"`) {
		t.Fatalf("ls: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/v1/secrets/openai/grant", `{"task":"T1","ttl":"soon"}`, 400},
		{"POST", "/v1/secrets/openai/revoke", `{"task":"T9"}`, 404},
		{"DELETE", "/v1/secrets/gone", "", 404},
		{"POST", "/v1/secrets", putBody("bad name"), 400},
		// A body that does not parse is not quoted back.
		{"POST", "/v1/secrets", `{"name":"openai","value":"` + fakeKey + `!"}`, 400},
		{"POST", "/v1/secrets", `{"name":"openai","value":` + fakeKey + `}`, 400},
	} {
		rec := do(t, h, c.method, c.path, "full", c.body)
		if rec.Code != c.want {
			t.Errorf("%s %s %s: %d, want %d", c.method, c.path, c.body, rec.Code, c.want)
		}
		if strings.Contains(rec.Body.String(), fakeKey) || strings.Contains(rec.Body.String(), "sk-test") {
			t.Errorf("%s %s: the answer quotes the value: %s", c.method, c.path, rec.Body)
		}
	}
}

// In the fake roster agent-02 works T1, which the operator gave, and agent-03
// works T-ram, a member's.
func TestAVerifiedAgentReadsAGrantedSecretAsItselfAndNoOneElseDoes(t *testing.T) {
	t.Parallel()
	f, h := setup(t)
	res := ado(t, h, "POST", "/v1/secrets/openai/read", "agent-02", `{"agent":"agent-03"}`)
	var got struct{ Value []byte }
	if err := json.NewDecoder(res.Body).Decode(&got); err != nil || res.StatusCode != 200 || string(got.Value) != fakeKey {
		t.Fatalf("verified read: %d %q %v", res.StatusCode, got.Value, err)
	}
	if strings.Join(f.calls, "|") != "read agent-02 openai" {
		t.Fatalf("calls = %v: the read must be as the verified agent, not the body's", f.calls)
	}
	f.calls = nil
	// On a member's task, verified or not, no read reaches the fleet.
	if res := ado(t, h, "POST", "/v1/secrets/openai/read", "agent-03", ""); res.StatusCode != 403 {
		t.Fatalf("agent on a member's task: %d", res.StatusCode)
	}
	// A key made for another agent, or without the full token, is refused.
	for _, v := range []string{
		identity.Value("agent-02", identity.Key("full", "agent-03")),
		identity.Value("agent-02", identity.Key("relay", "agent-02")),
		"agent-02:deadbeef",
	} {
		req := newReq("POST", "/v1/secrets/openai/read", "relay", "")
		req.Header.Set(identity.Header, v)
		if res := serve(h, req); res.StatusCode != 403 {
			t.Errorf("forged %q: %d", v, res.StatusCode)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("a refused read reached the fleet: %v", f.calls)
	}
}

func TestProjectGrantsAndTheAuditReachTheFleet(t *testing.T) {
	t.Parallel()
	f, h := setup(t)
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{"POST", "/v1/secrets/openai/grant", `{"project":"karmax","ttl":"2h"}`, 200},
		{"POST", "/v1/secrets/openai/revoke", `{"project":"karmax"}`, 200},
		{"GET", "/v1/secrets/audit?name=openai&since=2026-10-08T09:00:00Z", "", 200},
		{"GET", "/v1/secrets/audit", "", 200},
		{"POST", "/v1/secrets/openai/grant", `{"project":"karmax","task":"T1"}`, 400},
		{"POST", "/v1/secrets/openai/revoke", `{"project":"karmax","agent":"agent-03"}`, 400},
		{"GET", "/v1/secrets/audit?since=yesterday", "", 400},
	} {
		if rec := do(t, h, c.method, c.path, "full", c.body); rec.Code != c.want {
			t.Errorf("%s %s %s: %d, want %d: %s", c.method, c.path, c.body, rec.Code, c.want, rec.Body)
		}
	}
	want := `grant openai project karmax operator 2h0m0s|revoke openai project karmax|audit "openai" 2026-10-08T09:00:00Z|audit "" 0001-01-01T00:00:00Z`
	if got := strings.Join(f.calls, "|"); got != want {
		t.Fatalf("calls = %s\nwant    %s", got, want)
	}
	rec := do(t, h, "GET", "/v1/secrets/audit", "full", "")
	var rs []ledger.Release
	if err := json.NewDecoder(rec.Body).Decode(&rs); err != nil || len(rs) != 1 || rs[0].Agent != "agent-02" || rs[0].Via != "exec" {
		t.Fatalf("audit = %+v, %v", rs, err)
	}
}

func TestAShortSecretIsPutOnlyWhenAllowedAndEveryGrantOfItWarns(t *testing.T) {
	t.Parallel()
	_, h := setup(t)
	for _, c := range []struct {
		path, body, warn string
	}{
		{"/v1/secrets", `{"name":"pin","value":"MTIzNA==","allow_short":true}`, "secret pin is never redacted"},
		{"/v1/secrets", putBody("openai"), ""},
		{"/v1/secrets/pin/grant", `{"task":"T1"}`, "secret pin is never redacted"},
		{"/v1/secrets/pin/grant", `{"project":"karmax"}`, "secret pin is never redacted"},
		{"/v1/secrets/openai/grant", `{"task":"T1"}`, ""},
	} {
		rec := do(t, h, "POST", c.path, "full", c.body)
		var out struct {
			OK      bool
			Warning string
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != 200 || !out.OK || out.Warning != c.warn {
			t.Errorf("%s %s: %d %s, want warning %q", c.path, c.body, rec.Code, rec.Body, c.warn)
		}
	}
}

// A grant is made by whoever says so with the token; a person is only ever their device.
func TestAGrantRemembersWhoGaveIt(t *testing.T) {
	t.Parallel()
	f, h := setup(t)
	for _, from := range []string{"cc-1", "karmax", "", "ram@example.com"} {
		do(t, h, "POST", "/v1/secrets/openai/grant", "full", `{"task":"T1","from":"`+from+`"}`)
	}
	if got, want := strings.Join(f.calls, "|"), "grant openai T1  cc-1 0s|grant openai T1  karmax 0s|grant openai T1  operator 0s|grant openai T1  operator 0s"; got != want {
		t.Errorf("calls %q, want %q", got, want)
	}
}

// A grant says yes to a lead's task only when the granter did.
func TestAGrantPassesTheGrantersYes(t *testing.T) {
	t.Parallel()
	f := &fake{}
	h := Handler(f, Tokens{Full: "full"}, nil)
	for body, want := range map[string]string{
		`{"task":"T1"}`:            "grant openai T1  operator 0s",
		`{"task":"T1","yes":true}`: "grant to a lead's openai T1  operator 0s",
	} {
		f.calls = nil
		if rec := do(t, h, "POST", "/v1/secrets/openai/grant", "full", body); rec.Code != 200 || len(f.calls) != 1 || f.calls[0] != want {
			t.Errorf("%s: %d %q", body, rec.Code, f.calls)
		}
	}
}
