package store

// What lanes know beside their events (internal/agent/laneoutage.go,
// lanedid.go, lanelease.go). Additive, and empty until KARMAX_COALESCE is set.
var laneStateMigrations = []string{
	// One row per thing remembered: an outage in progress, or what a failed
	// turn had done, for the next turn of its lane.
	`CREATE TABLE IF NOT EXISTS lane_state (
		agent_id   TEXT NOT NULL,
		name       TEXT NOT NULL,
		value      TEXT NOT NULL,
		updated_at INT8 NOT NULL,
		PRIMARY KEY (agent_id, name)
	)`,

	// One row per agent: the process that may work its lanes, until when.
	`CREATE TABLE IF NOT EXISTS lane_leases (
		agent_id TEXT PRIMARY KEY,
		owner    TEXT NOT NULL DEFAULT '',
		process  TEXT NOT NULL DEFAULT '',
		host     TEXT NOT NULL DEFAULT '',
		pid      INT8 NOT NULL DEFAULT 0,
		until_at INT8 NOT NULL DEFAULT 0
	)`,
}

func init() { migrations = append(migrations, laneStateMigrations...) }
