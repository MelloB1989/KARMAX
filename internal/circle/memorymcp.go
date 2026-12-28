package circle

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"strings"
	"sync/atomic"

	"github.com/MelloB1989/karmax/internal/tools"
)

// The memory of a session that is not confined, over MCP (karmax tool mcp
// --memory): recall_memory, save_memory and find_skill, named, asked and
// answered as GitLoom's own MCP server does, so that what is written for that
// one goes on working. This one asks the daemon with the session's token, and
// the daemon answers for the turn the session is on.

// MemoryPost asks one of the daemon's memory routes: "recall" or "save". An
// error is that the daemon gave no answer; one that is a NotTaken says that it
// surely did not do what it was asked.
type MemoryPost func(ctx context.Context, route string, body map[string]any) (text string, failed bool, err error)

const recallSchema = `{"type":"object","properties":{
"query":{"type":"string","description":"What you want to know, phrased as a question in the user's own terms. Leave it out only when tags, since, until, tiers or paths are given, to list everything they match, newest first."},
"tags":{"type":"array","items":{"type":"string"},"description":"Optional: only memories carrying any of these tags."},
"since":{"type":"string","description":"Optional: only memories from this time on. A date YYYY-MM-DD or an RFC 3339 time."},
"until":{"type":"string","description":"Optional: only memories up to this time. A date YYYY-MM-DD, which includes that whole day, or an RFC 3339 time."},
"time_field":{"type":"string","enum":["occurred","created","updated"],"description":"Optional: which time since and until bound. occurred (the default) is when the thing happened; created and updated are when the memory was written or last changed."},
"tiers":{"type":"array","items":{"type":"string","enum":["facts","incidents","rules","skills"]},"description":"Optional: only these kinds of memory. facts are stable knowledge, incidents dated events, rules standing instructions, skills procedures."},
"paths":{"type":"array","items":{"type":"string"},"description":"Optional: only memories under these directories, e.g. \"facts/events\"."}
},"additionalProperties":false}`

const saveSchema = `{"type":"object","properties":{
"fact":{"type":"string","description":"The thing to remember, as one self-contained sentence including any specifics (names, numbers, dates). It will be read months later with no surrounding conversation."},
"tags":{"type":"array","items":{"type":"string"},"description":"Optional: short labels to file it under, such as a project or a person."},
"occurred_at":{"type":"string","description":"When what this fact describes happened, if the user said: a date YYYY-MM-DD or an RFC 3339 time. Leave it out for timeless facts."}
},"required":["fact"],"additionalProperties":false}`

const skillSchema = `{"type":"object","properties":{"task":{"type":"string","description":"The task you are about to do, in a few words."}},"required":["task"],"additionalProperties":false}`

var memoryTools = []tools.ToolManifest{
	{Name: "recall_memory", Parameters: json.RawMessage(recallSchema), Description: "Search long-term memory: people, projects, decisions, preferences and what happened before. " +
		"Call this before answering anything that may depend on it. It gives what whoever you are answering may be told."},
	{Name: "save_memory", Parameters: json.RawMessage(saveSchema), Description: "Save something worth knowing in later conversations: a durable fact, a decision, a preference, a plan, a relationship. " +
		"Do not save small talk or anything you inferred."},
	{Name: "find_skill", Parameters: json.RawMessage(skillSchema), Description: "Look up how to do something you were taught before: a procedure, a checklist, a way of working. " +
		"Call this before carrying out a multi-step task."},
}

// ServeMemory answers MCP requests for the memory tools until in ends. raw, when
// given, answers what the daemon does not.
func ServeMemory(ctx context.Context, in io.Reader, out io.Writer, post MemoryPost, raw *RawServer) error {
	var names []string
	for _, t := range memoryTools {
		names = append(names, t.Name)
	}
	if raw == nil {
		return Serve(ctx, in, out, memoryAPI{post}, names)
	}
	var fell atomic.Int64
	return Serve(ctx, in, out, withFallback{raw: *raw, fell: &fell, memoryAPI: memoryAPI{func(ctx context.Context, route string, body map[string]any) (string, bool, error) {
		n := fell.Load()
		if n > 0 {
			if body = maps.Clone(body); body == nil { // a call without arguments
				body = map[string]any{}
			}
			body["fell_back"] = n
		}
		text, failed, err := post(ctx, route, body)
		if err == nil {
			fell.Add(-n)
		}
		return text, failed, err
	}}}, names)
}

type memoryAPI struct{ post MemoryPost }

func (memoryAPI) List(context.Context) ([]tools.ToolManifest, error) { return memoryTools, nil }

func (m memoryAPI) Call(ctx context.Context, name string, input map[string]any) (string, bool, error) {
	switch name {
	case "recall_memory":
		return m.post(ctx, "recall", input)
	case "save_memory":
		return m.post(ctx, "save", input)
	case "find_skill":
		task, _ := input["task"].(string)
		if strings.TrimSpace(task) == "" {
			return "No task was provided.", true, nil
		}
		return m.post(ctx, "recall", map[string]any{"skill_for": task})
	}
	return fmt.Sprintf("there is no tool %q here", name), true, nil
}

// MemoryMCPServer is the entry of an --mcp-config for ServeMemory. The session's
// token is not in it, for anybody may read a command line: the server gets it
// from the session's environment. raw is ServeMemory's, or nil.
func MemoryMCPServer(bin, apiURL string, raw *RawServer) map[string]any {
	args := []string{}
	for _, k := range LoginEnv {
		args = append(args, "-u", k)
	}
	args = append(args, bin, "tool", "mcp", "--memory", "--api", apiURL)
	if raw != nil {
		args = append(args, "--fallback", raw.flag())
	}
	return map[string]any{"type": "stdio", "command": "env", "args": args}
}
