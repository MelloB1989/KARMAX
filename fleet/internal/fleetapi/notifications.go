package fleetapi

import "time"

// Notifications (docs/FLEET-ACCESS.md): each route is about the caller's own, but the one that sends.
const (
	PathNotifyDevices  = "/v1/devices"                   // GET: []NotifyDevice; POST NotifyRegister: NotifyDevice; DELETE NotifyForget, or {id}
	PathNotifications  = "/v1/notifications"             // GET [?before=<id>&wait=50s]: Inbox, with an ETag, held as the approvals' board is
	PathNotifyRead     = PathNotifications + "/read"     // POST NotifyRead: Inbox
	PathNotifySettings = PathNotifications + "/settings" // GET, PUT: NotifySettings
	PathNotifySend     = PathNotifications + "/send"     // POST NotifySend: NotifyResult
)

// Kinds of notifications: each can be switched off by its receiver.
const (
	NotifyMessage  = "message"  // somebody, or the assistant, sent it
	NotifyApproval = "approval" // an approval waits for them
	NotifyQuestion = "question" // an agent or a session asks them something
	NotifyAnswer   = "answer"   // a chat of theirs has answered while they were away
	NotifyChange   = "change"   // something of theirs changed its state
)

// NotifyKinds are all of them.
var NotifyKinds = []string{NotifyMessage, NotifyApproval, NotifyQuestion, NotifyAnswer, NotifyChange,
	RequestUAT, RequestReview, RequestBlocked, RequestUpdate, RequestDeploy, RequestLive}

// NotifyRegister is a device that is to get the caller's notifications. The same token again is the same device, seen again.
type NotifyRegister struct {
	Token    string `json:"token"`    // Expo's push token
	Platform string `json:"platform"` // ios, android
	Version  string `json:"version,omitempty"`
	// Mark, 1 to 64 letters or digits, is the phone's for this fleetd: every push to the device carries it as data.mark,
	// so that a phone with several hosts can tell which one sent it. It gives no right.
	Mark string `json:"mark,omitempty"`
}

// NotifyForget is a push token that nobody is to be told at any more.
type NotifyForget struct {
	Token string `json:"token"`
}

// NotifyDevice is one of the caller's devices.
type NotifyDevice struct {
	ID       string    `json:"id"`
	Platform string    `json:"platform"`
	Version  string    `json:"version,omitempty"`
	Added    time.Time `json:"added"`
	Seen     time.Time `json:"seen"`
	Mark     string    `json:"mark,omitempty"` // the registration's answer alone repeats it: this fleetd puts it in pushes
}

// Inbox is the caller's notifications of the last 30 days, the newest first.
type Inbox struct {
	Unread int            `json:"unread"`
	Items  []Notification `json:"items"`
	// More: older ones are there; ask with before=<the last id>.
	More bool `json:"more,omitempty"`
}

// Notification is one of the inbox.
type Notification struct {
	ID           int64     `json:"id"`
	Kind         string    `json:"kind"`
	Title        string    `json:"title"`
	Body         string    `json:"body,omitempty"`
	Link         string    `json:"link,omitempty"` // a path of the app, or an https address
	From         *Person   `json:"from,omitempty"` // who sent a message; none is the fleet itself
	At           time.Time `json:"at"`
	Read         time.Time `json:"read,omitzero"`
	*RequestInfo           // of a request; Kind is then the request's (requests.go)
}

// NotifyRead marks notifications as read: IDs, or all of them up to Upto.
type NotifyRead struct {
	IDs  []int64 `json:"ids,omitempty"`
	Upto int64   `json:"upto,omitempty"`
}

// NotifySettings are a person's own.
type NotifySettings struct {
	// Off are the kinds that reach the inbox alone.
	Off []string `json:"off"`
	// Quiet holds pushes back from From to To ("22:00", "07:00") in the time zone Zone ("Asia/Kolkata", "" for fleetd's).
	Quiet bool   `json:"quiet"`
	From  string `json:"from"`
	To    string `json:"to"`
	Zone  string `json:"zone"`
	// Approvals lets approvals pass the quiet hours.
	Approvals bool `json:"approvals"`
}

// NotifySend sends a message to a person (a login, an email or a name), or to everybody of a group of customize.yaml.
type NotifySend struct {
	To    string `json:"to,omitempty"`
	Group string `json:"group,omitempty"`
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Link  string `json:"link,omitempty"`
	// Dedupe: a message with the same words here is sent to a person once.
	Dedupe string `json:"dedupe,omitempty"`
}

// How a NotifySend ended.
const (
	NotifySent    = "sent"    // see To
	NotifyUnknown = "unknown" // nobody is known by that name: nothing was sent
	NotifySeveral = "several" // several people are, see Fits: nothing was sent, ask which
)

// NotifyResult says what became of a NotifySend.
type NotifyResult struct {
	Outcome string     `json:"outcome"`
	To      []NotifyTo `json:"to,omitempty"`
	Fits    []Person   `json:"fits,omitempty"`
	Text    string     `json:"text"` // the same in words
}

// NotifyTo is one receiver. Devices is how many the push service took it for; with none, the inbox alone has it and Why says why.
type NotifyTo struct {
	Person
	Devices int    `json:"devices"`
	Why     string `json:"why,omitempty"`
}
