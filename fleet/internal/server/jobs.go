package server

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// JobLogOps serves a job's log as it grows (scheduler wiring).
type JobLogOps interface {
	JobLog(id string, after int64) (text string, next int64, err error)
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
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		text, next, err := j.JobLog(r.PathValue("id"), after)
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
