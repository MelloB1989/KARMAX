package store

// What lanes know beside their events (internal/agent/laneoutage.go,
// lanedid.go, lanelease.go) and what they would do (laneshadow.go). Additive, and empty
// until KARMAX_COALESCE or KARMAX_COALESCE_SHADOW is set.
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

	// One row per event that got a turn while KARMAX_COALESCE_SHADOW was set:
	// how it went, and the turn lanes would have put it in, and when.
	`CREATE TABLE IF NOT EXISTS lane_shadow (
		event_id       TEXT PRIMARY KEY,
		agent_id       TEXT NOT NULL,
		lane           TEXT NOT NULL,
		turn           TEXT NOT NULL,
		size           INTEGER NOT NULL,
		arrived_at     INT8 NOT NULL,
		ran_at         INT8 NOT NULL,
		ran_ms         INT8 NOT NULL,
		would_start_at INT8 NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_lane_shadow_age ON lane_shadow(arrived_at)`,
}

func init() { migrations = append(migrations, laneStateMigrations...) }
