package store

// An approval's yes and its doing, on the proposal itself. raised_hash is of the
// text as it was raised and agreed_hash of what was agreed to; run_action is
// what the operator wrote in place of the proposed action, "" for nothing.
// raised_by is the conversation that raised it, and raised_in whose that was.
var approvalMigrations = []string{
	`ALTER TABLE proposals ADD COLUMN raised_hash TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE proposals ADD COLUMN raised_by TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE proposals ADD COLUMN agreed_hash TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE proposals ADD COLUMN run_action TEXT`,
	`ALTER TABLE proposals ADD COLUMN run_state TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE proposals ADD COLUMN raised_in TEXT NOT NULL DEFAULT ''`,
}

func init() { migrations = append(migrations, approvalMigrations...) }
