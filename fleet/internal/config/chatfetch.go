package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/MelloB1989/karmax/fleet/internal/safegit"
)

// ChatFetch is where fleetd gets a repo that a profile's more_repos name and
// that is not in the code folder. Without a URL none is fetched.
type ChatFetch struct {
	// URL is an https:// or ssh:// address, or user@host:path, with {repo} for the repo's name.
	URL string `yaml:"url"`
	// TokenEnv names the variable with the https token, and TokenFile a file
	// (mode 0600) with it: one of the two, or none. It never stands in URL.
	TokenEnv  string `yaml:"token_env"`
	TokenFile string `yaml:"token_file"`
	TokenUser string `yaml:"token_user"` // default x-access-token
	// Limit is how much all of them take together; past it the one unused longest goes. Default 5gb.
	Limit string `yaml:"limit"`
	// Floor is what stays free on fleetd's disk, else nothing is fetched, and
	// on an agent's, else no repo is laid out in a chat there. Default 5gb.
	Floor string `yaml:"floor"`
}

const defaultChatFetch = 5 << 30

// LimitBytes and FloorBytes are Limit and Floor.
func (c ChatFetch) LimitBytes() int64 { return sizeOr(c.Limit, defaultChatFetch) }
func (c ChatFetch) FloorBytes() int64 { return sizeOr(c.Floor, defaultChatFetch) }

func sizeOr(v string, or int64) int64 {
	if n, ok := memoryBytes(v); ok {
		return n
	}
	return or
}

// Of is a repo's address.
func (c ChatFetch) Of(repo string) string { return strings.ReplaceAll(c.URL, "{repo}", repo) }

func (c ChatFetch) validate() error {
	for k, v := range map[string]string{"limit": c.Limit, "floor": c.Floor} {
		if _, ok := memoryBytes(v); v != "" && !ok {
			return fmt.Errorf("chat_fetch: %s %q: want a size, e.g. 5gb", k, v)
		}
	}
	if c.URL == "" {
		if c.TokenEnv != "" || c.TokenFile != "" {
			return errors.New("chat_fetch: a token without a url")
		}
		return nil
	}
	proto, err := safegit.URLProtocol(c.Of("repo"))
	if err != nil {
		return fmt.Errorf("chat_fetch: url: %w", err)
	}
	host, _, _ := strings.Cut(strings.TrimPrefix(c.URL, proto+"://"), "/")
	if !strings.Contains(c.URL, "{repo}") || strings.Contains(c.URL, "://") && strings.Contains(host, "{repo}") {
		return errors.New("chat_fetch: url: want {repo} in its path, where the repo's name goes")
	}
	switch {
	case c.TokenEnv != "" && c.TokenFile != "":
		return errors.New("chat_fetch: want token_env or token_file, not both")
	case proto != "https" && (c.TokenEnv != "" || c.TokenFile != ""):
		return errors.New("chat_fetch: a token goes with an https:// url alone")
	case c.TokenEnv != "" && !envName.MatchString(c.TokenEnv):
		return fmt.Errorf("chat_fetch: token_env %q: want an environment variable's name", c.TokenEnv)
	case c.TokenFile != "" && !filepath.IsAbs(c.TokenFile):
		return fmt.Errorf("chat_fetch: token_file %q: want an absolute path", c.TokenFile)
	case strings.ContainsAny(c.TokenUser, ":\n\r"):
		return errors.New("chat_fetch: token_user: want a user name")
	}
	return nil
}
