package fleetctl

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"text/tabwriter"

	"github.com/MelloB1989/karmax/fleet/internal/daemon"
)

const claudeTokensUse = `usage: fleetctl claude-tokens [ls] [--json]
       fleetctl claude-tokens use LOGIN AGENT    the token of LOGIN is the login of AGENT
       fleetctl claude-tokens free LOGIN         its agent logs in with its own token_env again`

const claudeTokensPath = "/v1/claude-tokens"

// claudeTokensCmd is `fleetctl claude-tokens` (docs/CLAUDE-TOKENS.md). No value ever comes here.
func claudeTokensCmd(args []string) error {
	if len(args) == 0 || args[0] == "--json" {
		return claudeTokensLs(args)
	}
	cmd := args[0]
	if cmd == "ls" {
		return claudeTokensLs(args[1:])
	}
	_, pos, err := flags("claude-tokens "+cmd, args[1:], func(*flag.FlagSet) {})
	if err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	var did struct{ Agent string }
	switch {
	case cmd == "use" && len(pos) == 2:
		if err := c.do("PUT", claudeTokensPath+"/"+url.PathEscape(pos[0])+"/agent", map[string]string{"agent": pos[1]}, &did); err != nil {
			return err
		}
		fmt.Printf("%s logs in with the token of %s", did.Agent, pos[0])
	case cmd == "free" && len(pos) == 1:
		if err := c.do("DELETE", claudeTokensPath+"/"+url.PathEscape(pos[0])+"/agent", nil, &did); err != nil {
			return err
		}
		fmt.Printf("%s logs in with its own token_env, or is left out when that is not set,", did.Agent)
	default:
		return errors.New(claudeTokensUse)
	}
	fmt.Println(" once you have run fleetctl render, then fleetctl up")
	return nil
}

func claudeTokensLs(args []string) error {
	return getAndPrint(args, claudeTokensPath, func(raw json.RawMessage) error {
		var l daemon.ClaudeTokenList
		if err := json.Unmarshal(raw, &l); err != nil {
			return err
		}
		if len(l.Tokens) == 0 {
			fmt.Println("Nobody has given a token.")
			return nil
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(w, "WHO\tSTATE\tENDS\tTOLD OF SHARED WORK\tAGENT")
		for _, t := range l.Tokens {
			told, agent := "no", dash(t.Agent)
			if t.PoolTold {
				told = "yes"
			}
			if t.AgentWaits {
				agent += " (after render and up)"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", t.Login, t.State, t.ExpiresAt.Format("2006-01-02"), told, agent)
		}
		return w.Flush()
	})
}
