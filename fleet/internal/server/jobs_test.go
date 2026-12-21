package server

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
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
	put []string
}

func (j *jobsFake) JobLog(id string, after int64) (string, int64, error) {
	if id != "j1" {
		return "", after, ledger.ErrNoJob
	}
	return "line\n"[after:], 5, nil
}

func (j *jobsFake) PutArtifact(_ context.Context, agent, name, kind string, r io.Reader, _ time.Time) (*fleetapi.Artifact, error) {
	b, _ := io.ReadAll(r)
	j.put = append(j.put, agent+" "+name+" "+kind+" "+string(b))
	return &fleetapi.Artifact{ID: 1, Name: name, Kind: kind, Size: int64(len(b))}, nil
}

func TestAJobsLogIsServedFromAnOffset(t *testing.T) {
	h := Handler(&jobsFake{fake: &fake{}}, Tokens{Full: "full", Relay: "relay", Console: "console"}, nil)
	rec := do(t, h, "GET", "/v1/jobs/j1/log?after=2", "relay", "")
	var got struct {
		Text string
		Next int64
	}
	if err := json.NewDecoder(rec.Body).Decode(&got); err != nil || rec.Code != 200 || got.Text != "ne\n" || got.Next != 5 {
		t.Fatalf("log: %d %+v %v", rec.Code, got, err)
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
