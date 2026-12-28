// Package guide holds the text that teaches a Claude session to put the
// fleet to work: printed by `fleetctl guide`, served by fleetd, and installed
// as a Claude Code skill by `fleetctl skill install`, with the fleet-memory
// skill beside it.
package guide

import (
	_ "embed"
	"strings"
)

//go:embed guide.md
var text string

const frontmatter = "---\nname: fleet\n" +
	"description: Use when work can be delegated to the standby Claude Code agent fleet — parallel or independent " +
	"coding tasks, \"use the fleet/agents\", fan-out, or long-running work — to run, wait for, review and merge " +
	"agent tasks with fleetctl.\n---\n\n"

// Text is the guide.
func Text() string { return strings.TrimRight(text, "\n") + "\n" }

// Skill is Text as a Claude Code skill: SKILL.md.
func Skill() string { return frontmatter + Text() }

//go:embed memory.md
var memoryText string

const memoryFrontmatter = "---\nname: fleet-memory\n" +
	"description: Use before starting work on a person, project or decision the operator has history with, and when " +
	"you learn a durable fact worth keeping: recall the operator's long-term memory and suggest additions with " +
	"fleetctl memory (or the fleet MCP server's memory_recall / memory_suggest).\n---\n\n"

// MemorySkill teaches recalling the operator's memory and suggesting to it:
// the fleet-memory skill, installed beside the fleet skill.
func MemorySkill() string { return memoryFrontmatter + strings.TrimRight(memoryText, "\n") + "\n" }

//go:embed shared-memory.md
var sharedText string

const sharedFrontmatter = "---\nname: fleet-memory\n" +
	"description: Use before starting work on a project or decision that others have history with, and when you learn a " +
	"durable fact they need too: search the fleet's shared memory and suggest additions with fleetctl memory (or the " +
	"fleet MCP server's memory_recall / memory_suggest).\n---\n\n"

// SharedMemorySkill is the fleet-memory skill for somebody who has the shared
// memory alone.
func SharedMemorySkill() string {
	return sharedFrontmatter + strings.TrimRight(sharedText, "\n") + "\n"
}

//go:embed karmax.md
var karmaxText string

const karmaxFrontmatter = "---\nname: karmax\n" +
	"description: Use when a task depends on something about the operator that is not in front of you (a person, " +
	"a past decision, a preference, their systems, their accounts), when something must be done or sent on " +
	"their behalf, when you need to know what their other sessions or agents are doing, or when you are blocked " +
	"on a decision that is theirs: KARMAX, the operator's personal AI, is reachable with fleetctl.\n---\n\n"

// KarmaxSkill tells a session what KARMAX is and how to reach it: the karmax
// skill, installed beside the fleet skill on the operator's side.
func KarmaxSkill() string { return karmaxFrontmatter + strings.TrimRight(karmaxText, "\n") + "\n" }

// IsKarmaxSkill is whether a SKILL.md is the karmax skill fleetctl writes
// (any version of its text), not one of someone's own.
func IsKarmaxSkill(text string) bool { return strings.HasPrefix(text, karmaxFrontmatter) }

// IsMemorySkill is whether a SKILL.md is the fleet-memory skill fleetctl
// writes (any version of its text), not one of someone's own.
func IsMemorySkill(text string) bool {
	return strings.HasPrefix(text, memoryFrontmatter) || strings.HasPrefix(text, sharedFrontmatter)
}

// NotesBody is the operator's notes as a part of the karmax skill: their
// headings sit under the section that holds them, whatever level they were
// written at, so a note cannot pass for a section of the skill itself.
func NotesBody(notes string) string {
	lines := strings.Split(strings.TrimSpace(notes), "\n")
	fence := false
	for i, l := range lines {
		if strings.HasPrefix(strings.TrimSpace(l), "```") {
			fence = !fence
			continue
		}
		if fence {
			continue
		}
		if t := strings.TrimLeft(l, "#"); t != l && strings.HasPrefix(t, " ") {
			lines[i] = "###" + t
		}
	}
	return strings.Join(lines, "\n")
}
