package fleetapi

import "time"

// PathRepos is GET /v1/repos: each repo under the code root and its git
// config's trust state (the operator's).
const PathRepos = "/v1/repos"

// PathRepoTrust is POST /v1/repos/trust: the operator trusts a repo's git
// config as it was shown (RepoTrustRequest, answered with its RepoState).
const PathRepoTrust = "/v1/repos/trust"

// PathRepoConfig is GET /v1/repos/config?repo=<name>: a repo's git config
// as the trust prompt shows it (RepoConfig).
const PathRepoConfig = "/v1/repos/config"

// RepoTrustRequest names a repo under the code root; From is the session
// asking, which must be the operator's own, and Digest is the RepoConfig's
// the operator was shown: a config changed since is not trusted.
type RepoTrustRequest struct {
	Repo   string `json:"repo"`
	From   string `json:"from"`
	Digest string `json:"digest"`
}

// RepoConfig is every key of a repo's git config, "file: key=value", with
// url and credential values hashed; Digest covers those lines and the bytes
// of each file.
type RepoConfig struct {
	Name   string   `json:"name"`
	Keys   []string `json:"keys"`
	Digest string   `json:"digest"`
}

// RepoState is a repo as fleetd's git gate sees it: clean, trusted,
// untrusted (keys only trust lets pass), changed (since trusted) or refused.
type RepoState struct {
	Name      string    `json:"name"`
	State     string    `json:"state"`
	Reason    string    `json:"reason,omitempty"`
	Warn      string    `json:"warn,omitempty"`
	TrustedBy string    `json:"trusted_by,omitempty"`
	TrustedAt time.Time `json:"trusted_at,omitzero"`
}
