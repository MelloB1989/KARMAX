package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

var (
	_ JobOps         = (*daemon.Fleet)(nil)
	_ JobLogOps      = (*daemon.Fleet)(nil)
	_ ArtifactPutOps = (*daemon.Fleet)(nil)
)

type jobsFake struct {
	*fake
	put, did []string
}

// The fake's one job, j1, is agent-02's.
func (j *jobsFake) MayReadJob(id, viewer string) error {
	if id != "j1" {
		return ledger.ErrNoJob
	}
	if viewer != "" && viewer != "agent-02" {
		return fmt.Errorf("%w: not yours", daemon.ErrForbidden)
	}
	return nil
}

func (j *jobsFake) JobLog(id, viewer string, after int64) (string, int64, error) {
	if err := j.MayReadJob(id, viewer); err != nil {
		return "", after, err
	}
	return "line\n"[after:], 5, nil
}

func (j *jobsFake) JobBoard(fleetapi.JobQuery) (*fleetapi.JobBoard, error) {
	return &fleetapi.JobBoard{Jobs: []fleetapi.Job{{ID: "j1", Agent: "agent-02"}}}, nil
}

func (j *jobsFake) SubmitJob(_ context.Context, r fleetapi.JobRequest, _ time.Time) (*fleetapi.Job, error) {
	j.did = append(j.did, "submit "+r.From)
	return &fleetapi.Job{ID: "j2", Agent: r.From}, nil
}

func (j *jobsFake) JobInfo(id string) (*fleetapi.Job, error) {
	if id != "j1" {
		return nil, ledger.ErrNoJob
	}
	return &fleetapi.Job{ID: "j1", Agent: "agent-02", State: "failed", Error: "exit 2\n--- log tail ---\nsecret build output"}, nil
}

func (j *jobsFake) CancelJob(_ context.Context, id, by string, _ time.Time) error {
	j.did = append(j.did, "cancel "+id+" by "+by)
	if by != "operator" && by != "agent-02" {
		return fmt.Errorf("%w: not yours", daemon.ErrForbidden)
	}
	return nil
}

func (j *jobsFake) ArtifactList(string, string) ([]fleetapi.Artifact, error) { return nil, nil }

func (j *jobsFake) PutArtifact(_ context.Context, agent, name, kind string, r io.Reader, _ time.Time) (*fleetapi.Artifact, error) {
	b, _ := io.ReadAll(r)
	j.put = append(j.put, agent+" "+name+" "+kind+" "+string(b))
	return &fleetapi.Artifact{ID: 1, Name: name, Kind: kind, Size: int64(len(b))}, nil
}

