package fleetapi

import "time"

// A chat of a profile with pod: true runs in a container of its own, a pod
// (docs/FLEET-PODS.md). All of these are for the login that owns the chat
// alone: an admin and a group that reads other people's chats are refused.
const (
	// PathChatAccess, after PathChat + "/{id}": GET is ChatAccess, PUT says
	// what this client can hand over (ChatAccessOffer), DELETE wipes what the
	// pod has now. POST + "/{ask}" answers one request (ChatAccessAnswer).
	PathChatAccess = "/access"
	// PathChatBackup, after PathChat + "/{id}": GET is the chat's session and
	// unpushed work as a .tar.gz, PUT gives it back to a chat whose pod is gone.
	PathChatBackup = "/backup"
)

// Events of the stream when it is opened with ?access=1, which is what makes a
// client the one that is asked.
const (
	EventAccess     = "access"      // ChatAccessAsk
	EventAccessOver = "access_over" // ChatAccessOver: take the question away
	EventBackup     = "backup"      // ChatBackup: there is a new one to fetch
)

// Kinds of access.
const (
	AccessGH  = "gh"
	AccessAWS = "aws"
)

const (
	ChatAccessWait = 120              // seconds a request waits for its answer
	ChatAccessMost = time.Hour        // the longest that fleetd lets a value be used
	ChatAccessGone = 10 * time.Minute // after the last client left, the pod wipes what it has
	ChatBackupMost = 200 << 20        // bytes of a backup
)

// ChatAccessOffer is what a client's person allows for this chat. What is not
// in it is refused in the pod at once, without asking. It holds until the client's
// stream ends; the last one sent counts.
type ChatAccessOffer struct {
	GH  bool             `json:"gh"`
	AWS []ChatAWSProfile `json:"aws"`
}

// ChatAWSProfile is a profile by its name on the person's machine. Ask says
// that a person must say yes to it at the keyboard (production).
type ChatAWSProfile struct {
	Name   string `json:"name"`
	Region string `json:"region,omitempty"`
	Ask    bool   `json:"ask,omitempty"`
}

// ChatAccessAsk is one request of the pod's. Profile is for aws.
type ChatAccessAsk struct {
	ID      string    `json:"id"`
	Kind    string    `json:"kind"`
	Profile string    `json:"profile,omitempty"`
	Ask     bool      `json:"ask,omitempty"` // as offered: a person has to say yes
	Time    time.Time `json:"time"`
	Until   time.Time `json:"until"` // no answer is taken after it
}

// ChatAccessOver is a request that waits no more: answered, refused, late or gone.
type ChatAccessOver struct {
	ID  string `json:"id"`
	How string `json:"how"`
}

const (
	AccessAnswered = "answered"
	AccessRefused  = "refused"
	AccessLate     = "late"
	AccessGone     = "gone" // the pod asks no more
)

// ChatAccessAnswer has the values, or Refuse with the reason that the model is told.
type ChatAccessAnswer struct {
	Refuse string      `json:"refuse,omitempty"`
	GH     *ChatGHKey  `json:"gh,omitempty"`
	AWS    *ChatAWSKey `json:"aws,omitempty"`
}

type ChatGHKey struct {
	Token string `json:"token"`
}

// ChatAWSKey is a temporary key: without a session token and an expiry in the future it is refused.
type ChatAWSKey struct {
	AccessKeyID     string    `json:"access_key_id"`
	SecretAccessKey string    `json:"secret_access_key"`
	SessionToken    string    `json:"session_token"`
	Expires         time.Time `json:"expires"`
}

// ChatAccess is what a chat may have, has and had. No value is in it.
type ChatAccess struct {
	Client bool               `json:"client"` // one that can be asked is connected
	Offer  ChatAccessOffer    `json:"offer"`
	Open   []ChatAccessAsk    `json:"open"`
	Record []ChatAccessRecord `json:"record"` // the newest first, at most 200
}

// ChatAccessRecord is one request and what became of it.
type ChatAccessRecord struct {
	Time    time.Time  `json:"time"`
	Login   string     `json:"login"`
	Device  string     `json:"device,omitempty"` // that answered
	Kind    string     `json:"kind"`
	Profile string     `json:"profile,omitempty"`
	How     string     `json:"how"` // as in ChatAccessOver, or "wiped"
	Until   *time.Time `json:"until,omitempty"`
}

// ChatBackup names a backup: Sum is its ETag.
type ChatBackup struct {
	Sum  string    `json:"sum"`
	Time time.Time `json:"time"`
}

// ChatPod is ChatSession.Pod.
type ChatPod struct {
	State string `json:"state"`
}

const (
	PodNone     = "none"     // not made yet
	PodStarting = "starting" // its machine is woken, or it starts
	PodRunning  = "running"
	PodStopped  = "stopped" // its files are there; the next message starts it
	PodGone     = "gone"    // its files are not: PUT the backup, or send with fresh
)
