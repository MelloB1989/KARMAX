package fleetapi

import "time"

// TaskSkills is which skills a task was given and which its agent opened: with the Skill tool, or by reading the
// skill's SKILL.md.
type TaskSkills struct {
	Given     []string   `json:"given,omitempty"`
	Opened    []SkillUse `json:"opened,omitempty"` // the first opened first
	NotOpened []string   `json:"not_opened,omitempty"`
	// ReadAt is when the agent's session was last read for this. Without it nothing is known of what was opened.
	ReadAt *time.Time `json:"read_at,omitempty"`
}

// SkillUse is a skill that was opened.
type SkillUse struct {
	Skill string    `json:"skill"`
	First time.Time `json:"first"`
	Times int       `json:"times"`
	// Early says it was open already when the task began, in the conversation the task went on in: First is from then, and
	// Times counts only what came after.
	Early bool `json:"early,omitempty"`
}
