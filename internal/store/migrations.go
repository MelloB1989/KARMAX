package store

import (
	"fmt"
	"strings"
)

var migrations = []string{
	// 001_agents
	`CREATE TABLE IF NOT EXISTS agent_snapshots (
		id          TEXT PRIMARY KEY,
		name        TEXT NOT NULL,
		status      TEXT NOT NULL,
		restarts    INTEGER DEFAULT 0,
		started_at  DATETIME,
		last_event  DATETIME,
		last_err    TEXT,
		def_json    TEXT NOT NULL,
		state_json  TEXT,
		updated_at  DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,

	// 002_events
	`CREATE TABLE IF NOT EXISTS events (
		id          TEXT PRIMARY KEY,
		kind        TEXT NOT NULL,
		agent_id    TEXT,
		payload     TEXT NOT NULL,
		meta        TEXT,
		created_at  DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_events_agent ON events(agent_id)`,
	`CREATE INDEX IF NOT EXISTS idx_events_kind  ON events(kind)`,
	`CREATE INDEX IF NOT EXISTS idx_events_time  ON events(created_at)`,

	// 003_memory
	`CREATE TABLE IF NOT EXISTS memory_entries (
		id          TEXT PRIMARY KEY,
		agent_id    TEXT NOT NULL,
		namespace   TEXT NOT NULL,
		role        TEXT NOT NULL,
		content     TEXT NOT NULL,
		tags        TEXT,
		created_at  DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_mem_ns ON memory_entries(namespace)`,

	// 004_pageindex
	`CREATE TABLE IF NOT EXISTS pageindex_trees (
		namespace   TEXT PRIMARY KEY,
		tree_blob   TEXT NOT NULL,
		toc_blob    TEXT,
		updated_at  DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,

	// 005_scheduler
	`CREATE TABLE IF NOT EXISTS scheduled_jobs (
		id          TEXT PRIMARY KEY,
		name        TEXT NOT NULL,
		cron        TEXT NOT NULL,
		agent_id    TEXT NOT NULL,
		payload     TEXT,
		enabled     INTEGER DEFAULT 1,
		last_run    DATETIME,
		next_run    DATETIME,
		run_count   INTEGER DEFAULT 0,
		catch_up    INTEGER DEFAULT 0,
		created_at  DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,

	// 006_webhooks
	`CREATE TABLE IF NOT EXISTS webhook_events (
		id          TEXT PRIMARY KEY,
		route       TEXT NOT NULL,
		method      TEXT NOT NULL,
		headers     TEXT,
		body        TEXT,
		received_at DATETIME NOT NULL DEFAULT (datetime('now')),
		dispatched  INTEGER DEFAULT 0
	)`,

	// 007_pageindex_nodes (flattened search index)
	`CREATE TABLE IF NOT EXISTS pageindex_nodes (
		id          TEXT PRIMARY KEY,
		namespace   TEXT NOT NULL,
		node_id     TEXT NOT NULL,
		parent_id   TEXT,
		path        TEXT,
		title       TEXT NOT NULL,
		summary     TEXT,
		search_text TEXT,
		raw_json    TEXT,
		created_at  DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_pi_nodes_ns ON pageindex_nodes(namespace)`,

	// 008_communication_channels
	`CREATE TABLE IF NOT EXISTS communication_channels (
		id          TEXT PRIMARY KEY,
		type        TEXT NOT NULL,
		agent_id    TEXT NOT NULL,
		config_json TEXT NOT NULL,
		status      TEXT NOT NULL DEFAULT 'disconnected',
		created_at  DATETIME NOT NULL DEFAULT (datetime('now')),
		updated_at  DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,

	// 009_channel_messages
	`CREATE TABLE IF NOT EXISTS channel_messages (
		id           TEXT PRIMARY KEY,
		channel_id   TEXT NOT NULL,
		channel_type TEXT NOT NULL,
		sender_id    TEXT,
		sender_name  TEXT,
		direction    TEXT NOT NULL,
		content      TEXT NOT NULL,
		reply_to_id  TEXT,
		metadata     TEXT,
		created_at   DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_chanmsg_channel ON channel_messages(channel_id)`,
	`CREATE INDEX IF NOT EXISTS idx_chanmsg_time ON channel_messages(created_at)`,

	// 010_coding_sessions
	`CREATE TABLE IF NOT EXISTS coding_sessions (
		id          TEXT PRIMARY KEY,
		tool_type   TEXT NOT NULL,
		session_id  TEXT NOT NULL,
		description TEXT,
		status      TEXT NOT NULL DEFAULT 'active',
		agent_id    TEXT NOT NULL,
		output      TEXT,
		created_at  DATETIME NOT NULL DEFAULT (datetime('now')),
		updated_at  DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_coding_agent ON coding_sessions(agent_id)`,
	`CREATE INDEX IF NOT EXISTS idx_coding_session ON coding_sessions(session_id)`,

	// 011_chat_history
	`CREATE TABLE IF NOT EXISTS chat_history (
		id           TEXT PRIMARY KEY,
		agent_id     TEXT NOT NULL,
		role         TEXT NOT NULL,
		content      TEXT NOT NULL,
		tool_calls   TEXT,
		tool_call_id TEXT,
		tokens       INTEGER DEFAULT 0,
		metadata     TEXT,
		created_at   DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_chat_agent ON chat_history(agent_id)`,
	`CREATE INDEX IF NOT EXISTS idx_chat_time ON chat_history(created_at)`,

	// 012_push_tokens
	`CREATE TABLE IF NOT EXISTS push_tokens (
		token       TEXT PRIMARY KEY,
		platform    TEXT,
		created_at  DATETIME NOT NULL DEFAULT (datetime('now')),
		updated_at  DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,

	// 013_proposals (human-in-the-loop approvals)
	`CREATE TABLE IF NOT EXISTS proposals (
		id              TEXT PRIMARY KEY,
		agent_id        TEXT NOT NULL,
		kind            TEXT,
		title           TEXT NOT NULL,
		summary         TEXT,
		context         TEXT,
		proposed_action TEXT,
		status          TEXT NOT NULL DEFAULT 'pending',
		decision_note   TEXT,
		result          TEXT,
		created_at      DATETIME NOT NULL DEFAULT (datetime('now')),
		decided_at      DATETIME
	)`,
	`CREATE INDEX IF NOT EXISTS idx_proposals_status ON proposals(status)`,
	`CREATE INDEX IF NOT EXISTS idx_proposals_time ON proposals(created_at)`,

	// 014_device_actions (on-device actions the phone app performs, e.g. EventKit)
	`CREATE TABLE IF NOT EXISTS device_actions (
		id          TEXT PRIMARY KEY,
		agent_id    TEXT NOT NULL,
		kind        TEXT NOT NULL,
		payload     TEXT NOT NULL,
		status      TEXT NOT NULL DEFAULT 'pending',
		result      TEXT,
		created_at  DATETIME NOT NULL DEFAULT (datetime('now')),
		done_at     DATETIME
	)`,
	`CREATE INDEX IF NOT EXISTS idx_device_actions_status ON device_actions(status)`,

	// 015_chat_summaries (cold per-chat context from background scans)
	`CREATE TABLE IF NOT EXISTS chat_summaries (
		chat_jid          TEXT PRIMARY KEY,
		chat_name         TEXT,
		is_group          INTEGER DEFAULT 0,
		summary           TEXT,
		message_count     INTEGER DEFAULT 0,
		own_message_count INTEGER DEFAULT 0,
		last_message_at   DATETIME,
		summarized_at     DATETIME,
		status            TEXT DEFAULT 'pending'
	)`,
	`CREATE INDEX IF NOT EXISTS idx_chat_summaries_status ON chat_summaries(status)`,

	// 016_app_messages (the phone-app conversation thread, separate from the
	// agent's full working chat_history which also holds WhatsApp/loop turns)
	`CREATE TABLE IF NOT EXISTS app_messages (
		id         TEXT PRIMARY KEY,
		agent_id   TEXT NOT NULL,
		role       TEXT NOT NULL,
		content    TEXT NOT NULL,
		created_at DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_app_messages_agent ON app_messages(agent_id, created_at)`,

	// 017_memory_links (LLM-generated relationships between memory entries)
	`CREATE TABLE IF NOT EXISTS memory_links (
		from_id    TEXT NOT NULL,
		to_id      TEXT NOT NULL,
		relation   TEXT,
		created_at DATETIME NOT NULL DEFAULT (datetime('now')),
		PRIMARY KEY (from_id, to_id, relation)
	)`,

	// 018_contacts (phone contact directory synced from the app, to resolve
	// WhatsApp numbers -> saved names)
	`CREATE TABLE IF NOT EXISTS contacts (
		phone      TEXT PRIMARY KEY,
		name       TEXT NOT NULL,
		updated_at DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,

	// 019_notifications (agent updates/alerts surfaced in the app feed; every
	// app.push is persisted here so the feed survives a missed/undelivered push)
	`CREATE TABLE IF NOT EXISTS notifications (
		id         TEXT PRIMARY KEY,
		agent_id   TEXT NOT NULL,
		kind       TEXT,
		title      TEXT,
		body       TEXT NOT NULL,
		data       TEXT,
		created_at DATETIME NOT NULL DEFAULT (datetime('now')),
		read_at    DATETIME
	)`,
	`CREATE INDEX IF NOT EXISTS idx_notifications_time ON notifications(created_at)`,
	`CREATE INDEX IF NOT EXISTS idx_notifications_unread ON notifications(read_at)`,

	// 020_memory_metadata — structured fields for agentic recall: importance
	// (1=low..4=critical), pinned, usage reinforcement, TTL, and category. These
	// ADD COLUMNs are idempotent (migrate() tolerates "duplicate column name").
	`ALTER TABLE memory_entries ADD COLUMN category TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE memory_entries ADD COLUMN importance INTEGER NOT NULL DEFAULT 2`,
	`ALTER TABLE memory_entries ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE memory_entries ADD COLUMN access_count INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE memory_entries ADD COLUMN last_accessed_at DATETIME`,
	`ALTER TABLE memory_entries ADD COLUMN expires_at DATETIME`,
	`CREATE INDEX IF NOT EXISTS idx_mem_ns_importance ON memory_entries(namespace, importance)`,
	`CREATE INDEX IF NOT EXISTS idx_mem_expires ON memory_entries(expires_at)`,

	// reviews: open "is this still relevant?" clarification questions the agent
	// asks about STALE memory/reminders/commitments. Latched by target so an
	// item is never re-asked once answered; resolvable from app OR WhatsApp.
	`CREATE TABLE IF NOT EXISTS reviews (
		id           TEXT PRIMARY KEY,
		namespace    TEXT NOT NULL,
		target_kind  TEXT NOT NULL,          -- memory | reminder | commitment | task
		target_id    TEXT NOT NULL DEFAULT '',
		dedup_key    TEXT NOT NULL,          -- stable key so the same item is asked once
		question     TEXT NOT NULL,
		options      TEXT NOT NULL DEFAULT '[]',
		context      TEXT NOT NULL DEFAULT '',
		status       TEXT NOT NULL DEFAULT 'open',  -- open | resolved | dismissed
		answer       TEXT NOT NULL DEFAULT '',
		resolution   TEXT NOT NULL DEFAULT '',       -- kept | updated | forgotten | done | dropped
		created_at   DATETIME NOT NULL DEFAULT (datetime('now')),
		resolved_at  DATETIME
	)`,
	`CREATE INDEX IF NOT EXISTS idx_reviews_status ON reviews(namespace, status)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_reviews_dedup ON reviews(namespace, dedup_key)`,

	// 019_kv_memory — short-term scratch memory for loops. Namespaced by
	// "group" (a loop picks its own, e.g. one per chat), key/value chosen by the
	// caller, with an optional TTL. Durable (survives restarts) but expiring, so
	// it complements long-term memory_entries rather than replacing it.
	`CREATE TABLE IF NOT EXISTS kv_memory (
		grp        TEXT NOT NULL,
		key        TEXT NOT NULL,
		value      TEXT NOT NULL,
		expires_at DATETIME,
		created_at DATETIME NOT NULL DEFAULT (datetime('now')),
		updated_at DATETIME NOT NULL DEFAULT (datetime('now')),
		PRIMARY KEY (grp, key)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_kv_memory_grp ON kv_memory(grp)`,
	`CREATE INDEX IF NOT EXISTS idx_kv_memory_expires ON kv_memory(expires_at)`,

	// 020_gitloom_outbox — dropped.
	//
	// Memories used to be written to SQLite and queued here for delivery,
	// because GitLoom was a hosted service on the far side of home internet and
	// a blink must not lose a memory. It runs locally as part of KARMAX now, so
	// the queue buys nothing and the local copy it protected has become the
	// real cost: two stores that can disagree, silently, because a memory
	// forgotten in one and recalled from the other looks exactly like a memory
	// that was never forgotten.
	//
	// GitLoom is the store. SQLite keeps everything it was always for —
	// contacts, events, queues, timers, loop state, crash persistence.
	`DROP TABLE IF EXISTS gitloom_outbox`,

	// Where each local entry ended up in GitLoom. Retained because
	// memory_entries still holds history from before the move, and because an
	// install with no GitLoom configured keeps using that table as its store.
	`ALTER TABLE memory_entries ADD COLUMN gitloom_path TEXT NOT NULL DEFAULT ''`,
	`CREATE INDEX IF NOT EXISTS idx_mem_gitloom_path ON memory_entries(gitloom_path)`,

	// 021_loop_runs — durable loop execution.
	//
	// A loop run used to be a goroutine and a log line. When it failed the work
	// was gone, and the only trace was a WARN: 141 failures over three days,
	// all the same dead gateway, none retried and none visible while the daemon
	// reported itself healthy. A run is now a row that outlives the process.
	`CREATE TABLE IF NOT EXISTS loop_runs (
		id           TEXT PRIMARY KEY,
		loop         TEXT NOT NULL,
		trigger_kind TEXT NOT NULL DEFAULT '',
		status       TEXT NOT NULL DEFAULT 'running',  -- running | ok | failed | dead
		attempt      INTEGER NOT NULL DEFAULT 1,
		started_at   DATETIME NOT NULL,
		finished_at  DATETIME,
		duration_ms  INTEGER,
		error        TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_loop_runs_loop ON loop_runs(loop, started_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_loop_runs_status ON loop_runs(status, started_at DESC)`,

	// One row per loop: the lease that makes runs single-flight, and the
	// counters that let `karmax status` say a loop has gone dark.
	`CREATE TABLE IF NOT EXISTS loop_state (
		loop            TEXT PRIMARY KEY,
		lease_until     DATETIME,
		lease_owner     TEXT NOT NULL DEFAULT '',
		last_success_at DATETIME,
		last_failure_at DATETIME,
		consec_fails    INTEGER NOT NULL DEFAULT 0,
		next_retry_at   DATETIME,
		retry_attempt   INTEGER NOT NULL DEFAULT 0,
		last_error      TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_loop_state_retry ON loop_state(next_retry_at)`,

	// 022_mesh — other KARMAX instances, and this instance's stance toward them.
	//
	// This table is the access-control list. A verified signature proves who
	// sent an envelope; `state` decides whether that sender may say anything.
	// An instance not listed here, or listed and not accepted, is ignored —
	// default deny, so the mesh is opt-in per peer rather than open by default.
	`CREATE TABLE IF NOT EXISTS mesh_peers (
		id           TEXT PRIMARY KEY,          -- Ed25519 signing key: the identity
		name         TEXT NOT NULL DEFAULT '',  -- self-declared; display only
		box_pub      TEXT NOT NULL DEFAULT '',
		endpoint     TEXT NOT NULL DEFAULT '',
		state        TEXT NOT NULL DEFAULT 'pending', -- pending|accepted|blocked|revoked
		fingerprint  TEXT NOT NULL DEFAULT '',
		scopes       TEXT NOT NULL DEFAULT '',  -- what an accepted peer may do
		direction    TEXT NOT NULL DEFAULT 'in',
		note         TEXT NOT NULL DEFAULT '',
		created_at   DATETIME NOT NULL DEFAULT (datetime('now')),
		decided_at   DATETIME,
		last_seen_at DATETIME
	)`,
	`CREATE INDEX IF NOT EXISTS idx_mesh_peers_state ON mesh_peers(state)`,

	`CREATE TABLE IF NOT EXISTS mesh_messages (
		id          TEXT PRIMARY KEY,
		peer_id     TEXT NOT NULL,
		peer_name   TEXT NOT NULL DEFAULT '',
		kind        TEXT NOT NULL,
		direction   TEXT NOT NULL DEFAULT 'in',
		body        TEXT NOT NULL DEFAULT '',
		via         TEXT NOT NULL DEFAULT '',  -- org key, when sent under a certificate
		received_at DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_mesh_messages_time ON mesh_messages(received_at DESC)`,

	// 018_mesh_delegation
	`ALTER TABLE mesh_messages ADD COLUMN origin TEXT NOT NULL DEFAULT ''`,

	// 019_event_log — the durable replacement for the in-memory bus.
	`CREATE TABLE IF NOT EXISTS event_log (
		seq        INTEGER PRIMARY KEY AUTOINCREMENT,
		event_id   TEXT NOT NULL UNIQUE,
		workspace  TEXT NOT NULL DEFAULT 'default',
		kind       TEXT NOT NULL,
		agent_id   TEXT,
		payload    TEXT NOT NULL DEFAULT '{}',
		meta       TEXT NOT NULL DEFAULT '{}',
		created_at DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_event_log_read ON event_log(workspace, seq)`,
	`CREATE INDEX IF NOT EXISTS idx_event_log_kind ON event_log(workspace, kind, seq)`,
	`CREATE INDEX IF NOT EXISTS idx_event_log_agent ON event_log(workspace, agent_id, seq)`,

	`CREATE TABLE IF NOT EXISTS event_offsets (
		subscriber TEXT NOT NULL,
		workspace  TEXT NOT NULL DEFAULT 'default',
		seq        INTEGER NOT NULL DEFAULT 0,
		updated_at DATETIME NOT NULL DEFAULT (datetime('now')),
		PRIMARY KEY (subscriber, workspace)
	)`,

	`CREATE TABLE IF NOT EXISTS event_dead_letters (
		id         INTEGER PRIMARY KEY AUTOINCREMENT,
		subscriber TEXT NOT NULL,
		event_seq  INTEGER NOT NULL,
		event_id   TEXT NOT NULL,
		kind       TEXT NOT NULL,
		attempts   INTEGER NOT NULL DEFAULT 0,
		last_error TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_dead_letters_time ON event_dead_letters(created_at DESC)`,

	// Carry the old events table across so the operator's history survives the
	// switch. Ordered by time so seq matches the order things actually happened.
	//
	// Only into an EMPTY log. This list is replayed on every store open, and
	// retention prunes event_log while leaving the old table untouched — so
	// without the guard, every open after a prune re-inserted the pruned history
	// under fresh sequence numbers, and every subscriber read months-old events
	// as new. On 27 Sep that put 27,447 events from June to August on the live
	// bus at once, and wa-monitor answered three-month-old conversations in ten
	// chats, a client's among them. OR IGNORE only skips rows still present;
	// it was never protection against rows that had been deliberately removed.
	`INSERT OR IGNORE INTO event_log (event_id, workspace, kind, agent_id, payload, meta, created_at)
	 SELECT id, 'default', kind, agent_id,
	        COALESCE(NULLIF(payload, ''), '{}'), COALESCE(NULLIF(meta, ''), '{}'), created_at
	 FROM events
	 WHERE NOT EXISTS (SELECT 1 FROM event_log)
	 ORDER BY created_at ASC`,

	// 020_timers — "wait three days, then continue" as durable state.
	`CREATE TABLE IF NOT EXISTS timers (
		id         TEXT PRIMARY KEY,
		workspace  TEXT NOT NULL DEFAULT 'default',
		fire_at    DATETIME NOT NULL,
		kind       TEXT NOT NULL,
		agent_id   TEXT,
		loop       TEXT,
		payload    TEXT NOT NULL DEFAULT '{}',
		created_at DATETIME NOT NULL DEFAULT (datetime('now')),
		fired_at   DATETIME
	)`,
	`CREATE INDEX IF NOT EXISTS idx_timers_due ON timers(workspace, fired_at, fire_at)`,
	`CREATE INDEX IF NOT EXISTS idx_timers_loop ON timers(loop, fired_at)`,

	// 021_loop_steps — what a retry may skip because it already happened.
	`CREATE TABLE IF NOT EXISTS loop_steps (
		execution_id TEXT NOT NULL,
		loop         TEXT NOT NULL,
		name         TEXT NOT NULL,
		result       TEXT NOT NULL DEFAULT '',
		completed_at DATETIME NOT NULL DEFAULT (datetime('now')),
		PRIMARY KEY (execution_id, name)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_loop_steps_age ON loop_steps(completed_at)`,
	// The execution survives across attempts; the run id does not.
	`ALTER TABLE loop_state ADD COLUMN execution_id TEXT NOT NULL DEFAULT ''`,

	// 022_capabilities — what each subject may do, and what it has used.
	`CREATE TABLE IF NOT EXISTS capability_grants (
		subject    TEXT NOT NULL,
		capability TEXT NOT NULL,
		value      TEXT NOT NULL,
		granted_by TEXT NOT NULL DEFAULT 'operator',
		granted_at DATETIME NOT NULL DEFAULT (datetime('now')),
		expires_at DATETIME,
		PRIMARY KEY (subject, capability, value)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_grants_subject ON capability_grants(subject, capability)`,

	// Aggregated per day: a row per tool call would be a disk-fill bug.
	`CREATE TABLE IF NOT EXISTS capability_meter (
		subject    TEXT NOT NULL,
		capability TEXT NOT NULL,
		day        TEXT NOT NULL,
		allowed    INTEGER NOT NULL DEFAULT 0,
		refused    INTEGER NOT NULL DEFAULT 0,
		units      INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (subject, capability, day)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_meter_day ON capability_meter(day DESC)`,

	// 023_connectors — KARMAX owns integration credentials, not the connectors.
	`CREATE TABLE IF NOT EXISTS connector_credentials (
		connector     TEXT PRIMARY KEY,
		config        TEXT NOT NULL DEFAULT '{}',
		access_token  TEXT NOT NULL DEFAULT '',
		refresh_token TEXT NOT NULL DEFAULT '',
		expires_at    DATETIME,
		enabled       INTEGER NOT NULL DEFAULT 0,
		updated_at    DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	// 024_org — the org chart as data, so hiring is a config action.
	`CREATE TABLE IF NOT EXISTS org_members (
		org        TEXT NOT NULL,
		member     TEXT NOT NULL,
		name       TEXT NOT NULL DEFAULT '',
		department TEXT NOT NULL DEFAULT '',
		role       TEXT NOT NULL DEFAULT '',
		namespace  TEXT NOT NULL DEFAULT '',
		added_at   DATETIME NOT NULL DEFAULT (datetime('now')),
		PRIMARY KEY (org, member)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_org_members_dept ON org_members(org, department)`,

	`CREATE TABLE IF NOT EXISTS connector_cursors (
		connector  TEXT NOT NULL,
		source     TEXT NOT NULL,
		cursor     TEXT NOT NULL DEFAULT '',
		updated_at DATETIME NOT NULL DEFAULT (datetime('now')),
		PRIMARY KEY (connector, source)
	)`,

	// Every public post, kept whether it succeeded or was refused. This is the
	// record of what KARMAX said in the operator's name without being asked,
	// which is worth having in full: the rate limit reads it, and so does
	// anybody wondering what went out yesterday.
	`CREATE TABLE IF NOT EXISTS social_posts (
		id        INTEGER PRIMARY KEY AUTOINCREMENT,
		platform  TEXT NOT NULL,
		posted_at DATETIME NOT NULL DEFAULT (datetime('now')),
		status    TEXT NOT NULL,
		post_id   TEXT NOT NULL DEFAULT '',
		text      TEXT NOT NULL DEFAULT '',
		detail    TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_social_posts_when ON social_posts(platform, posted_at DESC)`,

	// What each model call cost. The gateway KARMAX ran on reported zero for
	// every usage field, so nothing here was measurable and a 28k-token routing
	// decision looked identical to a 3k one. Metered inference makes that a
	// billing problem rather than an aesthetic one.
	`CREATE TABLE IF NOT EXISTS model_usage (
		id             TEXT PRIMARY KEY,
		agent_id       TEXT NOT NULL,
		provider       TEXT NOT NULL DEFAULT '',
		model          TEXT NOT NULL DEFAULT '',
		kind           TEXT NOT NULL DEFAULT '',
		input_tokens   INTEGER NOT NULL DEFAULT 0,
		output_tokens  INTEGER NOT NULL DEFAULT 0,
		cache_read     INTEGER NOT NULL DEFAULT 0,
		cache_write    INTEGER NOT NULL DEFAULT 0,
		created_at     DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_model_usage_when ON model_usage(created_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_model_usage_agent ON model_usage(agent_id, created_at DESC)`,

	// A turn is a row, for the same reason a loop run is one.
	//
	// The bus advances its offset when an event is handed to the agent's
	// mailbox, not when the turn finishes — so a crash mid-turn lost the work
	// AND the event: the subscriber resumed past it and it was never redelivered.
	// Loops already survive this via loop_runs + a lease; turns had nothing.
	`CREATE TABLE IF NOT EXISTS agent_turns (
		id           TEXT PRIMARY KEY,
		agent_id     TEXT NOT NULL,
		event_id     TEXT NOT NULL,
		event_kind   TEXT NOT NULL DEFAULT '',
		event_json   TEXT NOT NULL DEFAULT '',
		status       TEXT NOT NULL DEFAULT 'running',
		attempt      INTEGER NOT NULL DEFAULT 1,
		started_at   DATETIME NOT NULL,
		finished_at  DATETIME,
		error        TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_agent_turns_status ON agent_turns(status, started_at)`,
	`CREATE INDEX IF NOT EXISTS idx_agent_turns_agent ON agent_turns(agent_id, started_at DESC)`,
	// One row per event: a redelivered event must resume its turn, not start a
	// second one alongside the first.
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_turns_event ON agent_turns(event_id)`,

	// Work handed to a copy of the agent. The parent link is the point: today
	// the only record of "who asked for this" is an in-memory map with a 6h TTL,
	// so a restart forgets which turn caused which background job.
	`CREATE TABLE IF NOT EXISTS subagent_runs (
		id          TEXT PRIMARY KEY,
		parent_id   TEXT NOT NULL,
		child_id    TEXT NOT NULL,
		task        TEXT NOT NULL,
		status      TEXT NOT NULL DEFAULT 'running',
		result      TEXT NOT NULL DEFAULT '',
		depth       INTEGER NOT NULL DEFAULT 1,
		started_at  DATETIME NOT NULL,
		finished_at DATETIME
	)`,

	// How far a comms channel has processed its source, so a restart resumes
	// instead of starting from "now". Without it, every message that arrived
	// while the daemon was down was simply never seen: the webhook POST failed
	// against a dead port, wacli exhausted its ~15s of retries, and nothing on
	// either side ever went looking again.
	`CREATE TABLE IF NOT EXISTS comms_cursors (
		channel_id      TEXT PRIMARY KEY,
		last_seen_at    DATETIME NOT NULL,
		last_message_id TEXT NOT NULL DEFAULT '',
		updated_at      DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	// 025_org — the organisational platform.
	//
	// A case is the thread of work an agent is on: one ticket, one onboarding,
	// one incident. Without it the workflows that make up an agent are
	// unrelated runs days apart, and the operator sees five robots rather than
	// one colleague. Everything else here hangs off it.
	`CREATE TABLE IF NOT EXISTS cases (
		id             TEXT PRIMARY KEY,
		org            TEXT NOT NULL DEFAULT '',
		agent          TEXT NOT NULL DEFAULT '',
		ckey           TEXT NOT NULL,
		title          TEXT NOT NULL DEFAULT '',
		state          TEXT NOT NULL DEFAULT 'open',
		namespace      TEXT NOT NULL DEFAULT '',
		thread_channel TEXT NOT NULL DEFAULT '',
		thread_ts      TEXT NOT NULL DEFAULT '',
		created_at     DATETIME NOT NULL DEFAULT (datetime('now')),
		updated_at     DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_cases_key ON cases(ckey)`,
	`CREATE INDEX IF NOT EXISTS idx_cases_agent ON cases(agent, state)`,

	`CREATE TABLE IF NOT EXISTS case_events (
		id         TEXT PRIMARY KEY,
		case_id    TEXT NOT NULL,
		kind       TEXT NOT NULL,
		payload    TEXT NOT NULL DEFAULT '',
		actor      TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_case_events_case ON case_events(case_id, created_at)`,

	// A run parked on something that has not happened yet. The row is what
	// makes "wait until the ticket is prioritised" survive a restart: the run
	// ends, and the event that matches revives it days later.
	`CREATE TABLE IF NOT EXISTS waiters (
		id           TEXT PRIMARY KEY,
		execution_id TEXT NOT NULL,
		loop         TEXT NOT NULL,
		step         TEXT NOT NULL,
		case_id      TEXT NOT NULL DEFAULT '',
		event_kind   TEXT NOT NULL,
		match_json   TEXT NOT NULL DEFAULT '{}',
		expires_at   DATETIME,
		created_at   DATETIME NOT NULL DEFAULT (datetime('now')),
		resolved_at  DATETIME,
		result_json  TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_waiters_pending ON waiters(event_kind, resolved_at)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_waiters_step ON waiters(execution_id, step)`,
	`CREATE INDEX IF NOT EXISTS idx_waiters_expiry ON waiters(expires_at, resolved_at)`,

	// A container is state the daemon does not hold. Recording the id is what
	// lets a restart reconcile what is still running instead of leaking it.
	`CREATE TABLE IF NOT EXISTS sandbox_runs (
		id           TEXT PRIMARY KEY,
		case_id      TEXT NOT NULL DEFAULT '',
		driver       TEXT NOT NULL DEFAULT '',
		container_id TEXT NOT NULL DEFAULT '',
		image        TEXT NOT NULL DEFAULT '',
		status       TEXT NOT NULL DEFAULT 'starting',
		repo         TEXT NOT NULL DEFAULT '',
		branch       TEXT NOT NULL DEFAULT '',
		task         TEXT NOT NULL DEFAULT '',
		exit_code    INTEGER NOT NULL DEFAULT 0,
		error        TEXT NOT NULL DEFAULT '',
		log_tail     TEXT NOT NULL DEFAULT '',
		started_at   DATETIME NOT NULL,
		finished_at  DATETIME
	)`,
	`CREATE INDEX IF NOT EXISTS idx_sandbox_status ON sandbox_runs(status, started_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_sandbox_case ON sandbox_runs(case_id, started_at DESC)`,

	// Who asked for what, and what was done about it. An agent acting inside a
	// company with real write access is answerable, and this table is the whole
	// of the answer.
	`CREATE TABLE IF NOT EXISTS audit_events (
		id         TEXT PRIMARY KEY,
		actor_kind TEXT NOT NULL DEFAULT '',
		actor_id   TEXT NOT NULL DEFAULT '',
		agent      TEXT NOT NULL DEFAULT '',
		case_id    TEXT NOT NULL DEFAULT '',
		recipe     TEXT NOT NULL DEFAULT '',
		step       TEXT NOT NULL DEFAULT '',
		verb       TEXT NOT NULL DEFAULT '',
		target     TEXT NOT NULL DEFAULT '',
		decision   TEXT NOT NULL DEFAULT '',
		detail     TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_audit_time ON audit_events(created_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_audit_actor ON audit_events(actor_id, created_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_audit_case ON audit_events(case_id, created_at DESC)`,

	// Slack user -> org member. An agent acting for an employee has to be able
	// to name that employee, or the audit trail says only "the agent did it".
	`CREATE TABLE IF NOT EXISTS directory (
		external_kind TEXT NOT NULL,
		external_id   TEXT NOT NULL,
		member        TEXT NOT NULL,
		org           TEXT NOT NULL DEFAULT '',
		name          TEXT NOT NULL DEFAULT '',
		updated_at    DATETIME NOT NULL DEFAULT (datetime('now')),
		PRIMARY KEY (external_kind, external_id)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_directory_member ON directory(member)`,

	`CREATE INDEX IF NOT EXISTS idx_subagent_parent ON subagent_runs(parent_id, started_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_subagent_status ON subagent_runs(status)`,

	// 026_console — the web console's own operators.
	//
	// Deliberately separate from `directory`: that table maps external
	// identities (a Slack user, a Jira reporter) onto an org member, and
	// nobody in it can necessarily sign in. These are accounts with a
	// password, and the set of people who may log into the console is not the
	// set of people the agent has ever seen in Slack.
	`CREATE TABLE IF NOT EXISTS console_users (
		member       TEXT PRIMARY KEY,
		name         TEXT NOT NULL,
		role         TEXT NOT NULL DEFAULT 'viewer',
		password_hash TEXT NOT NULL,
		created_at   DATETIME NOT NULL DEFAULT (datetime('now')),
		updated_at   DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,

	// Sessions are rows, not JWTs, so that logout actually revokes: a signed
	// token stays valid until it expires no matter what the server thinks.
	`CREATE TABLE IF NOT EXISTS console_sessions (
		token      TEXT PRIMARY KEY,
		member     TEXT NOT NULL,
		created_at DATETIME NOT NULL DEFAULT (datetime('now')),
		expires_at DATETIME NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_console_sessions_member ON console_sessions(member)`,

	// Roles for directory members who have no console login — the settings
	// screen lists everyone and lets an admin grant a role before they exist
	// as an account.
	`CREATE TABLE IF NOT EXISTS console_roles (
		member     TEXT PRIMARY KEY,
		role       TEXT NOT NULL,
		updated_at DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,

	// 027_proposal_attribution — one shared API token cannot tell two operators
	// apart, but the console has named humans, so record which one decided.
	// Added as a migration rather than in the CREATE above so existing installs
	// pick it up.
	`ALTER TABLE proposals ADD COLUMN decided_by TEXT`,

	// 028_per_member_credentials — a connector one employee at a time.
	//
	// connector_credentials is PRIMARY KEY (connector): one credential for the
	// whole install. That is right for a bot token and wrong for Google, where
	// the org registers ONE OAuth app and then every employee authorises their
	// own mailbox against it. Reading Priya's calendar with Quinn's token is
	// not a permissions bug to fix later, it is the wrong answer.
	`CREATE TABLE IF NOT EXISTS connector_user_credentials (
		connector     TEXT NOT NULL,
		member        TEXT NOT NULL,
		account       TEXT NOT NULL DEFAULT '',
		access_token  TEXT NOT NULL DEFAULT '',
		refresh_token TEXT NOT NULL DEFAULT '',
		scopes        TEXT NOT NULL DEFAULT '',
		expires_at    DATETIME,
		updated_at    DATETIME NOT NULL DEFAULT (datetime('now')),
		PRIMARY KEY (connector, member)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_cuc_connector ON connector_user_credentials(connector)`,

	// Pending OAuth authorisations. A row, not a signed cookie: the callback
	// arrives on a different request from a different browser tab, and the
	// state has to be single-use — deleted on redemption — or a leaked
	// redirect URL can be replayed.
	`CREATE TABLE IF NOT EXISTS oauth_states (
		state      TEXT PRIMARY KEY,
		connector  TEXT NOT NULL,
		member     TEXT NOT NULL,
		verifier   TEXT NOT NULL DEFAULT '',
		redirect   TEXT NOT NULL DEFAULT '',
		created_at DATETIME NOT NULL DEFAULT (datetime('now')),
		expires_at DATETIME NOT NULL
	)`,

	// 029_org_profile — who this org IS, as opposed to who is in it.
	//
	// org_members is the chart: names, departments, reporting. This is the
	// standing context an agent needs before it can answer anything usefully —
	// what the company does, what its products are called, how it refers to
	// things. Without it every agent starts each conversation knowing nothing
	// about the company it works for, and asks questions a new hire would only
	// ask once.
	`CREATE TABLE IF NOT EXISTS org_profile (
		org         TEXT PRIMARY KEY,
		name        TEXT NOT NULL DEFAULT '',
		domain      TEXT NOT NULL DEFAULT '',
		description TEXT NOT NULL DEFAULT '',
		timezone    TEXT NOT NULL DEFAULT '',
		context     TEXT NOT NULL DEFAULT '',
		updated_at  DATETIME NOT NULL DEFAULT (datetime('now')),
		updated_by  TEXT NOT NULL DEFAULT ''
	)`,

	// 030_connector_health — a status that survives a restart.
	//
	// It used to live in a map on the console server, which meant it started
	// empty and only ever filled if a human clicked. Every connector therefore
	// read "degraded — not checked yet" on a fresh boot, including ones that
	// were working perfectly. A status display that says "unknown" about
	// everything is not a status display.
	`CREATE TABLE IF NOT EXISTS connector_health (
		connector  TEXT PRIMARY KEY,
		status     TEXT NOT NULL,
		detail     TEXT NOT NULL DEFAULT '',
		checked_at DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,

	// 031_google_signin — sign in with the account you already have.
	//
	// An email on the console account is what a Google identity is matched
	// against. Deliberately NOT reusing `directory`: that table records every
	// external identity the agent has ever seen, and being visible in a Slack
	// channel must never be the same thing as being allowed to sign in.
	`ALTER TABLE console_users ADD COLUMN email TEXT NOT NULL DEFAULT ''`,
	`CREATE INDEX IF NOT EXISTS idx_console_users_email ON console_users(email)`,

	// An authorisation is started for a reason. The callback has to tell a
	// sign-in apart from an employee connecting their mailbox, or a link meant
	// for one could be redeemed as the other.
	`ALTER TABLE oauth_states ADD COLUMN purpose TEXT NOT NULL DEFAULT 'connect'`,

	// 032_webhooks — endpoints an operator can create without a restart.
	//
	// Config-file routes (webhooks.routes) are mounted once at boot on the
	// mux, which panics if the same pattern is registered twice — so they can
	// never be edited while running. These are dispatched from a lookup
	// instead, which is what lets one be created, re-secreted or deleted from
	// the console and take effect on the next delivery.
	`CREATE TABLE IF NOT EXISTS webhook_endpoints (
		id               TEXT PRIMARY KEY,
		slug             TEXT NOT NULL,
		name             TEXT NOT NULL DEFAULT '',
		description      TEXT NOT NULL DEFAULT '',
		secret           TEXT NOT NULL DEFAULT '',
		signature_header TEXT NOT NULL DEFAULT '',
		event_kind       TEXT NOT NULL,
		agent_id         TEXT NOT NULL DEFAULT '',
		enabled          INTEGER NOT NULL DEFAULT 1,
		created_at       DATETIME NOT NULL DEFAULT (datetime('now')),
		updated_at       DATETIME NOT NULL DEFAULT (datetime('now')),
		created_by       TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE UNIQUE INDEX IF NOT EXISTS idx_webhook_slug ON webhook_endpoints(slug)`,

	// What actually arrived. A webhook that silently does nothing is the most
	// common integration failure there is, and without a record the only
	// evidence is on the sender's side where the operator cannot see it.
	`CREATE TABLE IF NOT EXISTS webhook_deliveries (
		id          TEXT PRIMARY KEY,
		endpoint    TEXT NOT NULL,
		source      TEXT NOT NULL DEFAULT '',
		status      TEXT NOT NULL,
		detail      TEXT NOT NULL DEFAULT '',
		body_sample TEXT NOT NULL DEFAULT '',
		received_at DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_webhook_deliveries ON webhook_deliveries(endpoint, received_at)`,

	// 033_webhook_platform — which platform a created endpoint speaks.
	//
	// Empty means custom: the payload is published as it arrives. Set to
	// github/jira/youtrack, the delivery is verified in that platform's dialect
	// and normalised into a tracker event, so a recipe reads `summary` and
	// `url` instead of three vendors' JSON.
	`ALTER TABLE webhook_endpoints ADD COLUMN platform TEXT NOT NULL DEFAULT ''`,

	// One row per live conversation with a coding harness.
	//
	// The row is written BEFORE the process is spawned. A crash between spawn
	// and registration would otherwise leave a process nobody owns, and the
	// startup sweep has nothing to find it by.
	//
	// harness_session_id is the CLI's own uuid, and it is what makes a dead
	// session recoverable: the transcript outlives the process, so `--resume`
	// brings the context back rather than starting cold.
	`CREATE TABLE IF NOT EXISTS harness_sessions (
		key                TEXT PRIMARY KEY,
		harness_session_id TEXT NOT NULL,
		kind               TEXT NOT NULL DEFAULT '',
		model              TEXT NOT NULL DEFAULT '',
		pid                INTEGER NOT NULL DEFAULT 0,
		state              TEXT NOT NULL DEFAULT 'starting',
		workdir            TEXT NOT NULL DEFAULT '',
		started_at         DATETIME NOT NULL,
		last_activity_at   DATETIME NOT NULL,
		turns              INTEGER NOT NULL DEFAULT 0,
		cost_usd           REAL NOT NULL DEFAULT 0,
		input_tokens       INTEGER NOT NULL DEFAULT 0,
		output_tokens      INTEGER NOT NULL DEFAULT 0,
		cache_read         INTEGER NOT NULL DEFAULT 0,
		last_error         TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE INDEX IF NOT EXISTS idx_harness_sessions_state ON harness_sessions(state, last_activity_at)`,

	// Work the operator handed over and expects finished.
	//
	// An agent turn is one exchange: it answers, and whatever it did not finish
	// is gone the moment the turn ends. That is the right shape for a question
	// and the wrong one for "get this done", which outlives any turn, survives a
	// restart, and is not complete until somebody says so.
	//
	// next_action_at is what makes this a queue rather than a list: a task with
	// no time on it is due now, and one that just ran is due again after its
	// backoff. reported holds what the operator has already been told, so a task
	// that ticks twenty times without changing does not send twenty messages.
	`CREATE TABLE IF NOT EXISTS tasks (
		id             TEXT PRIMARY KEY,
		agent_id       TEXT NOT NULL DEFAULT '',
		title          TEXT NOT NULL DEFAULT '',
		goal           TEXT NOT NULL,
		status         TEXT NOT NULL DEFAULT 'open',
		session_key    TEXT NOT NULL DEFAULT '',
		workdir        TEXT NOT NULL DEFAULT '',
		channel_id     TEXT NOT NULL DEFAULT '',
		target         TEXT NOT NULL DEFAULT '',
		progress       TEXT NOT NULL DEFAULT '',
		reported       TEXT NOT NULL DEFAULT '',
		last_error     TEXT NOT NULL DEFAULT '',
		attempts       INTEGER NOT NULL DEFAULT 0,
		next_action_at DATETIME,
		created_at     DATETIME NOT NULL,
		updated_at     DATETIME NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_tasks_due ON tasks(status, next_action_at)`,
	`CREATE INDEX IF NOT EXISTS idx_tasks_agent ON tasks(agent_id, updated_at DESC)`,

	// A caller's own stable identity for a ClaudeCodeTool session — a LYZN
	// task id, say — mapped to the real CLI session uuid minted for it.
	//
	// The CLI accepts only a valid UUID as a session id, so a caller that
	// wants a resumable session keyed by something durable of its own cannot
	// hand that key to --session-id/--resume directly. This table is what
	// lets it anyway: claude_code.go mints the uuid, runs the CLI with it,
	// and writes the mapping here ONLY once the CLI has actually created that
	// session — never before the run, which is what let a task's very first
	// turn leave a mapping pointing at a session that had never existed.
	//
	// Not harness_sessions: that table tracks the OTHER coding-harness
	// mechanism in this codebase, the long-lived internal/harness.Supervisor
	// process (pid, state, turns, cost). This one is a plain lookup for the
	// one-shot `claude --print` path ClaudeCodeTool.run drives, and knows
	// nothing about a live process at all.
	`CREATE TABLE IF NOT EXISTS coding_session_keys (
		session_key  TEXT PRIMARY KEY,
		session_uuid TEXT NOT NULL,
		tool_type    TEXT NOT NULL DEFAULT '',
		created_at   DATETIME NOT NULL DEFAULT (datetime('now')),
		updated_at   DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,

	// Who has already been written to, so nobody is written to twice.
	//
	// The primary key is the whole point: it is campaign+target, so a second
	// attempt at the same person collides rather than sending. That makes
	// "never contact anyone twice" a property of the database instead of a
	// rule an agent is asked to follow — and the failure we are guarding
	// against is exactly an agent that did not follow it.
	`CREATE TABLE IF NOT EXISTS outreach_ledger (
		id          TEXT PRIMARY KEY,
		campaign    TEXT NOT NULL,
		channel     TEXT NOT NULL,
		target      TEXT NOT NULL,
		state       TEXT NOT NULL,
		detail      TEXT,
		created_at  DATETIME NOT NULL DEFAULT (datetime('now')),
		updated_at  DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_outreach_campaign ON outreach_ledger(campaign)`,

	// What reflex decided about each event, and the probabilities behind it.
	// Thresholds are model-version specific and can only be retuned against
	// real traffic, so the numbers are kept rather than just the outcome.
	`CREATE TABLE IF NOT EXISTS reflex_verdicts (
		event_id    TEXT PRIMARY KEY,
		event_kind  TEXT NOT NULL DEFAULT '',
		agent_id    TEXT NOT NULL DEFAULT '',
		action      TEXT NOT NULL,
		verdict     TEXT NOT NULL DEFAULT '',
		created_at  DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_reflex_action ON reflex_verdicts(action, created_at DESC)`,

	// 034_voice_spend — running spend per voice API key, by fingerprint.
	`CREATE TABLE IF NOT EXISTS voice_spend (
		key_fp      TEXT PRIMARY KEY,
		spent_usd   REAL NOT NULL DEFAULT 0,
		alerted     INTEGER NOT NULL DEFAULT 0,
		updated_at  DATETIME NOT NULL DEFAULT (datetime('now'))
	)`,

	// 035_requests — a request a turn could not finish continues as a task.
	// request_id names the request it continues (the turn journal's
	// event_id); context is the conversation the work needs, written once
	// into the task's brief rather than replayed every round.
	`ALTER TABLE tasks ADD COLUMN request_id TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE tasks ADD COLUMN context TEXT NOT NULL DEFAULT ''`,
	`CREATE INDEX IF NOT EXISTS idx_tasks_request ON tasks(request_id)`,

	// What was delivered to whom, so an answer reaches its requester once:
	// a row is claimed ('sending') before the send and marked 'sent' after.
	// A restart that finds one still sending looks at the chat before it
	// sends again. A task's result is written here in the same transaction
	// that records the round, so a result owed is never forgotten.
	`CREATE TABLE IF NOT EXISTS deliveries (
		delivery_key TEXT PRIMARY KEY,
		channel_id   TEXT NOT NULL DEFAULT '',
		target       TEXT NOT NULL DEFAULT '',
		content      TEXT NOT NULL DEFAULT '',
		file_path    TEXT NOT NULL DEFAULT '',
		status       TEXT NOT NULL DEFAULT 'sending',
		created_at   DATETIME NOT NULL,
		sent_at      DATETIME
	)`,

	// 036_loop_triggers — an event a loop was triggered by, owned from the
	// moment it is delivered. The bus moves past an event as soon as the
	// loop subscriber returns, and the run (and any queue it waits in) lived
	// only in memory, so a crash before the run ended lost the message. The
	// row is written before the subscriber returns and closed when the run
	// ends; a restart replays what is still open, with its payload.
	`CREATE TABLE IF NOT EXISTS loop_triggers (
		trigger_key  TEXT PRIMARY KEY,
		loop_name    TEXT NOT NULL,
		event_id     TEXT NOT NULL,
		conversation TEXT NOT NULL DEFAULT '',
		kind         TEXT NOT NULL DEFAULT '',
		payload      TEXT NOT NULL DEFAULT '',
		status       TEXT NOT NULL DEFAULT 'pending',
		owner        TEXT NOT NULL DEFAULT '',
		acted        INTEGER NOT NULL DEFAULT 0,
		attempts     INTEGER NOT NULL DEFAULT 0,
		created_at   DATETIME NOT NULL,
		updated_at   DATETIME NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_loop_triggers_status ON loop_triggers(status, created_at)`,

	// 037_attention — what is bound for the operator and has not reached
	// them yet, what did reach them and how they took it, and what that
	// taught. An item held for quiet hours or a digest is a row until the
	// digest that carries it is sent, so a restart neither loses it nor
	// sends it twice.
	`CREATE TABLE IF NOT EXISTS attention_items (
		id          TEXT PRIMARY KEY,
		level       TEXT NOT NULL,
		source      TEXT NOT NULL DEFAULT '',
		type        TEXT NOT NULL DEFAULT '',
		subjects    TEXT NOT NULL DEFAULT '',
		title       TEXT NOT NULL DEFAULT '',
		body        TEXT NOT NULL DEFAULT '',
		thread      TEXT NOT NULL DEFAULT '',
		needs_you   INTEGER NOT NULL DEFAULT 0,
		reason      TEXT NOT NULL DEFAULT '',
		status      TEXT NOT NULL DEFAULT 'held',
		flush_key   TEXT NOT NULL DEFAULT '',
		created_at  DATETIME NOT NULL,
		due_at      DATETIME
	)`,
	`CREATE INDEX IF NOT EXISTS idx_attention_items_status ON attention_items(status, due_at)`,
	`CREATE INDEX IF NOT EXISTS idx_attention_items_thread ON attention_items(thread, status)`,
	`CREATE TABLE IF NOT EXISTS attention_flushes (
		flush_key   TEXT PRIMARY KEY,
		content     TEXT NOT NULL DEFAULT '',
		week        TEXT NOT NULL DEFAULT '',
		status      TEXT NOT NULL DEFAULT 'pending',
		created_at  DATETIME NOT NULL,
		sent_at     DATETIME
	)`,
	`CREATE TABLE IF NOT EXISTS attention_pages (
		id          TEXT PRIMARY KEY,
		item_id     TEXT NOT NULL DEFAULT '',
		source      TEXT NOT NULL DEFAULT '',
		type        TEXT NOT NULL DEFAULT '',
		subjects    TEXT NOT NULL DEFAULT '',
		title       TEXT NOT NULL DEFAULT '',
		level       TEXT NOT NULL DEFAULT '',
		reason      TEXT NOT NULL DEFAULT '',
		sent_at     DATETIME NOT NULL,
		outcome     TEXT NOT NULL DEFAULT '',
		outcome_at  DATETIME
	)`,
	`CREATE INDEX IF NOT EXISTS idx_attention_pages_sent ON attention_pages(sent_at)`,
	`CREATE TABLE IF NOT EXISTS attention_prefs (
		id            TEXT PRIMARY KEY,
		explicit      INTEGER NOT NULL DEFAULT 0,
		source        TEXT NOT NULL DEFAULT '',
		type          TEXT NOT NULL DEFAULT '',
		subject_key   TEXT NOT NULL DEFAULT '',
		subject_value TEXT NOT NULL DEFAULT '',
		contains      TEXT NOT NULL DEFAULT '',
		level         TEXT NOT NULL DEFAULT '',
		score         REAL NOT NULL DEFAULT 0,
		evidence      INTEGER NOT NULL DEFAULT 0,
		note          TEXT NOT NULL DEFAULT '',
		created_at    DATETIME NOT NULL,
		last_seen     DATETIME NOT NULL,
		changed_at    DATETIME NOT NULL,
		removed_at    DATETIME
	)`,
	`CREATE TABLE IF NOT EXISTS attention_health (
		component   TEXT PRIMARY KEY,
		down_since  DATETIME NOT NULL,
		text        TEXT NOT NULL DEFAULT '',
		paged       INTEGER NOT NULL DEFAULT 0,
		item_id     TEXT NOT NULL DEFAULT ''
	)`,

	// 038_attention_asks — whether a page was about something a person sent,
	// which a reply would answer: only then is silence evidence. Its own
	// step, so a database that ran 037 as first written gains it.
	`ALTER TABLE attention_pages ADD COLUMN asks INTEGER NOT NULL DEFAULT 0`,

	// 039_attention_conditions — a standing condition (an alarm in one
	// account and region) that paged, claimed before the send so a flap
	// pages once; and whether an operator's "never tell me" was meant to
	// cover critical items too.
	`CREATE TABLE IF NOT EXISTS attention_conditions (
		condition_key TEXT PRIMARY KEY,
		item_id       TEXT NOT NULL DEFAULT '',
		paged_at      DATETIME NOT NULL,
		repeats       INTEGER NOT NULL DEFAULT 0
	)`,
	`ALTER TABLE attention_prefs ADD COLUMN covers_critical INTEGER NOT NULL DEFAULT 0`,

	// 040_devices — a paired phone and the token it was given. The token is
	// kept only as its SHA-256: a copy of the database is not a copy of a
	// phone's credential. revoked_at set means refused from then on.
	`CREATE TABLE IF NOT EXISTS devices (
		id           TEXT PRIMARY KEY,
		name         TEXT NOT NULL DEFAULT '',
		platform     TEXT NOT NULL DEFAULT '',
		token_hash   TEXT NOT NULL UNIQUE,
		created_at   DATETIME NOT NULL,
		last_seen_at DATETIME,
		revoked_at   DATETIME
	)`,
	// A one-time pairing code, also kept hashed. used_at set, or expires_at
	// past, and the code is worth nothing.
	`CREATE TABLE IF NOT EXISTS device_pair_codes (
		code_hash   TEXT PRIMARY KEY,
		name        TEXT NOT NULL DEFAULT '',
		created_at  DATETIME NOT NULL,
		expires_at  DATETIME NOT NULL,
		used_at     DATETIME,
		device_id   TEXT NOT NULL DEFAULT ''
	)`,
	// Which device a push token belongs to (so revoking the phone stops its
	// pushes), and when Expo last said the token is dead.
	`ALTER TABLE push_tokens ADD COLUMN device_id TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE push_tokens ADD COLUMN dead_at DATETIME`,

	// 041_locations — where the operator's phone has been: the latest point
	// and a bounded history (see PruneLocations). (device, at) is unique so a
	// batch the phone resends after a lost response is not stored twice.
	`CREATE TABLE IF NOT EXISTS locations (
		id          INTEGER PRIMARY KEY AUTOINCREMENT,
		device      TEXT NOT NULL DEFAULT '',
		lat         REAL NOT NULL,
		lon         REAL NOT NULL,
		accuracy_m  REAL NOT NULL DEFAULT 0,
		label       TEXT NOT NULL DEFAULT '',
		at          DATETIME NOT NULL,
		created_at  DATETIME NOT NULL,
		UNIQUE (device, at)
	)`,
	`CREATE INDEX IF NOT EXISTS idx_locations_at ON locations(at)`,

	// 042_device_scope — the hard-floor rule a proposal's raiser named, so a
	// paired phone can be kept from approving it; and which requests a paired
	// phone made, so revoking it can cancel the tasks they turned into. A
	// streamed chat's request is made by the runtime, so it is found by its
	// conversation id instead (request_id '' then).
	`ALTER TABLE proposals ADD COLUMN floor TEXT NOT NULL DEFAULT ''`,
	`CREATE TABLE IF NOT EXISTS device_requests (
		id              INTEGER PRIMARY KEY AUTOINCREMENT,
		device_id       TEXT NOT NULL,
		request_id      TEXT NOT NULL DEFAULT '',
		conversation_id TEXT NOT NULL DEFAULT '',
		created_at      DATETIME NOT NULL
	)`,
	`CREATE INDEX IF NOT EXISTS idx_device_requests_device ON device_requests(device_id)`,
	`CREATE INDEX IF NOT EXISTS idx_locations_device ON locations(device, at)`,

	// 043_device_pairing_v2 — a pairing carries a 256-bit secret in its QR
	// link (kept as its SHA-256) next to the typed code, so the phone can
	// check the daemon without the short code ever being guessable offline;
	// a primary device is the one whose location is "where the operator
	// is"; a contact a paired phone named is marked so it never overwrites
	// one from anywhere else.
	`ALTER TABLE device_pair_codes ADD COLUMN pair_id TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE device_pair_codes ADD COLUMN secret_hash TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE device_pair_codes ADD COLUMN make_primary INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE devices ADD COLUMN is_primary INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE contacts ADD COLUMN source TEXT NOT NULL DEFAULT 'operator'`,

	// 044_device_signed_high — the latest request timestamp the daemon has
	// accepted from each device, so a request accepted before a restart is
	// refused after it (the nonce cache is memory only).
	`ALTER TABLE devices ADD COLUMN last_signed_at INTEGER NOT NULL DEFAULT 0`,

	// 045_loop_trigger_execution — the execution a trigger's run began under,
	// so its retry, its replay and a run woken from a wait find their own
	// finished steps. loop_state holds one per loop, which another message's
	// run overwrites.
	`ALTER TABLE loop_triggers ADD COLUMN execution TEXT NOT NULL DEFAULT ''`,

	// 046_webhook_bodies — the event a webhook without a delivery id became, by
	// a hash of the request, on the routes where the same body again within a
	// minute is a resend. Rows older than that go as new ones come.
	`CREATE TABLE IF NOT EXISTS webhook_bodies (
		hash     TEXT PRIMARY KEY,
		event_id TEXT NOT NULL,
		at       DATETIME NOT NULL
	)`,

	// 047_loop_run_sent — what a loop run put in front of people, written
	// before each send, so that a run cut off after one is not started again.
	// NULL for a run that sent nothing, and for those of an older release.
	`ALTER TABLE loop_runs ADD COLUMN sent TEXT`,
}

// schema is the translated form of `migrations` for the backend in use, built
// once per Store.
func (s *Store) migrate() error {
	sch := buildSchema(migrations)
	for _, stmt := range migrations {
		out := s.d.DDL(stmt, sch)
		if strings.TrimSpace(out) == "" {
			continue
		}
		if _, err := s.db.Exec(out); err != nil {
			// The list is replayed on every boot. ADD COLUMN and, on MySQL,
			// CREATE INDEX have no IF NOT EXISTS to lean on, so the backend
			// saying "already there" is the expected outcome, not a failure.
			if s.d.Redundant(err) {
				continue
			}
			return fmt.Errorf("%s: %w", firstLine(out), err)
		}
	}
	return nil
}

func firstLine(stmt string) string {
	if i := strings.IndexByte(stmt, '\n'); i >= 0 {
		return strings.TrimSpace(stmt[:i])
	}
	return strings.TrimSpace(stmt)
}
