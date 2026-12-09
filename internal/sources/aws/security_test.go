package aws

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/sources"
)

func securityConfig(profiles ...string) Config {
	return Config{Profiles: profiles, Security: true}
}

func pollSecurity(t *testing.T, h *harness) SecurityReport {
	t.Helper()
	rep, err := h.src.PollSecurity(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func backlog(e sources.Event) bool { return e.Backlog }

// A first read tells what it finds as backlog; later reads tell only what is
// new, and a finding that becomes more severe is told again.
func TestSecurityFindingsAreToldOnceAndBacklogFirst(t *testing.T) {
	acct := &fakeAPI{account: "111122223333"}
	h := newHarness(t, securityConfig("ops-admin"), map[string]*fakeAPI{"ops-admin": acct})
	acct.guardduty = []Finding{{Product: "guardduty", ID: "gd1", Type: "PenTest:IAMUser/KaliLinux", Title: "Kali API calls",
		Severity: 5, Label: "MEDIUM", UpdatedAt: h.now.Add(-2 * time.Hour), Actor: "AssumedRole admin (session ops)"}}
	acct.securityhub = []Finding{{Product: "securityhub", ID: "sh1", Type: "S3.8", Title: "S3 buckets should block public access",
		Severity: 7, Label: "HIGH", UpdatedAt: h.now.Add(-3 * time.Hour)}}

	pollSecurity(t, h)
	evs := ofType(h.take(), "security.finding")
	if len(evs) != 2 {
		t.Fatalf("first read told %d findings; want 2", len(evs))
	}
	for _, e := range evs {
		if !backlog(e) {
			t.Errorf("first read's %q is not backlog", e.Title)
		}
	}
	if !strings.Contains(evs[0].Summary, "session ops") {
		t.Errorf("the actor is missing from %q", evs[0].Summary)
	}

	h.now = h.now.Add(5 * time.Minute)
	acct.guardduty[0].UpdatedAt = h.now.Add(-time.Minute) // GuardDuty bumps the count; same finding
	pollSecurity(t, h)
	if evs := ofType(h.take(), "security.finding"); len(evs) != 0 {
		t.Fatalf("an updated, unchanged finding was told again: %v", evs)
	}

	h.now = h.now.Add(5 * time.Minute)
	acct.guardduty = append(acct.guardduty, Finding{Product: "guardduty", ID: "gd2", Type: "AttackSequence:IAM/CompromisedCredentials",
		Title: "Potential credential compromise", Severity: 9, Label: "CRITICAL", UpdatedAt: h.now.Add(-time.Minute)})
	acct.guardduty[0].Label, acct.guardduty[0].Severity, acct.guardduty[0].UpdatedAt = "HIGH", 8, h.now.Add(-time.Minute)
	pollSecurity(t, h)
	evs = ofType(h.take(), "security.finding")
	if len(evs) != 2 {
		t.Fatalf("told %d; want the new finding and the one that grew more severe", len(evs))
	}
	for _, e := range evs {
		if backlog(e) || !e.Urgent {
			t.Errorf("%q: backlog=%v urgent=%v; want a live, urgent event", e.Title, e.Backlog, e.Urgent)
		}
	}
}

// One product the role may not read is skipped; the others are still told.
func TestADeniedProductIsSkippedQuietly(t *testing.T) {
	acct := &fakeAPI{account: "111122223333", gdErr: &DeniedError{Err: errors.New("AccessDeniedException")}}
	h := newHarness(t, securityConfig("ops-admin"), map[string]*fakeAPI{"ops-admin": acct})
	acct.analyzer = []Finding{{Product: "access-analyzer", ID: "aa1", Title: "AWS::S3::Bucket site is public", Label: "HIGH",
		Severity: 7, UpdatedAt: h.now.Add(-time.Hour)}}
	pollSecurity(t, h)
	if evs := ofType(h.take(), "security.finding"); len(evs) != 1 {
		t.Fatalf("told %d; want the Access Analyzer finding", len(evs))
	}
}

func TestSecurityOffReadsNothing(t *testing.T) {
	acct := &fakeAPI{account: "111122223333"}
	h := newHarness(t, Config{Profiles: []string{"ops-admin"}}, map[string]*fakeAPI{"ops-admin": acct})
	pollSecurity(t, h)
	if acct.count("GuardDuty")+acct.count("Trail") != 0 {
		t.Fatalf("security off still read: %v", acct.calls)
	}
}

// CloudTrail writes are grouped per principal, call and outcome; calls AWS
// makes itself are not told, and the root user is urgent.
func TestTrailWritesAreGroupedAndAWSOwnCallsDropped(t *testing.T) {
	acct := &fakeAPI{account: "111122223333"}
	h := newHarness(t, securityConfig("ops-admin"), map[string]*fakeAPI{"ops-admin": acct})
	at := h.now.Add(-30 * time.Minute)
	acct.trail = []TrailEvent{
		{ID: "e1", At: at, Name: "UpdateService", Service: "ecs.amazonaws.com", PrincipalType: "AssumedRole", Principal: "deploy-role", Session: "GitHubActions", Resources: []string{"svc-a"}, SourceIP: "203.0.113.5"},
		{ID: "e2", At: at.Add(time.Minute), Name: "UpdateService", Service: "ecs.amazonaws.com", PrincipalType: "AssumedRole", Principal: "deploy-role", Session: "GitHubActions", Resources: []string{"svc-b"}, SourceIP: "203.0.113.6"},
		{ID: "e3", At: at.Add(2 * time.Minute), Name: "RunInstances", Service: "ec2.amazonaws.com", PrincipalType: "AssumedRole", Principal: "AdminSSO", Session: "alex", Params: map[string]string{"instanceType": "g6e.2xlarge"}, MFA: true},
		{ID: "e4", At: at.Add(3 * time.Minute), Name: "UpdateService", Service: "ecs.amazonaws.com", PrincipalType: "AssumedRole", Principal: "AWSServiceRoleForApplicationAutoScaling_ECSService", ByAWS: true},
		{ID: "e5", At: at.Add(4 * time.Minute), Name: "ConsoleLogin", Service: "signin.amazonaws.com", PrincipalType: "Root", Principal: "root", Params: map[string]string{"consoleLogin": "Success"}},
	}
	pollSecurity(t, h)
	evs := ofType(h.take(), "security.trail")
	if len(evs) != 3 {
		t.Fatalf("told %d trail events; want deploy-role ×2, the RunInstances and the root login", len(evs))
	}
	deploy, run, root := evs[0], evs[1], evs[2]
	if deploy.Data["count"] != 2 || !strings.Contains(deploy.Summary, "svc-a, svc-b") || deploy.Urgent {
		t.Errorf("deploy group = %v / %q", deploy.Data, deploy.Summary)
	}
	if !strings.Contains(run.Summary, "instanceType=g6e.2xlarge") || !strings.Contains(run.Summary, "session alex") {
		t.Errorf("the launch lost its type or session: %q", run.Summary)
	}
	if !root.Urgent {
		t.Errorf("a root sign-in is not urgent")
	}
	for _, e := range evs {
		if !e.Backlog {
			t.Errorf("first read's %q is not backlog", e.Title)
		}
	}

	h.now = h.now.Add(5 * time.Minute)
	pollSecurity(t, h)
	if evs := ofType(h.take(), "security.trail"); len(evs) != 0 {
		t.Fatalf("a second read told %d old writes again", len(evs))
	}
}

// The first read walks the lookback a window at a time up to a few minutes
// before now; the next starts where it stopped. A profile in another region
// also reads us-east-1, where global services log, once per account.
func TestTrailIsReadInWindowsFromTheCursorAndTheGlobalRegion(t *testing.T) {
	acct := &fakeAPI{account: "444455556666"}
	h := newHarness(t, securityConfig("staging"), map[string]*fakeAPI{"staging": acct})
	pollSecurity(t, h)
	// 24 hourly windows in ap-south-1 and 24 in us-east-1.
	if got := acct.count("Trail"); got != 48 {
		t.Fatalf("first read made %d trail reads; want 48", got)
	}
	last := acct.trailAsk[len(acct.trailAsk)-1]
	if want := h.now.Add(-trailSettle); !last[1].Equal(want) {
		t.Errorf("the read stopped at %v; want %v", last[1], want)
	}
	var global bool
	for _, d := range h.dialed {
		global = global || d == "staging@us-east-1"
	}
	if !global {
		t.Errorf("us-east-1 was not read: dialed %v", h.dialed)
	}

	acct.trailAsk = nil
	h.now = h.now.Add(10 * time.Minute)
	pollSecurity(t, h)
	if len(acct.trailAsk) != 2 || !acct.trailAsk[0][0].Equal(last[1]) {
		t.Fatalf("second read asked %v; want one window per region from %v", acct.trailAsk, last[1])
	}
}

// The global trail region is an extra read: a role that may not read it, or a
// region that fails, does not fail the account's own region.
func TestAFailingGlobalTrailRegionDoesNotFailThePoll(t *testing.T) {
	for name, regionErr := range map[string]error{
		"denied":    &DeniedError{Err: errors.New("AccessDeniedException")},
		"throttled": errors.New("ThrottlingException: Rate exceeded"),
	} {
		t.Run(name, func(t *testing.T) {
			acct := &fakeAPI{account: "444455556666"}
			global := &fakeAPI{account: "444455556666", trailErr: regionErr}
			h := newHarness(t, securityConfig("staging"), map[string]*fakeAPI{"staging": acct, "staging@us-east-1": global})
			acct.trail = []TrailEvent{{ID: "e1", At: h.now.Add(-2 * time.Hour), Name: "PutRolePolicy", Service: "iam.amazonaws.com",
				PrincipalType: "AssumedRole", Principal: "AdminSSO", Session: "alex"}}
			rep, err := h.src.PollSecurity(context.Background())
			if err != nil {
				t.Fatalf("poll failed: %v", err)
			}
			if evs := ofType(h.take(), "security.trail"); len(evs) != 1 {
				t.Fatalf("told %d trail groups; want the ap-south-1 one", len(evs))
			}
			denied := name == "denied"
			if got := len(rep.Failed); (got == 0) != denied {
				t.Errorf("failed = %v; a denied region is skipped quietly, any other failure is reported", rep.Failed)
			}
		})
	}
}

// Request fields keep names, types and ranges; environment, user data,
// policies and container definitions never reach an event.
func TestTrailKeepsOnlySafeRequestFields(t *testing.T) {
	var raw rawTrail
	record := `{
		"eventSource": "ecs.amazonaws.com", "awsRegion": "ap-south-1", "sourceIPAddress": "198.51.100.7",
		"userIdentity": {"type": "AssumedRole", "arn": "arn:aws:sts::1:assumed-role/deploy-role/GitHubActions",
			"sessionContext": {"sessionIssuer": {"userName": "deploy-role", "arn": "arn:aws:iam::1:role/deploy-role"}}},
		"requestParameters": {
			"family": "api", "containerDefinitions": [{"name": "api", "environment": [{"name": "DB_PASSWORD", "value": "hunter2"}]}],
			"userData": "c2VjcmV0", "policyDocument": "{\"Statement\":[]}",
			"instanceType": "t3.micro",
			"ipPermissions": {"items": [{"ipProtocol": "tcp", "fromPort": 22, "toPort": 22, "ipRanges": {"items": [{"cidrIp": "0.0.0.0/0"}]}}]}
		}
	}`
	if err := json.Unmarshal([]byte(record), &raw); err != nil {
		t.Fatal(err)
	}
	e := fillTrail(TrailEvent{Name: "RegisterTaskDefinition"}, raw)
	b, _ := json.Marshal(e.Params)
	for _, banned := range []string{"hunter2", "DB_PASSWORD", "c2VjcmV0", "Statement"} {
		if strings.Contains(string(b), banned) {
			t.Fatalf("params kept %q: %s", banned, b)
		}
	}
	for k, v := range map[string]string{"family": "api", "instanceType": "t3.micro", "cidrIp": "0.0.0.0/0", "fromPort": "22"} {
		if e.Params[k] != v {
			t.Errorf("params[%s] = %q; want %q (all: %s)", k, e.Params[k], v, b)
		}
	}
	if e.Principal != "deploy-role" || e.Session != "GitHubActions" || e.ByAWS {
		t.Errorf("principal = %q session = %q byAWS = %v", e.Principal, e.Session, e.ByAWS)
	}
}

func TestActorNameShowsTheSSOPermissionSetAndPerson(t *testing.T) {
	if got := actorName("AWSReservedSSO_AdministratorAccess_0d98c1bd0c1126f1", []string{"alex"}); got != "SSO AdministratorAccess (alex)" {
		t.Errorf("got %q", got)
	}
	if got := actorName("deploy-role", []string{"GitHubActions"}); got != "deploy-role" {
		t.Errorf("got %q", got)
	}
}
