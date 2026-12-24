package store

// What each note of the find index came from: the ids the events of its
// messages may have (comms' InboundEventID), so that a deleted message takes
// out of the index the notes it was said in, by that link and not by equal
// words. Empty for a note with no such link.
var findLinkMigrations = []string{
	`ALTER TABLE memory_find_notes ADD COLUMN links TEXT NOT NULL DEFAULT ''`,
}

func init() { migrations = append(migrations, findLinkMigrations...) }
