package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// These commands are the CLI's ACTION surface: everything the harness agent
// can do is also reachable here (via GET/POST /api/tools on the running
// daemon), so delegated harnesses (Claude Code) and shell scripts have full
// parity with the orchestrator — retrieve memory, notify the operator's app,
// send messages, schedule work, or call ANY registered tool. Nothing is
// hardcoded: the tool list is read live from the daemon.

// newAskCmd sends a prompt to the orchestrator agent (full toolset + memory)
// and prints its reply.
func newAskCmd() *cobra.Command {
	var agentID, asMember string
	cmd := &cobra.Command{
		Use:   "ask <prompt>",
		Short: "Ask the orchestrator agent (full context, memory, and tools)",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			body := map[string]any{
				"message": strings.Join(args, " "),
				"agent":   agentID,
			}
			if asMember != "" {
				body["as"] = asMember
			}
			out, err := apiPOSTJSON("/api/chat", body, 4*time.Minute)
			if err != nil {
				return err
			}
			fmt.Println(asStr(out["reply"]))
			printNote(out)
			return nil
		},
	}
	cmd.Flags().StringVar(&agentID, "agent", "", "agent to ask (default: the first agent)")
	cmd.Flags().StringVar(&asMember, "as", "", "org member to act on behalf of, for per-user connectors (Google)")
	return cmd
}

// newNotifyCmd pushes a notification to the operator's phone app (feed + push).
func newNotifyCmd() *cobra.Command {
	var kind string
	cmd := &cobra.Command{
		Use:   "notify <title> <body...|->",
		Short: "Notify the operator via the phone app (feed + push); a body of - is read from stdin",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			body := strings.Join(args[1:], " ")
			if len(args) == 2 && args[1] == "-" { // off the command line, which any user's ps shows
				b, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 64<<10))
				if err != nil {
					return err
				}
				body = strings.TrimRight(string(b), "\n")
			}
			return callTool("app.push", map[string]any{
				"title": args[0],
				"body":  body,
				"kind":  kind,
			}, 30*time.Second)
		},
	}
	cmd.Flags().StringVar(&kind, "kind", "update", "category: briefing, reminder, alert, update")
	return cmd
}

// newSendCmd sends a message through a comms channel (WhatsApp by default).
func newSendCmd() *cobra.Command {
	var channelID string
	cmd := &cobra.Command{
		Use:   "send <target> <message...>",
		Short: "Send a message via a comms channel (phone number, contact, or chat JID)",
		Args:  cobra.MinimumNArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			input := map[string]any{
				"target":  args[0],
				"content": strings.Join(args[1:], " "),
			}
			if channelID != "" {
				input["channel_id"] = channelID
			}
			// Longer than the longest paced delivery (comms.Pacer.MaxPacedDelay) plus
			// the transport timeout, so a send that is paced is not reported as failed.
			return callTool("comms.send", input, 4*time.Minute)
		},
	}
	cmd.Flags().StringVar(&channelID, "channel", "", "KARMAX channel id (default: the agent's primary channel)")
	return cmd
}

// callTool invokes a harness tool via the daemon API and prints the result.
func callTool(name string, input map[string]any, timeout time.Duration) error {
	return callToolAs("", name, input, timeout)
}

// callToolField invokes a tool and prints ONE field of its output.
//
// For `karmax claude`, where the operator asked a question and wants the answer
// — not the answer wrapped in the bookkeeping that came back with it.
func callToolField(name, field string, input map[string]any, timeout time.Duration) error {
	out, err := apiPOSTJSON("/api/tools/"+url.PathEscape(name), input, timeout)
	if err != nil {
		return err
	}
	if ok, _ := out["ok"].(bool); !ok {
		return toolError(name, asStr(out["error"]))
	}
	body, _ := out["output"].(map[string]any)
	if body == nil {
		printToolOutput(out["output"])
		return nil
	}
	// The harness declining is a fact the operator needs, not a silent empty
	// answer: it means the account is refusing, and nothing ran.
	if avail, present := body["available"].(bool); present && !avail {
		return fmt.Errorf("Claude is unavailable: %s", asStr(body["reason"]))
	}
	if v := asStr(body[field]); strings.TrimSpace(v) != "" {
		fmt.Println(v)
		return nil
	}
	printToolOutput(out["output"])
	return nil
}

// callToolAs runs a tool on one member's behalf, for connectors that
// authenticate as an individual.
func callToolAs(member, name string, input map[string]any, timeout time.Duration) error {
	return callToolIn(member, "", name, input, timeout)
}

// callToolIn invokes a tool, optionally one granted only to a running turn.
func callToolIn(member, turn, name string, input map[string]any, timeout time.Duration) error {
	q := url.Values{}
	if member != "" {
		q.Set("as", member)
	}
	if turn != "" {
		q.Set("turn", turn)
	}
	path := "/api/tools/" + url.PathEscape(name)
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	out, err := apiPOSTJSON(path, input, timeout)
	if err != nil {
		return err
	}
	printNote(out)
	if ok, _ := out["ok"].(bool); !ok {
		return toolError(name, asStr(out["error"]))
	}
	printToolOutput(out["output"])
	return nil
}

// printNote shows what the daemon says about an answer, beside it: the output
// itself may be read by a script.
func printNote(out map[string]any) {
	if n := asStr(out["note"]); n != "" {
		fmt.Fprintln(os.Stderr, "note:", n)
	}
}

func printToolOutput(v any) {
	switch t := v.(type) {
	case nil:
		fmt.Println("ok")
	case string:
		fmt.Println(t)
	default:
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			fmt.Printf("%v\n", v)
			return
		}
		fmt.Println(string(b))
	}
}

// parseKVArgs turns trailing key=value args into a tool input map. Values that
// parse as JSON (numbers, booleans, objects, arrays) are passed typed;
// everything else is a string.
func parseKVArgs(args []string) (map[string]any, error) {
	input := map[string]any{}
	for _, a := range args {
		k, v, found := strings.Cut(a, "=")
		if !found || k == "" {
			return nil, fmt.Errorf("expected key=value, got %q", a)
		}
		var typed any
		if err := json.Unmarshal([]byte(v), &typed); err == nil {
			input[k] = typed
		} else {
			input[k] = v
		}
	}
	return input, nil
}

// toolError names the tool in a failed call's error, unless the message already
// does (the argument check writes "<tool>: unknown argument …" itself).
func toolError(name, msg string) error {
	if strings.HasPrefix(msg, name+":") {
		return errors.New(msg)
	}
	return fmt.Errorf("%s: %s", name, msg)
}
