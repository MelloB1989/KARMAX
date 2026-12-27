package ledger

import (
	"database/sql"
	"errors"
	"time"
)

// filesSchema: files people attach to what they write (internal/attach). The
// bytes are in a store; here is whose they are and what they belong to.
//
// of tells apart what has had the same id: a later session of the same name,
// a slot's next task. file_places are the folders fleetd made for sessions, to
// be removed when they close; file_grants the files of others that somebody
// who may open them named to a session.
const filesSchema = `
CREATE TABLE IF NOT EXISTS files (
  id TEXT PRIMARY KEY, owner TEXT NOT NULL, chat TEXT NOT NULL, of TEXT NOT NULL, name TEXT NOT NULL, size INTEGER NOT NULL,
  type TEXT NOT NULL, sha256 TEXT NOT NULL, key TEXT NOT NULL, state TEXT NOT NULL, at INTEGER NOT NULL, sent INTEGER NOT NULL DEFAULT 0);
CREATE INDEX IF NOT EXISTS files_chat ON files(chat, of, at);
CREATE TABLE IF NOT EXISTS file_places (
  chat TEXT NOT NULL, of TEXT NOT NULL, kind TEXT NOT NULL, user TEXT NOT NULL, task TEXT NOT NULL, dir TEXT NOT NULL, key TEXT NOT NULL,
  PRIMARY KEY (chat, of));
CREATE TABLE IF NOT EXISTS file_grants (chat TEXT NOT NULL, of TEXT NOT NULL, file TEXT NOT NULL, PRIMARY KEY (chat, of, file));
`

// A file's State.
const (
	FileNew   = "new"   // announced; its bytes are not known to be in the store
	FileReady = "ready" // the store has it, as announced
	FileGone  = "gone"  // never finished or never sent, and given up
)

// ErrNoFile is a file the ledger does not have.
var ErrNoFile = errors.New("no such file")

// File is one attached file.
type File struct {
	ID, Owner, Chat, Of string
	Name                string
	Size                int64
	Type, SHA256, Key   string
	State               string
	At                  time.Time
	Sent                bool // it went with a message
}

// FilePlace is where a session has its files. Kind is desk or agent; User the
// OS user of a desk's; Task an agent's; Key the hex sha256 of a desk session's key.
type FilePlace struct {
	Chat, Of, Kind, User, Task, Dir, Key string
}

const fileCols = `id, owner, chat, of, name, size, type, sha256, key, state, at, sent`

func scanFile(row interface{ Scan(...any) error }) (f File, err error) {
	var at int64
	err = row.Scan(&f.ID, &f.Owner, &f.Chat, &f.Of, &f.Name, &f.Size, &f.Type, &f.SHA256, &f.Key, &f.State, &at, &f.Sent)
	f.At = time.UnixMilli(at).UTC()
	return f, err
}

// AddFile files a new file.
func (db *DB) AddFile(f File) error {
	_, err := db.sql.Exec(`INSERT INTO files(`+fileCols+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		f.ID, f.Owner, f.Chat, f.Of, f.Name, f.Size, f.Type, f.SHA256, f.Key, f.State, f.At.UnixMilli(), f.Sent)
	return err
}

