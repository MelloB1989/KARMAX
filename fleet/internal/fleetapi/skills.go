package fleetapi

import "github.com/MelloB1989/karmax/fleet/internal/skills"

// The operator's published skills: GET PathSkills is SkillList; GET
// PathSkills + "/{name}" is that skill as a gzipped tar of its files under
// its name, with its sum in HeaderSkillSum.
const (
	PathSkills     = "/v1/skills"
	HeaderSkillSum = "X-Fleet-Skill-Sum"
)

// PathKarmaxAsk: POST {from, text, timeout} puts a question from one of the
// operator's sessions to the orchestrator and holds the request for its
// answer (daemon.OrchestratorAnswer).
const PathKarmaxAsk = "/v1/karmax/ask"

// SkillList is GET /v1/skills.
type SkillList struct {
	Skills []skills.Skill `json:"skills"`
}
