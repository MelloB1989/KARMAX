package memory

import (
	"time"
)

// RoleGitLoom marks a search result that came from the GitLoom memory layer
// rather than the local store. Its ID is a repo path, not a row id — which is
// still a valid handle for Forget, so a caller can act on it either way.
const RoleGitLoom = "gitloom"

type MemoryEntry struct {
	ID          string     `json:"id"`
	AgentID     string     `json:"agent_id"`
	Namespace   string     `json:"namespace"`
	Role        string     `json:"role"`
	Content     string     `json:"content"`
	Tags        []string   `json:"tags"`
	Category    string     `json:"category,omitempty"`
	Importance  int        `json:"importance,omitempty"` // 1=low, 2=medium, 3=high, 4=critical
	Pinned      bool       `json:"pinned,omitempty"`
	AccessCount int        `json:"access_count,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	// OccurredAt is when what the memory is about happened, when that differs
	// from when it was recorded. Zero means CreatedAt.
	OccurredAt time.Time `json:"occurred_at,omitempty"`
	// DayOnly says OccurredAt is a calendar day: noon UTC on it, as the store
	// holds one.
	DayOnly bool `json:"day_only,omitempty"`
	// Source is where the memory came from. Every writer sets it: see SourceOf,
	// SourceFrom and Internal. Without one it is the operator's only.
	Source Source `json:"source,omitzero"`
	// Cues are questions it answers, for the search. Without any they are made
	// from its tags and its first sentence.
	Cues []string `json:"cues,omitempty"`
	// Related are the memories this one is to be read with.
	Related []string `json:"related,omitempty"`
	// Supersedes is the one memory this one makes out of date, as a whole: a
	// search ranks that one lower from then on.
	Supersedes string `json:"supersedes,omitempty"`
	// Outdates is the fact Supersedes is about, as it was said there.
	Outdates string `json:"outdates,omitempty"`
	// EndsApart files a memory with an ExpiresAt in a document of its own,
	// where the store does end it (PathFor).
	EndsApart bool `json:"ends_apart,omitempty"`
	// ForGood takes the end off the document it is written to: it says for good
	// what was held until a date.
	ForGood bool `json:"for_good,omitempty"`
	// Person is the folder of the person the note is about (PeopleDir), set
	// when a note is saved with KARMAX_MEMORY_PEOPLE_DIRS on; empty files it
	// by its category and subject. Part is which file of the folder: profile,
	// personality, rules, facts or history (PersonPath).
	Person string `json:"person,omitempty"`
	Part   string `json:"part,omitempty"`
	// File is the document it goes to, whatever its category and subject say:
	// a merged note stays in the file of a note it replaces.
	File string `json:"file,omitempty"`
	// Record is what its writer said of it as a structured fact. It changes
	// nothing about the save: only the fact check reads it (factrecord.go).
	Record RecordHint `json:"record,omitzero"`

	// After is the outbox row of what takes a removed fact's place: the fact
	// stays in the store until that is seen there.
	After string `json:"after,omitempty"`
	// AfterAt and AfterSays are where that row puts its facts and their
	// hashes, by which the store is asked when the row is gone.
	AfterAt   string   `json:"after_at,omitempty"`
	AfterSays []string `json:"after_says,omitempty"`
	// Urgency is how soon the caller wants it in the store: urgencyNow for
	// what a person (or the agent, answering one) asks for now, urgencyLow
	// for a clean-up or a backfill; see priorityOf.
	Urgency string `json:"urgency,omitempty"`
	// NoteAt is, for a correction, the date the note it corrects is about, so
	// that it keeps it should the store no longer have the note when it goes.
	NoteAt time.Time `json:"note_at,omitzero"`

	// Meta is GitLoom's metadata line of the fact (see factMeta), for a fact
	// that moves from one document to another.
	Meta string `json:"meta,omitempty"`
	// Stood is where in its document a fact stood that a move brings back.
	Stood *Stood `json:"stood,omitempty"`
	// Whole says that it is in a document only as a fact of its own, and not
	// within the words of a longer one, which a merge may be about to remove.
	Whole bool `json:"whole,omitempty"`
	// Moved says that a move writes it, and Retag what an undo's removal does
	// to the tags of its document.
	Moved bool   `json:"moved,omitempty"`
	Retag *Retag `json:"retag,omitempty"`
	// Unmerge is what a merge brought to the document besides its words, which
	// the removal of the merged note takes out again.
	Unmerge *Unmerge `json:"unmerge,omitempty"`
	// MoveOf is which facts a move writes or removes here, and its other end.
	MoveOf *MoveOf `json:"move_of,omitempty"`
	// TagHashes are the tags a queued write gives a person's page, which are
	// kept when it is done and its words are not (store.DoneEntry).
	TagHashes []string `json:"tag_hashes,omitempty"`

	ends  time.Time // when the document it was read from ends
	path  string    // the document, when ID is the handle of a row of the outbox
	frees []string  // the names that say it is over, which go when it is held again
}

type SearchResult struct {
	Entry   MemoryEntry `json:"entry"`
	Score   float64     `json:"score"`
	Excerpt string      `json:"excerpt"`
	// AsOf is set on a copy handed out because the store could not be asked:
	// when it was last known to be so. The content says it too.
	AsOf time.Time `json:"as_of,omitzero"`

	past    bool     // it is only about what was
	related []string // the memories its related lines quote, one for each
}

type TreeNode struct {
	NodeID   string         `json:"node_id"`
	Title    string         `json:"title"`
	Summary  string         `json:"summary,omitempty"`
	Content  string         `json:"content,omitempty"`
	Metadata map[string]any `json:"metadata,omitempty"`
	Children []*TreeNode    `json:"children,omitempty"`
}