func TestAJobsLogIsServedFromAnOffset(t *testing.T) {
	t.Parallel()
	h := Handler(&jobsFake{fake: &fake{}}, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	res := serve(h, asAgent(newReq("GET", "/v1/jobs/j1/log?after=2", "relay", ""), "agent-02"))
	var got struct {
		Text string
		Next int64
	}
	if err := json.NewDecoder(res.Body).Decode(&got); err != nil || res.StatusCode != 200 || got.Text != "ne\n" || got.Next != 5 {
		t.Fatalf("log: %d %+v %v", res.StatusCode, got, err)
	}
	if rec := do(t, h, "GET", "/v1/jobs/j1/log", "relay", ""); rec.Code != 403 {
		t.Errorf("an unverified agent read a log: %d", rec.Code)
	}
	if res := serve(h, asAgent(newReq("GET", "/v1/jobs/j1/log", "relay", ""), "agent-05")); res.StatusCode != 403 {
		t.Errorf("another agent read a log: %d", res.StatusCode)
	}
	if rec := do(t, h, "GET", "/v1/jobs/j1/log", "console", ""); rec.Code != 200 {
		t.Errorf("the console: %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/v1/jobs/nope/log", "full", ""); rec.Code != 404 {
		t.Errorf("unknown job: %d", rec.Code)
	}
	_, plain := setup(t)
	if rec := do(t, plain, "GET", "/v1/jobs/j1/log", "full", ""); rec.Code != 501 {
		t.Errorf("a fleetd without job logs: %d", rec.Code)
	}
}

func TestAnArtifactIsUploadedOnlyByAVerifiedAgentAsItself(t *testing.T) {
	t.Parallel()
	jf := &jobsFake{fake: &fake{}}
	h := Handler(jf, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("kind", "screenshot")
	fw, _ := mw.CreateFormFile("file", "shot.png")
	fw.Write([]byte("png"))
	mw.Close()

	req := newReq("POST", "/v1/artifacts", "relay", buf.String())
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if res := serve(h, req); res.StatusCode != 400 || len(jf.put) != 0 {
		t.Fatalf("unverified upload: %d %v", res.StatusCode, jf.put)
	}
	req = asAgent(newReq("POST", "/v1/artifacts", "relay", buf.String()), "agent-02")
	req.Header.Set("Content-Type", mw.FormDataContentType())
	res := serve(h, req)
	if res.StatusCode != 200 || len(jf.put) != 1 || jf.put[0] != "agent-02 shot.png screenshot png" {
		t.Fatalf("upload: %d %v", res.StatusCode, jf.put)
	}
}

func TestJobRoutesActAsTheVerifiedAgentOnly(t *testing.T) {
	t.Parallel()
	jf := &jobsFake{fake: &fake{}}
	h := Handler(jf, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	sub := `{"from":"agent-02","cmd":"make","dir":"/work/wt/shop"}`
	if rec := do(t, h, "POST", "/v1/jobs", "relay", sub); rec.Code != 403 {
		t.Errorf("an unverified agent submitted as another: %d", rec.Code)
	}
	if res := serve(h, asAgent(newReq("POST", "/v1/jobs", "relay", sub), "agent-05")); res.StatusCode != 200 {
		t.Errorf("verified submit: %d", res.StatusCode)
	}
	if rec := do(t, h, "POST", "/v1/jobs/j1/cancel", "relay", "{}"); rec.Code != 403 {
		t.Errorf("an unverified agent cancelled: %d", rec.Code)
	}
	if res := serve(h, asAgent(newReq("POST", "/v1/jobs/j1/cancel", "relay", `{"by":"operator"}`), "agent-05")); res.StatusCode != 403 {
		t.Errorf("another agent cancelled: %d", res.StatusCode)
	}
	if res := serve(h, asAgent(newReq("POST", "/v1/jobs/j1/cancel", "relay", "{}"), "agent-02")); res.StatusCode != 200 {
		t.Errorf("its agent cancelled: %d", res.StatusCode)
	}
	if rec := do(t, h, "POST", "/v1/jobs/j1/cancel", "full", "{}"); rec.Code != 200 {
		t.Errorf("the operator cancelled: %d", rec.Code)
	}
	want := []string{"submit agent-05", "cancel j1 by agent-05", "cancel j1 by agent-02", "cancel j1 by operator"}
	if strings.Join(jf.did, "|") != strings.Join(want, "|") {
		t.Errorf("did %q, want %q", jf.did, want)
	}

	for _, tc := range []struct {
		token, agent string
		code         int
	}{{"relay", "", 403}, {"relay", "agent-05", 200}, {"full", "", 200}, {"console", "", 200}} {
		req := newReq("GET", "/v1/jobs", tc.token, "")
		if tc.agent != "" {
			req = asAgent(req, tc.agent)
		}
		res := serve(h, req)
		if res.StatusCode != tc.code {
			t.Errorf("the job list as %s %q: %d, want %d", tc.token, tc.agent, res.StatusCode, tc.code)
		}
		var board fleetapi.JobBoard
		if json.NewDecoder(res.Body).Decode(&board) == nil && tc.agent == "agent-05" && len(board.Jobs) != 0 {
			t.Errorf("agent-05 listed another agent's jobs: %+v", board.Jobs)
		}
	}
	for _, agent := range []string{"agent-02"} {
		var board fleetapi.JobBoard
		res := serve(h, asAgent(newReq("GET", "/v1/jobs", "relay", ""), agent))
		if err := json.NewDecoder(res.Body).Decode(&board); err != nil || len(board.Jobs) != 1 {
			t.Errorf("%s lost its own job from the list: %+v %v", agent, board.Jobs, err)
		}
	}

	var j fleetapi.Job
	res := serve(h, asAgent(newReq("GET", "/v1/jobs/j1", "relay", ""), "agent-05"))
	if body, _ := io.ReadAll(res.Body); res.StatusCode != 403 || strings.Contains(string(body), "secret build output") {
		t.Errorf("another agent read the job: %d %s", res.StatusCode, body)
	}
	res = serve(h, asAgent(newReq("GET", "/v1/jobs/j1", "relay", ""), "agent-02"))
	if err := json.NewDecoder(res.Body).Decode(&j); err != nil || !strings.Contains(j.Error, "secret build output") {
		t.Errorf("its agent lost the log tail: %q %v", j.Error, err)
	}
}
