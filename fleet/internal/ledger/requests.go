package ledger

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// requestsSchema: what people are asked. Each asked person has a notification with the key RequestKey(id) in their inbox;
// a row of requests is what those share: the choices, and the one answer.
const requestsSchema = `
CREATE TABLE IF NOT EXISTS requests (
  id INTEGER PRIMARY KEY AUTOINCREMENT, key TEXT NOT NULL, asker TEXT NOT NULL, project TEXT NOT NULL, role TEXT NOT NULL,
  topic TEXT NOT NULL, kind TEXT NOT NULL, title TEXT NOT NULL, body TEXT NOT NULL, link TEXT NOT NULL, choices TEXT NOT NULL,
  about TEXT NOT NULL, authority TEXT NOT NULL, urgent INTEGER NOT NULL, created INTEGER NOT NULL, deadline INTEGER NOT NULL,
  step INTEGER NOT NULL, next INTEGER NOT NULL, state TEXT NOT NULL, choice TEXT NOT NULL DEFAULT '', words TEXT NOT NULL DEFAULT '',
  by TEXT NOT NULL DEFAULT '', surface TEXT NOT NULL DEFAULT '', closed INTEGER NOT NULL DEFAULT 0, tell INTEGER NOT NULL DEFAULT 0,
  except_people TEXT NOT NULL DEFAULT '');
CREATE UNIQUE INDEX IF NOT EXISTS requests_key ON requests(key) WHERE key <> '';
CREATE INDEX IF NOT EXISTS requests_state ON requests(state);
CREATE TABLE IF NOT EXISTS request_people (
  request INTEGER NOT NULL, login TEXT NOT NULL, email TEXT NOT NULL, name TEXT NOT NULL, role TEXT NOT NULL, at INTEGER NOT NULL,
  chat TEXT NOT NULL, chat_key TEXT NOT NULL, token TEXT NOT NULL, due INTEGER NOT NULL, tries INTEGER NOT NULL DEFAULT 0,
  error TEXT NOT NULL DEFAULT '', PRIMARY KEY (request, login));
CREATE INDEX IF NOT EXISTS request_people_chat ON request_people(chat, due);
`

// States of a request.
const (
	RequestOpen      = "open"
	RequestAnswered  = "answered"
	RequestWithdrawn = "withdrawn"
	RequestExpired   = "expired"
	RequestTold      = "told" // it asks for no answer
)

// What a request's asker is still to be told.
const (
	TellEnd     = 1 // how it ended
	TellUnheard = 2 // it is open, or only told, and somebody or everybody was not reached
)

// Where a request stands in a person's chat.
const (
	ChatNone    = ""        // it does not go there
	ChatWaits   = "waits"   // it goes out when it is due
	ChatSent    = "sent"    // the chat has it
	ChatClosing = "closing" // the chat is to say that it is done
	ChatDone    = "done"    // nothing is left to do
)

// Contact is somebody of a project, and what they are asked about.
type Contact struct {
	Role     string   `json:"role"`
	Name     string   `json:"name,omitempty"`
	Login    string   `json:"login,omitempty"`
	GitHub   string   `json:"github,omitempty"`
	Email    string   `json:"email,omitempty"`
	AskAbout []string `json:"ask_about,omitempty"`
	Order    int      `json:"order,omitempty"`
}

// ID is what the ledger knows a contact by: their login, else their email.
func (c Contact) ID() string {
	if c.Login != "" {
		return strings.ToLower(c.Login)
	}
	return strings.ToLower(c.Email)
}

// RequestChoice is one answer that a request offers.
type RequestChoice struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	NeedsReason bool   `json:"needs_reason,omitempty"`
	Danger      bool   `json:"danger,omitempty"`
	Suggested   bool   `json:"suggested,omitempty"`
	Why         string `json:"why,omitempty"`
}

// RequestAbout is what a request is about.
type RequestAbout struct {
	Type    string `json:"type,omitempty"`
	Ref     string `json:"ref,omitempty"`
	Version string `json:"version,omitempty"`
}

// RequestAnswer is how a request ended.
type RequestAnswer struct {
	Choice, Words, By, Surface string
	At                         time.Time
}

