package fleetapi

import "time"

// TaskSkills is which skills a task was given and which its agent opened: with the Skill tool, or by reading the
// skill's SKILL.md.
type TaskSkills struct {
	Given  []string   `json:"given,omitempty"`
	Opened []SkillUse `json:"opened,omitempty"` // the first opened first
	// NotOpened is what of Given was not. Empty also when the task went on in a conversation that had worked before, as a
	// parked one does: a skill may have been opened there.
	NotOpened []string `json:"not_opened,omitempty"`
	// ReadAt is when the agent's session was last read for this. Without it nothing is known of what was opened.
	ReadAt *time.Time `json:"read_at,omitempty"`
}

// SkillUse is a skill that was opened.
type SkillUse struct {
	Skill string    `json:"skill"`
	First time.Time `json:"first"`
	Times int       `json:"times"`
}
