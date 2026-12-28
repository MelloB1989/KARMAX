package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/tools"
	"github.com/spf13/cobra"
)

// These commands talk to a running KARMAX instance over its API (see
// apiclient.go), or read the config locally where that's the source of truth.

func newAgentCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "agent", Short: "Inspect configured agents"}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List configured agents",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, err := config.Load(findConfig())
			if err != nil {
				return err
			}
			if len(cfg.Agents) == 0 {
				fmt.Println("no agents configured.")
				return nil
			}
			for _, a := range cfg.Agents {
				fmt.Printf("• %-12s %s  (model: %s/%s, %d tools)\n", a.ID, a.Name, a.Provider, a.Model, len(a.Tools))
			}
			return nil
		},
	})
	cmd.AddCommand(newConversationCmd())
	return cmd
}

// newConversationCmd shows the stored conversation and whether it is compacting.
func newConversationCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "conversation [agent]",
		Short: "Show the stored conversation: size, tool calls, and compaction state",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			cfg, err := config.Load(findConfig())
			if err != nil {
				return err
			}
			agentID := ""
			if len(args) > 0 {
				agentID = args[0]
			} else if len(cfg.Agents) > 0 {
				agentID = cfg.Agents[0].ID
			}
			if agentID == "" {
				return fmt.Errorf("no agent configured; name one explicitly")
			}

			s, err := openStore()
			if err != nil {
				return err
			}
			defer s.Close()

			stats, err := s.ConversationStats(agentID)
			if err != nil {
				return err
			}

			fmt.Printf("agent          %s\n", agentID)
			fmt.Printf("messages       %d", stats.Messages)
			if len(stats.ByRole) > 0 {
				roles := make([]string, 0, len(stats.ByRole))
				for r, n := range stats.ByRole {
					roles = append(roles, fmt.Sprintf("%s %d", r, n))
				}
				sort.Strings(roles)
				fmt.Printf("  (%s)", strings.Join(roles, ", "))
			}
			fmt.Println()
			fmt.Printf("with tools     %d\n", stats.WithToolCalls)

			threshold := 0
			keepRecent := 0
			for _, a := range cfg.Agents {
				if a.ID == agentID {
					threshold, keepRecent = a.CompactionThreshold, a.CompactionKeepRecent
				}
			}
			fmt.Printf("tokens         %d", stats.Tokens)
			if threshold > 0 {
				fmt.Printf(" of %d (%d%% — compacts at 100%%, keeping the last %d messages)",
					threshold, stats.Tokens*100/int64(threshold), keepRecent)
			}
			fmt.Println()

			if stats.LastCompactedAt.IsZero() {
				fmt.Println("compaction     never run on this history")
			} else {
				fmt.Printf("compaction     last ran %s (%s ago)\n",
					stats.LastCompactedAt.Local().Format("2006-01-02 15:04"),
					time.Since(stats.LastCompactedAt).Round(time.Minute))
			}
			if !stats.OldestMessageAt.IsZero() {
				fmt.Printf("history since  %s\n", stats.OldestMessageAt.Local().Format("2006-01-02 15:04"))
			}
			return nil
		},
	}
}

func newSchedulerCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "scheduler", Short: "Inspect and run scheduled jobs / loops"}
	cmd.AddCommand(
		&cobra.Command{
			Use:   "list",
			Short: "List scheduled jobs and loops",
			Args:  cobra.NoArgs,
			RunE: func(_ *cobra.Command, _ []string) error {
				out, err := apiGET("/api/activity")
				if err != nil {
					return err
				}
				jobs := asList(out["jobs"])
				if len(jobs) == 0 {
					fmt.Println("no scheduled jobs.")
					return nil
				}
				for _, j := range jobs {
					next := asStr(j["next_run"])
					if next == "" {
						next = "—"
					}
					fmt.Printf("• %-22s cron=%-14s runs=%v  next=%s\n", asStr(j["name"]), asStr(j["cron"]), j["run_count"], next)
				}
				return nil
			},
		},
		&cobra.Command{
			Use:   "run <id>",
			Short: "Run a job/loop now (e.g. loopkit:tech-news)",
			Args:  cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				out, err := apiPOST("/api/jobs/" + url.PathEscape(args[0]) + "/run")
				if err != nil {
					return err
				}
				fmt.Printf("ran: %s\n", asStr(out["ran"]))
				return nil
			},
		},
		settleJobCmd("yearly", "Keep a job that names one date: it is meant to run every year"),
		settleJobCmd("retire", "End a job that names one date: it was meant to run once"),
	)
	return cmd
}

func settleJobCmd(what, short string) *cobra.Command {
	return &cobra.Command{
		Use:   what + " <id>",
		Short: short,
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			out, err := apiPOST("/api/jobs/" + url.PathEscape(args[0]) + "/" + what)
			if err != nil {
				return err
			}
			fmt.Printf("%s: %s\n", what, asStr(out["job"]))
			return nil
		},
	}
}

func newWebhookCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "webhook", Short: "Inspect webhook activity"}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List recent webhook events",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			out, err := apiGET("/api/activity")
			if err != nil {
				return err
			}
			whs := asList(out["webhooks"])
			if len(whs) == 0 {
				fmt.Println("no recent webhook events.")
				return nil
			}
			for _, w := range whs {
				fmt.Printf("• %-6s %-24s %s\n", asStr(w["method"]), asStr(w["route"]), asStr(w["received_at"]))
			}
			return nil
		},
	})
	return cmd
}

// formatMemoryHit is one search result line, with its id when asked.
func formatMemoryHit(e map[string]any, withID bool) string {
	line := oneLine(asStr(e["content"]), 200)
	if withID {
		if id := asStr(e["id"]); id != "" {
			line = "[" + id + "] " + line
		}
	}
	return "• " + line
}

// formatMemoryHitFull is a search result with its id and whole content —
// what correcting a fact needs, since a correction replaces all of it.
func formatMemoryHitFull(e map[string]any) string {
	return "• [" + asStr(e["id"]) + "]\n" + strings.TrimSpace(asStr(e["content"])) + "\n"
}

func newMemoryCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "memory", Short: "Search, add to, and export agent memory"}

	var category, importance, tags string
	var pinned bool
	var ttlDays int
	var date, channel, chat, dir string
	add := &cobra.Command{
		Use:   "add <fact...>",
		Short: "Save a durable fact to long-term memory (deduplicated)",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			input := map[string]any{
				"content":    strings.Join(args, " "),
				"category":   category,
				"importance": importance,
			}
			if tags != "" {
				input["tags"] = tags
			}
			if pinned {
				input["pinned"] = true
			}
			if ttlDays > 0 {
				input["ttl_days"] = ttlDays
			}
			for name, v := range map[string]string{"date": date, "source_channel": channel, "source_chat": chat, "source_dir": dir} {
				if v != "" {
					input[name] = v
				}
			}
			return callTool("memory.ingest", input, time.Minute)
		},
	}
	add.Flags().StringVar(&category, "category", "context", "category: user_info, project, decision, preference, context, task, relationship")
	add.Flags().StringVar(&importance, "importance", "medium", "importance: critical, high, medium, low")
	add.Flags().StringVar(&tags, "tags", "", "comma-separated tags")
	add.Flags().BoolVar(&pinned, "pinned", false, "never auto-forget this fact")
	add.Flags().IntVar(&ttlDays, "ttl-days", 0, "auto-expire after N days")
	add.Flags().StringVar(&date, "date", "", "the date the fact is about, YYYY-MM-DD or RFC 3339 (default today)")
	add.Flags().StringVar(&channel, "source-channel", "", "the channel the fact came from, such as whatsapp or claude-code (your own token only)")
	add.Flags().StringVar(&chat, "source-chat", "", "the chat's id there, or the Claude session's (your own token only)")
	add.Flags().StringVar(&dir, "source-dir", "", "the directory of a claude-code session (your own token only)")
	cmd.AddCommand(add, memoryMarksCmd(), memoryHowtosCmd(), memoryPeopleCmd(), memorySubjectsCmd(), memoryMergeCmd(), memoryOpenCmd(), memoryCloseCmd(), memorySuggestionsCmd())

	// --ids shows each hit's id, which is what memory.correct and memory.forget
	// take: a wrong fact found by search could otherwise only be removed by
	// a query that deletes whatever matches best.
	var showIDs, full, agentic bool
	search := &cobra.Command{
		Use:   "search <query>",
		Short: "Search long-term memory",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			if agentic {
				// A model searches in steps and answers: slower, and paid for.
				return callTool("memory.retrieve", map[string]any{"query": args[0], "agentic": true}, 3*time.Minute)
			}
			out, err := apiGET("/api/memory/entries?limit=25&q=" + url.QueryEscape(args[0]))
			if err != nil {
				return err
			}
			entries := asList(out["entries"])
			if len(entries) == 0 {
				fmt.Println("no matching memory entries.")
				return nil
			}
			for _, e := range entries {
				if full {
					fmt.Println(formatMemoryHitFull(e))
					continue
				}
				fmt.Println(formatMemoryHit(e, showIDs))
			}
			return nil
		},
	}
	search.Flags().BoolVar(&showIDs, "ids", false, "show each memory's id (for memory.correct / memory.forget)")
	search.Flags().BoolVar(&full, "full", false, "show each memory's id and whole content")
	search.Flags().BoolVar(&agentic, "agentic", false, "have a model search memory in several steps and answer (slower, paid per call); for a question one search cannot answer")

	cmd.AddCommand(
		search,
		&cobra.Command{
			Use:   "export",
			Short: "Dump recent memory entries",
			Args:  cobra.NoArgs,
			RunE: func(_ *cobra.Command, _ []string) error {
				out, err := apiGET("/api/memory/entries?limit=10000")
				if err != nil {
					return err
				}
				entries := asList(out["entries"])
				for _, e := range entries {
					fmt.Printf("- %s\n", oneLine(asStr(e["content"]), 400))
				}
				fmt.Printf("\n%d entries\n", len(entries))
				return nil
			},
		},
	)
	return cmd
}

func newToolCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "tool", Short: "List and invoke the agent's tools"}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List every tool the agent runs with (live, incl. memory/profile/MCP tools)",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			out, err := apiGET("/api/tools")
			if err != nil {
				// Daemon not running — fall back to the configured tool names.
				cfg, cerr := config.Load(findConfig())
				if cerr != nil || len(cfg.Agents) == 0 {
					return err
				}
				fmt.Println("(daemon not reachable — showing configured tool names only)")
				for _, t := range cfg.Agents[0].Tools {
					fmt.Printf("• %s\n", t)
				}
				return nil
			}
			toolsList := asList(out["tools"])
			if len(toolsList) == 0 {
				fmt.Println("no tools available.")
				return nil
			}
			for _, t := range toolsList {
				fmt.Printf("• %-24s %s\n", asStr(t["name"]), oneLine(asStr(t["description"]), 110))
			}
			fmt.Println("\nSee a tool's parameters before calling it: karmax tool show <name>")
			return nil
		},
	})
	cmd.AddCommand(&cobra.Command{
		Use:   "show <name>",
		Short: "Show one tool's description and parameters (type, required, enum)",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			out, err := apiGET("/api/tools")
			if err != nil {
				return err
			}
			for _, t := range asList(out["tools"]) {
				if tools.CanonicalName(asStr(t["name"])) != tools.CanonicalName(args[0]) {
					continue
				}
				raw, _ := json.Marshal(t["parameters"])
				fmt.Print(formatToolShow(asStr(t["name"]), asStr(t["description"]), raw))
				return nil
			}
			return fmt.Errorf("no tool named %q (karmax tool list shows them all)", args[0])
		},
	})

	var jsonInput, asMember, turn string
	call := &cobra.Command{
		Use:   "call <name> [key=value ...]",
		Short: "Invoke any harness tool (e.g. karmax tool call app.push title=Hi body=There); see karmax tool show <name> for its parameters",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			input := map[string]any{}
			if jsonInput != "" {
				if err := json.Unmarshal([]byte(jsonInput), &input); err != nil {
					return fmt.Errorf("--json must be a JSON object: %w", err)
				}
			}
			kv, err := parseKVArgs(args[1:])
			if err != nil {
				return err
			}
			for k, v := range kv {
				input[k] = v
			}
			return callToolIn(asMember, turn, args[0], input, 12*time.Minute)
		},
	}
	call.Flags().StringVar(&jsonInput, "json", "", "tool input as a JSON object (merged with key=value args)")
	call.Flags().StringVar(&asMember, "as", "", "org member to act on behalf of, for per-user connectors (Google)")
	call.Flags().StringVar(&turn, "turn", "", "call a tool granted to one running model turn (the token is given in that turn's prompt)")
	cmd.AddCommand(call)
	cmd.AddCommand(newToolMCPCmd())
	return cmd
}

func newMCPCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "mcp", Short: "Inspect configured MCP servers"}
	cmd.AddCommand(&cobra.Command{
		Use:   "list",
		Short: "List configured MCP servers (from config)",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			cfg, err := config.Load(findConfig())
			if err != nil {
				return err
			}
			if len(cfg.MCPs) == 0 {
				fmt.Println("no MCP servers configured.")
				return nil
			}
			for _, m := range cfg.MCPs {
				fmt.Printf("• %s\n", m.ID)
			}
			return nil
		},
	})
	return cmd
}

// formatToolShow renders a tool's description and declared parameters.
func formatToolShow(name, desc string, params json.RawMessage) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n%s\n\n", name, desc)
	spec := tools.ParseParams(params)
	if len(spec.Params) == 0 {
		b.WriteString("parameters: none declared (any key=value is passed through)\n")
		return b.String()
	}
	b.WriteString("parameters:\n")
	for _, p := range spec.Params {
		req := "optional"
		if p.Required {
			req = "required"
		}
		typ := p.Type
		if typ == "" {
			typ = "any"
		}
		fmt.Fprintf(&b, "  %s  %s, %s", p.Name, typ, req)
		if len(p.Enum) > 0 {
			fmt.Fprintf(&b, ", one of: %s", strings.Join(p.Enum, "|"))
		}
		if p.Description != "" {
			fmt.Fprintf(&b, " — %s", p.Description)
		}
		b.WriteString("\n")
	}
	if spec.Extra {
		b.WriteString("  (other keys are accepted)\n")
	}
	return b.String()
}
