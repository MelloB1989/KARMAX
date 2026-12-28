package fleetapi

// The longest names fleetd takes. A longer one is refused, never cut: a session known by a cut name is not found by
// its whole one. LeadPrefix and the longest project id fit in a session's name (TestALeadsNameAlwaysFits).
const (
	MaxSessionName = 64 // a desk session's name, in letters
	MaxProjectID   = 50 // a project's id
	LeadPrefix     = "lead-"
)