// File is one file.
func (db *DB) File(id string) (File, error) {
	f, err := scanFile(db.sql.QueryRow(`SELECT `+fileCols+` FROM files WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNoFile
	}
	return f, err
}

// FileIsReady says that the store has a file; one given up stays so.
func (db *DB) FileIsReady(id string) error {
	return one(db.sql.Exec(`UPDATE files SET state=? WHERE id=? AND state IN (?, ?)`, FileReady, id, FileNew, FileReady))
}

// SendFile binds a file to the chat whose message it goes with.
func (db *DB) SendFile(id, chat, of string) error {
	return one(db.sql.Exec(`UPDATE files SET chat=?, of=?, sent=1 WHERE id=? AND (chat='' OR chat=? AND of=?)`, chat, of, id, chat, of))
}

// UnsendFile has a file as it was before SendFile: f as it was read then.
func (db *DB) UnsendFile(f File) error {
	return one(db.sql.Exec(`UPDATE files SET chat=?, of=?, sent=0 WHERE id=?`, f.Chat, f.Of, f.ID))
}

func one(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return ErrNoFile
	}
	return nil
}

// Files are a chat's files that the store has, newest first; those named to it too.
func (db *DB) Files(chat, of string, limit int) (out []File, err error) {
	rows, err := db.sql.Query(`SELECT `+fileCols+` FROM files WHERE state=? AND (chat=? AND of=? OR id IN (SELECT file FROM file_grants WHERE chat=? AND of=?))
		ORDER BY at DESC, rowid DESC LIMIT ?`, FileReady, chat, of, chat, of, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		f, err := scanFile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// OpenFiles is how many files of a login are announced and not sent.
func (db *DB) OpenFiles(owner string) (n int, err error) {
	err = db.sql.QueryRow(`SELECT COUNT(*) FROM files WHERE owner=? COLLATE NOCASE AND sent=0 AND state<>?`, owner, FileGone).Scan(&n)
	return n, err
}

// DropUnsentFiles gives up the files announced before a time that went with no
// message. One that a message of a chat with an agent has did go: fleetd was
// stopped before it could say so.
func (db *DB) DropUnsentFiles(before time.Time) (int64, error) {
	const in = `FROM agent_chat_messages m WHERE m.files IS NOT NULL AND instr(m.files, files.id)>0`
	if _, err := db.sql.Exec(`UPDATE files SET sent=1, of='', chat=(SELECT m.chat `+in+` LIMIT 1) WHERE sent=0 AND state=? AND at<? AND EXISTS(SELECT 1 `+in+`)`,
		FileReady, before.UnixMilli()); err != nil {
		return 0, err
	}
	res, err := db.sql.Exec(`UPDATE files SET state=? WHERE sent=0 AND state<>? AND at<?`, FileGone, FileGone, before.UnixMilli())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// GrantFile lets a session have a file of another chat.
func (db *DB) GrantFile(chat, of, file string) error {
	_, err := db.sql.Exec(`INSERT OR IGNORE INTO file_grants(chat, of, file) VALUES(?,?,?)`, chat, of, file)
	return err
}

// FileGranted says a session may have a file of another chat.
func (db *DB) FileGranted(chat, of, file string) (there bool, err error) {
	err = db.sql.QueryRow(`SELECT EXISTS(SELECT 1 FROM file_grants WHERE chat=? AND of=? AND file=?)`, chat, of, file).Scan(&there)
	return there, err
}

// PutFilePlace keeps where a session has its files.
func (db *DB) PutFilePlace(p FilePlace) error {
	_, err := db.sql.Exec(`INSERT OR REPLACE INTO file_places(chat, of, kind, user, task, dir, key) VALUES(?,?,?,?,?,?,?)`,
		p.Chat, p.Of, p.Kind, p.User, p.Task, p.Dir, p.Key)
	return err
}

// FilePlaces are all of them.
func (db *DB) FilePlaces() (out []FilePlace, err error) {
	rows, err := db.sql.Query(`SELECT chat, of, kind, user, task, dir, key FROM file_places ORDER BY chat, of`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p FilePlace
		if err := rows.Scan(&p.Chat, &p.Of, &p.Kind, &p.User, &p.Task, &p.Dir, &p.Key); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// DropFilePlace forgets one, with what was named to its session.
func (db *DB) DropFilePlace(chat, of string) error {
	if _, err := db.sql.Exec(`DELETE FROM file_grants WHERE chat=? AND of=?`, chat, of); err != nil {
		return err
	}
	_, err := db.sql.Exec(`DELETE FROM file_places WHERE chat=? AND of=?`, chat, of)
	return err
}
