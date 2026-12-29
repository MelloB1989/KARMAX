package hostctl

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/outbound"
)

// LoginDir has a file for each agent that logs in with a person's own Claude
// token (docs/CLAUDE-TOKENS.md). fleetd writes them, 0600 like the env files
// they are rendered into; the render takes them before the agent's token_env.
func LoginDir(cfg *config.Config) string { return filepath.Join(cfg.StateDir, "claude-logins") }

// GivenLogin is the token an agent was given, "" for none.
func GivenLogin(cfg *config.Config, agent string) (string, error) {
	b, err := os.ReadFile(filepath.Join(LoginDir(cfg), agent))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err == nil && len(bytes.TrimSpace(b)) == 0 {
		err = fmt.Errorf("%s is empty", filepath.Join(LoginDir(cfg), agent))
	}
	return string(bytes.TrimSpace(b)), err
}

// GiveLogin has the next render log an agent in with a token; "" takes that back.
// Nothing is touched when it is so already: up asks when these files changed.
func GiveLogin(cfg *config.Config, agent, token string) error {
	if was, err := GivenLogin(cfg, agent); err == nil && was == token {
		return nil
	}
	dir := LoginDir(cfg)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	file := filepath.Join(dir, agent)
	if token == "" {
		if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	tmp, err := os.CreateTemp(dir, ".new-*") // 0600
	if err != nil {
		return err
	}
	_, err = tmp.WriteString(token + "\n")
	if err = errors.Join(err, tmp.Close()); err == nil {
		err = os.Rename(tmp.Name(), file)
	}
	if err != nil {
		os.Remove(tmp.Name())
	}
	return err
}

// RenderedLogin is what an agent logs in with since the last render.
func RenderedLogin(cfg *config.Config, agent string) string {
	env, err := outbound.ReadEnv(filepath.Join(RenderDir(cfg), "agents", agent+".env"))
	if err != nil {
		return ""
	}
	return env["CLAUDE_CODE_OAUTH_TOKEN"]
}

// withLogins is cfg and env with the given logins in place of the agents' own.
func withLogins(cfg *config.Config, env map[string]string) (*config.Config, map[string]string, error) {
	c, e := *cfg, maps.Clone(env)
	c.Agents = maps.Clone(cfg.Agents)
	for _, n := range cfg.AgentNames() {
		token, err := GivenLogin(cfg, n)
		if err != nil {
			return nil, nil, fmt.Errorf("the Claude token given to %s: %w", n, err)
		}
		if token == "" {
			continue
		}
		a := c.Agents[n]
		a.TokenEnv = "claude-login/" + n // no variable's name
		c.Agents[n], e[a.TokenEnv] = a, token
	}
	return &c, e, nil
}