// Request is one thing asked of people, or told them.
type Request struct {
	ID                                 int64
	Key, Asker, Project, Role, Topic   string
	Kind, Title, Body, Link, Authority string
	Choices                            []RequestChoice
	About                              RequestAbout
	Urgent                             bool
	Created, Deadline, Next            time.Time // Next: when more people are asked, zero for never
	Step                               int       // how often more people were asked
	State                              string
	Answer                             RequestAnswer
	Tell                               int  // what its asker is still to be told: TellEnd, TellUnheard or nothing
	Quiet                              bool // the inbox alone has it: no push. AddRequest reads it, and nothing keeps it
	People                             []RequestPerson
	Holds                              []string  // the plan tasks of its project that wait for the answer
	Production                         bool      // an urgent one about production: it is brought to mind at night too
	Remind, Reminded                   time.Time // when it is brought to mind next and was last, zero for never; AddRequest leaves both
	Reminds                            int       // how often on that day; below 0 for one of before there were reminders, until its first
	Changes                            bool      // it takes the place of an open one only, else ErrRequestOver. AddRequest reads it, and nothing keeps it
	Except                             []string  // logins or emails, in lower case, of those who are never asked
}

// RequestPerson is somebody who was asked.
type RequestPerson struct {
	Request            int64
	Login, Email, Name string // Login is their email where the fleet knows no login
	Role               string // as which contact they were asked, "" for by name
	At                 time.Time
	Chat, ChatKey      string
	Token              string // proves an answer from their chat
	Due                time.Time
	Tries              int
	Error              string
}

