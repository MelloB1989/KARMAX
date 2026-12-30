// Package devpods is the client's side of devpods (docs/DEVPODS.md): chats
// that run in a temporary container of their own, with their owner's
// short-lived access handed over from the owner's machine when it is needed.
package devpods

import "time"

// The routes, each after "/v1/chat/sessions/{id}", for the chat's owner alone.
const (
	// PathAccess: GET is Access, PUT an Offer, DELETE wipes what the devpod
	// has now, POST + "/{ask}" answers one request (Answer).
	PathAccess = "/access"
	// PathBackup: GET is the chat's session and unpushed work as a .tar.gz,
	// PUT makes a new devpod from one when the last is gone.
	PathBackup = "/backup"
)

// PathList: GET is List, for operators. DELETE + "/{chat}" ends a chat's
// devpod: the chat goes on when its owner gives back the backup.
const PathList = "/v1/devpods"

// Events of a chat's stream when it is opened with ?access=1, which is what
// makes a client the one that is asked.
const (
	EventAccess       = "access"        // Ask
	EventAccessOver   = "access_over"   // Over: take the question away
	EventAccessShared = "access_shared" // InUse: this chat uses what another chat of the person was given
	EventBackup       = "backup"        // Backup: there is a new one to fetch
)

const (
	AskWait    = 120 * time.Second // a request waits this long for its answer
	MostHeld   = time.Hour         // the longest that a value is used
	WipeAfter  = 10 * time.Minute  // the last client left: the devpod wipes what it has
	MostBackup = 200 << 20         // bytes
)

// The kinds of access that are built in, and the names of their values.
const (
	GitHub = "github" // token
	AWS    = "aws"    // access_key_id, secret_access_key, session_token; Expires is required
	// token; Expires is required. It has no name: Offered.Set says what the token
	// opens, a key of GoogleServices for each service with the value "read",
	// one at least ({"drive": "read", "mail": "read"}).
	Google = "google"
)

// Offer is what the person allows for this chat. What is not in it is refused
// in the devpod at once, without asking. It holds until the client's stream ends.
type Offer struct {
	Access []Offered `json:"access"`
}

// Offered is one thing that may be asked for. Name tells apart several of a
// kind (an AWS profile), and is "" for a kind that has one. Ask says that a
// person must say yes to it at the keyboard. Set is what the devpod may know of
// it without asking, as an AWS profile's region: never a secret.
type Offered struct {
	Kind string            `json:"kind"`
	Name string            `json:"name,omitempty"`
	Ask  bool              `json:"ask,omitempty"`
	Set  map[string]string `json:"set,omitempty"`
}

// Ask is one request of a devpod's.
type Ask struct {
	ID    string            `json:"id"`
	Kind  string            `json:"kind"`
	Name  string            `json:"name,omitempty"`
	Ask   bool              `json:"ask,omitempty"` // as offered
	Time  time.Time         `json:"time"`
	Until time.Time         `json:"until"`         // no answer is taken after it
	Set   map[string]string `json:"set,omitempty"` // as offered
}

// Answer has the values, or Refuse with the reason that the model is told.
type Answer struct {
	Refuse  string            `json:"refuse,omitempty"`
	Values  map[string]string `json:"values,omitempty"`
	Expires *time.Time        `json:"expires,omitempty"`
	// Opens, for google, is the services that the token opens when it is not all
	// that were offered: the person did not tick the others. Names, never a value.
	Opens []string `json:"opens,omitempty"`
}

// Over is a request that waits no more.
type Over struct {
	ID  string `json:"id"`
	How string `json:"how"`
}

// InUse is access that a chat uses without a question, as another chat of the
// same person was given it. What was offered with Ask is never shared.
type InUse struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

// Over.How, and Record.How.
const (
	Answered = "answered"
	Refused  = "refused"
	Late     = "late"
	Gone     = "gone"    // the devpod asks no more
	Ordered  = "ordered" // a wipe that the devpod has not confirmed yet
	Wiped    = "wiped"   // the devpod has confirmed it
	Ended    = "ended"   // of a Record alone: an admin, who is its Login, ended the devpod
	Shared   = "shared"  // of a Record alone: it was in the devpod already, for another chat of the person
)

// Access is what a chat may have, is asking for and had. No value is in it.
type Access struct {
	Client bool     `json:"client"` // one that can be asked is connected
	Offer  Offer    `json:"offer"`
	Open   []Ask    `json:"open"`
	Record []Record `json:"record"` // the newest first, at most 200
}

// Record is one request and what became of it.
type Record struct {
	Time   time.Time  `json:"time"`
	Login  string     `json:"login"`
	Device string     `json:"device,omitempty"` // that answered
	Kind   string     `json:"kind,omitempty"`
	Name   string     `json:"name,omitempty"`
	How    string     `json:"how"`
	Until  *time.Time `json:"until,omitempty"`
}

// Backup names a backup; Sum is its ETag.
type Backup struct {
	Sum  string    `json:"sum"`
	Time time.Time `json:"time"`
}

// State is a session's "devpod", in the list, on its own and in the stream's status.
type State struct {
	State string `json:"state"`
	// Backup, when it is gone, is the sum of the newest there was, "" for none.
	Backup string `json:"backup,omitempty"`
}

const (
	None     = "none"     // the first message makes it
	Starting = "starting" // its machine is woken, or it is made
	Running  = "running"
	Lost     = "gone" // destroyed: PUT the backup, or send with fresh
)

// List is every devpod there is.
type List struct {
	Devpods []Devpod `json:"devpods"`
	Waiting int      `json:"waiting"` // people in the queue
}

// Devpod is one person's, with all their chats that are open.
type Devpod struct {
	Owner   string    `json:"owner"`
	Chats   int       `json:"chats"` // of the owner's, in it or on their way in
	State   string    `json:"state"`
	Account string    `json:"account"`       // the fleet's account it runs on
	Use     *float64  `json:"use,omitempty"` // of that account's nearest limit, in percent; left out when it is not known
	Since   time.Time `json:"since"`
	Last    time.Time `json:"last"`
}
