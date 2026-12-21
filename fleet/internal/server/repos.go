package server

import (
	"errors"
	"net/http"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
)

// RepoOps is the git gate's trust in repos' config (internal/safegit).
type RepoOps interface {
	Repos() ([]fleetapi.RepoState, error)
	RepoConfig(name string) (fleetapi.RepoConfig, error)
	TrustRepo(name, by, digest string, now time.Time) (fleetapi.RepoState, error)
}

// repoRoutes registers the repos' trust: for the full scope, and a trust
// only from the operator's own session, never an agent's or a lead's.
func repoRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops RepoOps) {
	route("GET "+fleetapi.PathRepos, func(w http.ResponseWriter, r *http.Request) (any, error) {
		return ops.Repos()
	}, fullOnly...)
	route("GET "+fleetapi.PathRepoConfig, func(w http.ResponseWriter, r *http.Request) (any, error) {
		return ops.RepoConfig(r.URL.Query().Get("repo"))
	}, fullOnly...)
	route("POST "+fleetapi.PathRepoTrust, func(w http.ResponseWriter, r *http.Request) (any, error) {
		var in fleetapi.RepoTrustRequest
		if err := body(r, &in); err != nil {
			return nil, err
		}
		if r.Header.Get(identity.Header) != "" || in.From != "operator" {
			return nil, forbidden{errors.New("trusting a repo's git config is the operator's own: run fleetctl repo trust yourself")}
		}
		return ops.TrustRepo(in.Repo, in.From, in.Digest, time.Now())
	}, fullOnly...)
}