// Version changes with what a request says: its text, its choices, and what it is about.
func (r Request) Version() string {
	b, _ := json.Marshal([]any{r.Kind, r.Title, r.Body, r.Link, r.Authority, r.Choices, r.About})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

const requestKeys = "req:"

// keyWas is between the key that a replaced request had and its id: no key that is asked for has it.
const keyWas = "\n"

// KeyOf is the key a request was filed under, also when another has it now.
func (r Request) KeyOf() string {
	key, _, _ := strings.Cut(r.Key, keyWas)
	return key
}

// RequestKey is the key of a request's notifications.
func RequestKey(id int64) string { return fmt.Sprint(requestKeys, id) }

// RequestOf is the request that a notification's key names, 0 for none.
func RequestOf(key string) (id int64) {
	if rest, ok := strings.CutPrefix(key, requestKeys); ok {
		_, _ = fmt.Sscan(rest, &id)
	}
	return id
}

// ErrNoRequest is a request the ledger does not have.
var ErrNoRequest = errors.New("no such request")

// ErrRequestOver is a change of a request that ended meanwhile.
var ErrRequestOver = errors.New("this request is over")

func unixOr0(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func timeOr0(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(n, 0)
}

func (db *DB) inTx(f func(tx *sql.Tx) error) error {
	tx, err := db.sql.Begin()
	if err != nil {
		return err
	}
	if err := f(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// AddRequest files a request with the people asked and a notification for each, all or nothing. One whose key is there
// already is not filed again: its id, and false. With replaces, it takes the key of that one, which is withdrawn if it
// was not over, and is in no inbox then.
func (db *DB) AddRequest(r Request, replaces int64, class string, push time.Time) (id int64, added bool, err error) {
	choices, err := json.Marshal(r.Choices)
	if err != nil {
		return 0, false, err
	}
	about, err := json.Marshal(r.About)
	if err != nil {
		return 0, false, err
	}
	err = db.inTx(func(tx *sql.Tx) error {
		if replaces != 0 {
			if _, err := tx.Exec(`UPDATE requests SET key=key||?||id WHERE id=? AND key=?`, keyWas, replaces, r.Key); err != nil {
				return err
			}
			if closed, err := closeRequest(tx, replaces, RequestWithdrawn, RequestAnswer{}, false, r.Created); err != nil {
				return err
			} else if !closed && r.Changes {
				return ErrRequestOver
			} else if closed {
				if _, err := tx.Exec(`DELETE FROM notifications WHERE key=?`, RequestKey(replaces)); err != nil {
					return err
				}
			}
		}
		res, err := tx.Exec(`INSERT INTO requests(key, asker, project, role, topic, kind, title, body, link, choices, about, authority, urgent, created, deadline, step, next, state, tell, except_people, holds, production, remind)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,-1) ON CONFLICT(key) WHERE key <> '' DO NOTHING`, r.Key, r.Asker, r.Project, r.Role, r.Topic, r.Kind, r.Title, r.Body, r.Link,
			string(choices), string(about), r.Authority, r.Urgent, r.Created.Unix(), unixOr0(r.Deadline), r.Step, unixOr0(r.Next), r.State, r.Tell, strings.Join(r.Except, "\n"), strings.Join(r.Holds, "\n"), r.Production)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return tx.QueryRow(`SELECT id FROM requests WHERE key=?`, r.Key).Scan(&id)
		}
		if r.ID, err = res.LastInsertId(); err != nil {
			return err
		}
		id, added = r.ID, true
		return ask(tx, r, r.People, class, push)
	})
	if err != nil {
		return 0, false, err
	}
	if added {
		db.notes.fire()
	}
	return id, added, nil
}

// ask files people of a request and their notifications.
func ask(tx *sql.Tx, r Request, people []RequestPerson, class string, push time.Time) error {
	state := PushWaits
	if r.Quiet {
		state = PushNone
	}
	for _, p := range people {
		login := strings.ToLower(p.Login)
		res, err := tx.Exec(`INSERT INTO request_people(request, login, email, name, role, at, chat, chat_key, token, due, error) VALUES(?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`,
			r.ID, login, p.Email, p.Name, p.Role, p.At.Unix(), p.Chat, p.ChatKey, p.Token, unixOr0(p.Due), p.Error)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			if err != nil {
				return err
			}
			continue
		}
		if _, err := tx.Exec(`INSERT INTO notifications(login, kind, key, title, body, link, sender, at, push, due) VALUES(?,?,?,?,?,?,'',?,?,?)
			ON CONFLICT(login, key) WHERE key <> '' DO NOTHING`, login, class, RequestKey(r.ID), r.Title, r.Body, r.Link, p.At.Unix(), state, push.Unix()); err != nil {
			return err
		}
	}
	return nil
}

// AskMore asks more people of an open request that still stands at r.Step, and sets when the next are. A Tell of r's is written too.
func (db *DB) AskMore(r Request, people []RequestPerson, next time.Time, class string, push time.Time) (bool, error) {
	moved := false
	err := db.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE requests SET step=step+1, next=? WHERE id=? AND step=? AND state=?`, unixOr0(next), r.ID, r.Step, RequestOpen)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n == 0 {
			return err
		}
		if r.Tell != 0 {
			if _, err := tx.Exec(`UPDATE requests SET tell=? WHERE id=?`, r.Tell, r.ID); err != nil {
				return err
			}
		}
		moved = true
		return ask(tx, r, people, class, push)
	})
	if err != nil {
		return false, err
	}
	if moved {
		db.notes.fire()
	}
	return moved, nil
}

// OpenAsked are those whom the open requests were asked of as a role.
func (db *DB) OpenAsked(role string) ([]RequestPerson, error) {
	return db.requestPeople(`role=? AND request IN (SELECT id FROM requests WHERE state=?) ORDER BY request, rowid`, role, RequestOpen)
}

// TakeOff takes logins who were asked as a role off an open request, with what is unread of it in their inboxes and what
// their reminders have of it. Nothing tells them. With nobody left, the next people are asked at next.
func (db *DB) TakeOff(id int64, role string, logins []string, next time.Time) error {
	return db.inTx(func(tx *sql.Tx) error {
		for _, login := range logins {
			res, err := tx.Exec(`DELETE FROM request_people WHERE request=? AND login=? AND role=? AND EXISTS (SELECT 1 FROM requests WHERE id=? AND state=?)`, id, login, role, id, RequestOpen)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil {
				return err
			} else if n == 0 { // it ended meanwhile
				continue
			}
			if _, err := tx.Exec(`DELETE FROM notifications WHERE login=? AND key=? AND read IS NULL`, login, RequestKey(id)); err != nil {
				return err
			}
			if err := dropReminded(tx, id, login); err != nil {
				return err
			}
		}
		_, err := tx.Exec(`UPDATE requests SET next=? WHERE id=? AND state=? AND NOT EXISTS (SELECT 1 FROM request_people WHERE request=?)`, next.Unix(), id, RequestOpen, id)
		return err
	})
}

// HurryRequest lets the next people of an open request be asked now.
func (db *DB) HurryRequest(id int64, now time.Time) error {
	_, err := db.sql.Exec(`UPDATE requests SET next=? WHERE id=? AND state=? AND next>?`, now.Unix(), id, RequestOpen, now.Unix())
	return err
}

// CloseRequest ends a request once: false when it was over already. Everybody's notification of it is read, and the
// chats that have it, or may have it, are to say so. tell: whoever asked is still to be told.
func (db *DB) CloseRequest(id int64, state string, a RequestAnswer, tell bool, now time.Time) (bool, error) {
	closed := false
	err := db.inTx(func(tx *sql.Tx) (err error) {
		closed, err = closeRequest(tx, id, state, a, tell, now)
		return err
	})
	if err != nil {
		return false, err
	}
	if closed {
		db.notes.fire()
	}
	return closed, nil
}

func closeRequest(tx *sql.Tx, id int64, state string, a RequestAnswer, tell bool, now time.Time) (bool, error) {
	res, err := tx.Exec(`UPDATE requests SET state=?, choice=?, words=?, by=?, surface=?, closed=?, next=0, tell=? WHERE id=? AND state IN (?,?)`,
		state, a.Choice, a.Words, a.By, a.Surface, now.Unix(), tell, id, RequestOpen, RequestTold)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE request_people SET due=?, tries=0, chat=CASE WHEN chat_key NOT LIKE 'digest:%' AND (chat='sent' OR tries>0) THEN 'closing' ELSE 'done' END
		WHERE request=? AND chat IN ('waits','sent')`, now.Unix(), id); err != nil {
		return false, err
	}
	_, err = tx.Exec(`UPDATE notifications SET read=?, push=CASE push WHEN 'waits' THEN 'none' ELSE push END WHERE key=? AND read IS NULL`, now.Unix(), RequestKey(id))
	if err == nil {
		err = settleReminders(tx, id, now)
	}
	return err == nil, err
}

const requestCols = `id, key, asker, project, role, topic, kind, title, body, link, choices, about, authority, urgent, created, deadline, step, next, state, choice, words, by, surface, closed, tell, except_people, holds, production, MAX(COALESCE(remind,0),0), CASE WHEN remind IS NULL THEN -1 ELSE reminds END, reminded`

func (db *DB) requests(where string, args ...any) ([]Request, error) {
	rows, err := db.sql.Query(`SELECT `+requestCols+` FROM requests WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Request
	at := map[int64]int{}
	for rows.Next() {
		var r Request
		var choices, about, except, holds string
		var created, deadline, next, closed, remind, reminded int64
		if err := rows.Scan(&r.ID, &r.Key, &r.Asker, &r.Project, &r.Role, &r.Topic, &r.Kind, &r.Title, &r.Body, &r.Link, &choices, &about, &r.Authority, &r.Urgent,
			&created, &deadline, &r.Step, &next, &r.State, &r.Answer.Choice, &r.Answer.Words, &r.Answer.By, &r.Answer.Surface, &closed, &r.Tell, &except, &holds, &r.Production, &remind, &r.Reminds, &reminded); err != nil {
			return nil, err
		}
		if err := errors.Join(json.Unmarshal([]byte(choices), &r.Choices), json.Unmarshal([]byte(about), &r.About)); err != nil {
			return nil, fmt.Errorf("request %d: %w", r.ID, err)
		}
		r.Created, r.Deadline, r.Next, r.Answer.At = time.Unix(created, 0), timeOr0(deadline), timeOr0(next), timeOr0(closed)
		r.Remind, r.Reminded = timeOr0(remind), timeOr0(reminded)
		if holds != "" {
			r.Holds = strings.Split(holds, "\n")
		}
		if except != "" {
			r.Except = strings.Split(except, "\n")
		}
		at[r.ID] = len(out)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil || len(out) == 0 {
		return out, err
	}
	rows.Close() // before the next query: there may be one connection only
	people, err := db.requestPeople(`request IN (SELECT id FROM requests WHERE `+where+`) ORDER BY request, at, rowid`, args...)
	for _, p := range people {
		if i, ok := at[p.Request]; ok {
			out[i].People = append(out[i].People, p)
		}
	}
	return out, err
}

func (db *DB) requestPeople(where string, args ...any) ([]RequestPerson, error) {
	rows, err := db.sql.Query(`SELECT request, login, email, name, role, at, chat, chat_key, token, due, tries, error FROM request_people WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RequestPerson
	for rows.Next() {
		var p RequestPerson
		var at, due int64
		if err := rows.Scan(&p.Request, &p.Login, &p.Email, &p.Name, &p.Role, &at, &p.Chat, &p.ChatKey, &p.Token, &due, &p.Tries, &p.Error); err != nil {
			return nil, err
		}
		p.At, p.Due = time.Unix(at, 0), timeOr0(due)
		out = append(out, p)
	}
	return out, rows.Err()
}

// Request reads one.
func (db *DB) Request(id int64) (*Request, error) {
	l, err := db.requests(`id=?`, id)
	if err == nil && len(l) == 0 {
		err = ErrNoRequest
	}
	if err != nil {
		return nil, err
	}
	return &l[0], nil
}

// RequestByKey reads the one that was filed under a key.
func (db *DB) RequestByKey(key string) (*Request, error) {
	l, err := db.requests(`key=? AND key<>''`, key)
	if err == nil && len(l) == 0 {
		err = ErrNoRequest
	}
	if err != nil {
		return nil, err
	}
	return &l[0], nil
}

// RequestsByID reads several, by id.
func (db *DB) RequestsByID(ids []int64) (map[int64]Request, error) {
	out := map[int64]Request{}
	if len(ids) == 0 {
		return out, nil
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	l, err := db.requests(`id IN (SELECT value FROM json_each(?))`, string(b))
	for _, r := range l {
		out[r.ID] = r
	}
	return out, err
}

// RequestsClosed asks Requests for those that were answered, withdrawn or expired.
const RequestsClosed = "closed"

// Requests are those in a state, of a project and to a login, each unless it is "", the newest first; those below an
// id unless it is 0.
func (db *DB) Requests(state, project, login string, below int64, limit int) ([]Request, error) {
	return db.requests(`id IN (SELECT id FROM requests WHERE (?='' OR state=? OR ?='closed' AND state NOT IN ('open','told')) AND (?='' OR project=?)
		AND (?='' OR EXISTS (SELECT 1 FROM request_people p WHERE p.request=requests.id AND p.login=lower(?))) AND (?=0 OR id<?) ORDER BY id DESC LIMIT ?) ORDER BY id DESC`,
		state, state, state, project, project, login, login, below, below, limit)
}

// HasNotification says somebody has, or had, a notification with a key.
func (db *DB) HasNotification(key string) (ok bool, err error) {
	err = db.sql.QueryRow(`SELECT EXISTS (SELECT 1 FROM notifications WHERE key=?)`, key).Scan(&ok)
	return ok, err
}

// RequestItem is a login's notification of a request: its id, and when it came and was read. None is all zero.
func (db *DB) RequestItem(id int64, login string) (item int64, at, read time.Time, err error) {
	var a int64
	var r sql.NullInt64
	err = db.sql.QueryRow(`SELECT id, at, read FROM notifications WHERE login=lower(?) AND key=?`, login, RequestKey(id)).Scan(&item, &a, &r)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, at, read, nil
	}
	return item, timeOr0(a), fromUnix(r), err
}

// DueRequests are the open ones whose next people are to be asked by now, or whose deadline is past.
func (db *DB) DueRequests(now time.Time) ([]Request, error) {
	return db.requests(`state='open' AND (next>0 AND next<=? OR deadline>0 AND deadline<=?)`, now.Unix(), now.Unix())
}

// OpenRequestsKeyed are the open requests whose key begins with prefix, which has no wildcard of LIKE.
func (db *DB) OpenRequestsKeyed(prefix string) ([]Request, error) {
	return db.requests(`state=? AND key LIKE ?||'%'`, RequestOpen, prefix)
}

// UntoldRequests are those whose asker is still to be told something.
func (db *DB) UntoldRequests() ([]Request, error) { return db.requests(`tell<>0`) }

// RequestWasTold says a request's asker knows what (TellEnd, TellUnheard), unless there is something else to tell by now.
func (db *DB) RequestWasTold(id int64, what int) error {
	_, err := db.sql.Exec(`UPDATE requests SET tell=0 WHERE id=? AND tell=?`, id, what)
	return err
}

// RequestUnheard has the asker of a request told that somebody was not reached, unless it is over.
func (db *DB) RequestUnheard(id int64) error {
	_, err := db.sql.Exec(`UPDATE requests SET tell=? WHERE id=? AND state IN (?,?)`, TellUnheard, id, RequestOpen, RequestTold)
	return err
}

// DueChats are what is to go to people's chats by now, what is due longest first: one that hangs is due later after each
// try, and holds up nobody. Of what is due at the same time, as after a night, who is blocked comes first.
func (db *DB) DueChats(now time.Time) ([]RequestPerson, error) {
	return db.requestPeople(`chat IN ('waits','closing') AND due<=? ORDER BY due, (SELECT kind FROM requests WHERE id=request)='blocked' DESC, request, rowid`, now.Unix())
}

// SetChat writes where p stands in the chat, unless that moved since it was read.
func (db *DB) SetChat(p RequestPerson, was string) (bool, error) {
	return db.changed(`UPDATE request_people SET chat=?, chat_key=?, due=?, tries=?, error=? WHERE request=? AND login=? AND chat=?`,
		p.Chat, p.ChatKey, unixOr0(p.Due), p.Tries, p.Error, p.Request, p.Login, was)
}

// ProjectPeople is what a project's lead starts with: whom it may ask, and its brief.
type ProjectPeople struct {
	Contacts []Contact
	Brief    string
	New      int // not 0 when the contacts changed and the lead does not know it
}

// AddProject writes a new project with its contacts and brief, all or nothing.
func (db *DB) AddProject(p Project, l []Contact, brief string) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return db.inTx(func(tx *sql.Tx) error {
		if err := putProject(tx, p); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE projects SET contacts=?, brief=? WHERE id=?`, string(b), brief, p.ID)
		return err
	})
}

// SetContacts writes a project's contacts, and that its lead is to hear of them when they are others.
func (db *DB) SetContacts(project string, l []Contact, now time.Time) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	ok, err := db.changed(`UPDATE projects SET contacts_new=CASE WHEN COALESCE(contacts,'[]')=? THEN contacts_new ELSE COALESCE(contacts_new,0)+1 END,
		contacts=?, updated=? WHERE id=?`, string(b), string(b), now.Unix(), project)
	if err == nil && !ok {
		err = ErrNoProject
	}
	return err
}

// ContactsHeard says a project's lead knows its contacts as they were read with people, unless they changed again.
func (db *DB) ContactsHeard(project string, people ProjectPeople) error {
	_, err := db.sql.Exec(`UPDATE projects SET contacts_new=0 WHERE id=? AND contacts_new=?`, project, people.New)
	return err
}

// ProjectPeople reads a project's contacts and brief.
func (db *DB) ProjectPeople(project string) (out ProjectPeople, err error) {
	var s string
	err = db.sql.QueryRow(`SELECT COALESCE(contacts,''), COALESCE(brief,''), COALESCE(contacts_new,0) FROM projects WHERE id=?`, project).Scan(&s, &out.Brief, &out.New)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrNoProject
	}
	if err != nil || s == "" {
		return out, err
	}
	return out, json.Unmarshal([]byte(s), &out.Contacts)
}

// withdrawRequests ends what a project that closes still asks people. An extension's requests are the extension's to end.
func withdrawRequests(tx *sql.Tx, project string, now time.Time) (bool, error) {
	rows, err := tx.Query(`SELECT id FROM requests WHERE project=? AND state=? AND key NOT LIKE 'x:%'`, project, RequestOpen)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return false, err
		}
		ids = append(ids, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	for _, id := range ids {
		if _, err := closeRequest(tx, id, RequestWithdrawn, RequestAnswer{}, true, now); err != nil {
			return false, err
		}
	}
	return len(ids) > 0, nil
}
