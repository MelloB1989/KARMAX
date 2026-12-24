package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// JobLogOps serves a job's log as it grows (scheduler wiring). viewer is
// the verified agent asking, "" for the full scope and the console.
type JobLogOps interface {
	JobLog(id, viewer string, after int64) (text string, next int64, err error)
	MayReadJob(id, viewer string) error
}

// jobViewer is who reads or acts on a job: "" for the full scope and the
// console, else the agent the request proved it is; an agent that proves
// nothing is refused, whatever its body says.
func jobViewer(r *http.Request) (string, error) {
	switch scopeOf(r) {
	case full, console:
		return "", nil
	}
	name, ok := verifiedAgent(r)
	if !ok {
		return "", forbidden{fmt.Errorf("an agent proves who it is with its FLEET_AGENT_KEY (%s) to use jobs", identity.Header)}
	}
	return name, nil
}

// ArtifactPutOps keeps a file an agent uploads by hand (scheduler wiring).
type ArtifactPutOps interface {
	PutArtifact(ctx context.Context, agent, name, kind string, r io.Reader, now time.Time) (*fleetapi.Artifact, error)
}

// jobRoutes registers a job's log and artifact uploads; each answers 501 until fleetd implements its Ops.
func jobRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
	route("GET "+fleetapi.PathJob+"{id}/log", func(w http.ResponseWriter, r *http.Request) (any, error) {
		j, err := opsAs[JobLogOps](ops)
		if err != nil {
			return nil, err
		}
		viewer, err := jobViewer(r)
		if err != nil {
			return nil, err
		}
		if _, lead := leadOf(r); lead {
			jo, err := opsAs[JobOps](ops)
			if err != nil {
				return nil, err
			}
			info, err := jo.JobInfo(r.PathValue("id"))
			if errors.Is(err, ledger.ErrNoJob) {
				return nil, notFound{err}
			}
			if err != nil {
				return nil, err
			}
			if !newSight(r, ops).filed(info.Project, info.Task) {
				return nil, forbidden{fmt.Errorf("job %s is not your project's", info.ID)}
			}
		}
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		text, next, err := j.JobLog(r.PathValue("id"), viewer, after)
		if errors.Is(err, ledger.ErrNoJob) {
			return nil, notFound{err}
		}
		return map[string]any{"text": text, "next": next}, err
	}, full, console, relay)
	route("POST "+fleetapi.PathArtifacts, func(w http.ResponseWriter, r *http.Request) (any, error) {
		a, err := opsAs[ArtifactPutOps](ops)
		if err != nil {
			return nil, err
		}
		name, ok := verifiedAgent(r)
		if !ok {
			return nil, badRequest{errors.New("an artifact is added by an agent, for its task")}
		}
		mr, err := r.MultipartReader()
		if err != nil {
			return nil, badRequest{err}
		}
		kind := ""
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				return nil, badRequest{errors.New("no file part in the upload")}
			}
			if err != nil {
				return nil, badRequest{err}
			}
			switch p.FormName() {
			case "kind":
				b, _ := io.ReadAll(io.LimitReader(p, 64))
				kind = string(b)
			case "file":
				return a.PutArtifact(r.Context(), name, p.FileName(), kind, p, time.Now())
			}
		}
	}, full, relay)
}
