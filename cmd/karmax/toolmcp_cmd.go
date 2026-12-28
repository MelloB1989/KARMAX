package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/spf13/cobra"
)

// newToolMCPCmd is the MCP server of a session of another circle: Claude Code
// starts it (circle.MCPConfig), and it is that session's only way to KARMAX.
func newToolMCPCmd() *cobra.Command {
	var tokenFile, api, only, fallback string
	var memory bool
	cmd := &cobra.Command{
		Use:    "mcp",
		Short:  "Serve one circle's KARMAX tools over MCP on stdin and stdout (started by KARMAX for a confined session)",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			for _, k := range circle.LoginEnv {
				if os.Getenv(k) != "" {
					return fmt.Errorf("refusing to serve with %s in the environment: the session's login is not this server's", k)
				}
			}
			var raw *circle.RawServer
			if fallback != "" {
				r, err := circle.ParseRawServer(fallback)
				if err != nil {
					return fmt.Errorf("--fallback: %w", err)
				}
				raw = &r
			}
			token, err := circleToken(tokenFile)
			if err != nil && raw == nil {
				return err
			}
			if strings.TrimSpace(api) == "" {
				return fmt.Errorf("--api is required")
			}
			if memory {
				h := &httpToolAPI{base: strings.TrimRight(api, "/"), token: token}
				return circle.ServeMemory(c.Context(), c.InOrStdin(), c.OutOrStdout(), h.memory, raw)
			}
			return circle.Serve(c.Context(), os.Stdin, os.Stdout, &httpToolAPI{base: strings.TrimRight(api, "/"), token: token}, strings.Split(only, ","))
		},
	}
	cmd.Flags().StringVar(&tokenFile, "token-file", "", "file holding the circle's token, readable by this user only")
	cmd.Flags().StringVar(&api, "api", "", "the daemon's API URL")
	cmd.Flags().StringVar(&only, "only", "", "comma-separated tools this circle may see and call")
	cmd.Flags().BoolVar(&memory, "memory", false, "serve recall_memory, save_memory and find_skill, for the turn the session is on")
	cmd.Flags().StringVar(&fallback, "fallback", "", "with --memory: the server that answers when KARMAX does not, as KARMAX wrote it")
	return cmd
}

// memory is circle.MemoryPost over the daemon's routes.
func (h *httpToolAPI) memory(ctx context.Context, route string, body map[string]any) (string, bool, error) {
	if body == nil {
		body = map[string]any{}
	}
	out, code, err := h.do(ctx, http.MethodPost, "/api/memory/"+route, body, 3*time.Minute)
	if err != nil {
		return "", true, err
	}
	if asStr(out["text"]) == "" {
		err := fmt.Errorf("it answered %d: %s", code, asStr(out["error"]))
		if code >= 400 && code < 500 { // turned away before anything was done
			err = circle.NotTaken{Err: err}
		}
		return "", true, err
	}
	failed, _ := out["failed"].(bool)
	return asStr(out["text"]), failed, nil
}

// circleToken reads the circle's token from its file, which must be this
// user's alone; with no file given, from KARMAX_API_TOKEN.
func circleToken(path string) (string, error) {
	if path == "" {
		if t := strings.TrimSpace(os.Getenv("KARMAX_API_TOKEN")); t != "" {
			return t, nil
		}
		return "", fmt.Errorf("no token: give --token-file")
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	if st.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%s may be read by others (%v); it must be 0600", path, st.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if t := strings.TrimSpace(string(raw)); t != "" {
		return t, nil
	}
	return "", fmt.Errorf("%s is empty", path)
}

type httpToolAPI struct{ base, token string }

func (h *httpToolAPI) do(ctx context.Context, method, path string, body any, timeout time.Duration) (map[string]any, int, error) {
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		r = bytes.NewReader(raw)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, r)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		away := fmt.Errorf("KARMAX is not reachable")
		if op := (*net.OpError)(nil); errors.As(err, &op) && op.Op == "dial" {
			return nil, 0, circle.NotTaken{Err: away} // nothing was sent
		}
		return nil, 0, away
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out, resp.StatusCode, nil
}

func (h *httpToolAPI) List(ctx context.Context) ([]tools.ToolManifest, error) {
	out, code, err := h.do(ctx, http.MethodGet, "/api/tools", nil, 20*time.Second)
	if err != nil {
		return nil, err
	}
	if code >= 300 {
		return nil, fmt.Errorf("%d: %s", code, asStr(out["error"]))
	}
	var list []tools.ToolManifest
	for _, t := range asList(out["tools"]) {
		params, _ := json.Marshal(t["parameters"])
		list = append(list, tools.ToolManifest{Name: asStr(t["name"]), Description: asStr(t["description"]), Parameters: params})
	}
	return list, nil
}

func (h *httpToolAPI) Call(ctx context.Context, name string, input map[string]any) (string, bool, error) {
	out, code, err := h.do(ctx, http.MethodPost, "/api/tools/"+url.PathEscape(name), input, 12*time.Minute)
	if err != nil {
		return "", true, err
	}
	if ok, _ := out["ok"].(bool); !ok || code >= 300 {
		return "refused or failed: " + asStr(out["error"]), true, nil
	}
	switch v := out["output"].(type) {
	case string:
		return v, false, nil
	case nil:
		return "ok", false, nil
	default:
		raw, _ := json.Marshal(v)
		return string(raw), false, nil
	}
}
