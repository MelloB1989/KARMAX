package ledger

import (
	"cmp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// projectNotesSchema: what a project's lead and agents may look up again. fleetd files them itself, and nothing deletes
// them: they stay when the project is closed.
const projectNotesSchema = `
CREATE TABLE IF NOT EXISTS project_notes (
  id INTEGER PRIMARY KEY AUTOINCREMENT, project TEXT NOT NULL, kind TEXT NOT NULL, ref TEXT NOT NULL,
  text TEXT NOT NULL, by TEXT NOT NULL, at INTEGER NOT NULL, UNIQUE (project, kind, ref));
`

// Kinds of project notes.
const (
	NoteStep     = "step"     // a finished piece of work
	NoteDecision = "decision" // an approval of the project's, decided
	NoteAnswer   = "answer"   // a question under the project, answered
	NoteFact     = "fact"     // what the lead found worth keeping at a step's end
)

// ProjectNote is one of them. By is who said it, as fleetd knows it; Ref is what it is about, once per kind.
type ProjectNote struct {
	ID      int64     `json:"id"`
	Project string    `json:"project"`
	Kind    string    `json:"kind"`
	Ref     string    `json:"ref"`
	Text    string    `json:"text"`
	By      string    `json:"by"`
	At      time.Time `json:"at"`
}

// PutProjectNote files a note; a later one of the same kind and ref takes its place.
func (db *DB) PutProjectNote(n ProjectNote) error {
	_, err := db.sql.Exec(`INSERT INTO project_notes(project, kind, ref, text, by, at) VALUES(?,?,?,?,?,?)
		ON CONFLICT(project, kind, ref) DO UPDATE SET text=excluded.text, by=excluded.by, at=excluded.at`,
		n.Project, n.Kind, n.Ref, n.Text, n.By, n.At.Unix())
	return err
}

// notesSearched is how many of a project's notes a search looks at, the newest first.
const notesSearched = 5000

// ProjectNotes are a project's notes, the newest first.
func (db *DB) ProjectNotes(project string, limit int) ([]ProjectNote, error) {
	rows, err := db.sql.Query(`SELECT id, project, kind, ref, text, by, at FROM project_notes WHERE project=? ORDER BY at DESC, id DESC LIMIT ?`, project, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProjectNote
	for rows.Next() {
		var n ProjectNote
		var at int64
		if err := rows.Scan(&n.ID, &n.Project, &n.Kind, &n.Ref, &n.Text, &n.By, &at); err != nil {
			return nil, err
		}
		n.At = time.Unix(at, 0)
		out = append(out, n)
	}
	return out, rows.Err()
}

// SearchProjectNotes are the notes of one project that share at least least words with query, the best first: a word
// that few notes have counts for more.
func (db *DB) SearchProjectNotes(project, query string, least, limit int) ([]ProjectNote, error) {
	want := noteWords(query)
	if project == "" || len(want) == 0 {
		return nil, nil
	}
	all, err := db.ProjectNotes(project, notesSearched)
	if err != nil {
		return nil, err
	}
	type hit struct {
		n     ProjectNote
		words []string
		score float64
	}
	var hits []hit
	in := map[string]int{}
	for _, n := range all {
		h := hit{n: n}
		for w := range noteWords(n.Text + " " + n.Ref) {
			if want[w] {
				h.words = append(h.words, w)
				in[w]++
			}
		}
		if len(h.words) >= max(least, 1) {
			hits = append(hits, h)
		}
	}
	for i := range hits {
		for _, w := range hits[i].words {
			hits[i].score += 1 / float64(in[w])
		}
	}
	slices.SortStableFunc(hits, func(a, b hit) int { return cmp.Compare(b.score, a.score) })
	var out []ProjectNote
	for _, h := range hits[:min(limit, len(hits))] {
		out = append(out, h.n)
	}
	return out, nil
}

// noteWords are the words of a text that a search goes by: three letters or more, without the commonest.
func noteWords(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		if len([]rune(w)) >= 3 && !commonWords[w] {
			out[w] = true
		}
	}
	return out
}

var commonWords = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields("the and for with from that this was are not has have had its which what who how when where why did does can will you your our their they them into but all any out one") {
		out[w] = true
	}
	return out
}()
