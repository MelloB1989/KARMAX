package fleetapi

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Requests (docs/FLEET-ACCESS.md#requests): what the fleet asks people, on the inbox of notifications.go.
const (
	PathRequests = "/v1/requests" // GET [?state=open|closed&project=<id>]: RequestList; POST RequestAdd: Request
	PathRequest  = "/v1/requests/"
	// {id}: GET Request; {id}/answer: POST RequestReply: Request, or 409 with RequestConflict; {id}/withdraw: POST; {id}/change: POST RequestChange: Request, under a new id; {id}/chat: POST RequestReply, KARMAX's, with the token of one
	// person's message
)

// Kinds of requests. The first five wait for an answer, the others only tell.
const (
	RequestQuestion = "question"
	RequestApproval = "approval"
	RequestUAT      = "uat"
	RequestReview   = "review"
	RequestBlocked  = "blocked"
	RequestUpdate   = "update" // told once a day, all in one
	RequestDeploy   = "deploy"
	RequestLive     = "live"
	// RequestFleet is about the fleet itself (a build host, a sign-in, a broken agent). It goes to the orchestrator as a
	// message and to no person; the answer is a message too, so it is not in the list of requests. In a fleet without one
	// (orchestrator.none) it is a request of the kind blocked to the admins.
	RequestFleet = "fleet"
)

// Where a request is decided. Anywhere but in the fleet, what people see here follows it and takes no answer.
const (
	AuthorityFleet  = "fleet"
	AuthorityKarmax = "karmax"
	AuthorityGitHub = "github"
)

// Surfaces of an answer. A client of its own says any other short word of small letters, digits and dashes.
const (
	SurfaceApp    = "app"
	SurfaceCLI    = "cli"
	SurfaceChat   = "chat"   // fleetd's to say
	SurfaceGitHub = "github" // an extension's to say
)

// Contact is somebody of a project, and what they are asked about (PUT /v1/projects/{id}/contacts: []Contact).
type Contact struct {
	Role     string   `json:"role"` // owner, creator, uat, uat_backup, reviewer, approver, operator, or one of your own
	Name     string   `json:"name,omitempty"`
	Login    string   `json:"login,omitempty"` // as Tailscale has them
	GitHub   string   `json:"github,omitempty"`
	Email    string   `json:"email,omitempty"`
	AskAbout []string `json:"ask_about,omitempty"` // topics, or kinds of requests
	Order    int      `json:"order,omitempty"`     // who of several is asked first: the lowest
}

// RequestChoice is one answer that a request offers.
type RequestChoice struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	NeedsReason bool   `json:"needs_reason,omitempty"`
	Danger      bool   `json:"danger,omitempty"` // it cannot be undone: refused in a question
	// Suggested is what who asks would take, at most one, and Why in a line. Nothing is chosen for it.
	Suggested bool   `json:"suggested,omitempty"`
	Why       string `json:"why,omitempty"`
}

// Deciding are the ids of choices that decide something. A question, or who is blocked, may not offer them: clients take a question's answer
// without asking who holds the phone, and a chat takes a plain word.
var Deciding = []string{"approve", "reject", "deny", "pass", "fail", "override", "sign_off", "deploy", "merge", "delete", "pay", "send"}

// Decides says a choice's id is one of Deciding, in any case, and with a dash, a space or nothing for the underscore.
func Decides(id string) bool {
	plain := strings.NewReplacer("-", "", "_", "", " ", "")
	id = plain.Replace(strings.ToLower(id))
	return slices.ContainsFunc(Deciding, func(d string) bool { return plain.Replace(d) == id })
}

// DecidingWords are what a choice's label may not say in a question or of who is blocked, in any form of the word: whoever answers reads the
// label, whatever its id is.
var DecidingWords = []string{"approve", "sign off", "pass", "override", "deploy", "release", "merge", "delete", "reject", "pay", "send"}

// decidingWord is a form of one of DecidingWords, among words with one space between them. "password", "emerge", "payload" and "sender" are none.
var decidingWord = regexp.MustCompile(`(^| )((re|un|dis|pre|auto)?(approv|overrid|overrode|deploy|releas|merge|merging|delet|reject)[a-z]*|pass(es|ed|ing)?|(re)?(pay(s|ing|ments?)?|paid|send(s|ing)?|sent)|sign(s|ed|ing)? ?offs?)( |$)`)

// SaysDecision says a choice's label has one of DecidingWords.
func SaysDecision(label string) bool {
	words := strings.FieldsFunc(strings.ToLower(label), func(r rune) bool { return !unicode.IsLetter(r) })
	return decidingWord.MatchString(strings.Join(words, " "))
}

// RequestAbout is what a request is about; Version is e.g. a head commit.
type RequestAbout struct {
	Type    string `json:"type,omitempty"`
	Ref     string `json:"ref,omitempty"`
	Version string `json:"version,omitempty"`
}

// RequestAdd asks somebody, or tells them (POST /v1/requests).
type RequestAdd struct {
	From      string          `json:"from,omitempty"` // the session that asks, for the full token; else fleetd knows who
	To        string          `json:"to"`             // a role of the project's contacts, "operator", or a person: login, email or name
	Project   string          `json:"project,omitempty"`
	Kind      string          `json:"kind"`
	Topic     string          `json:"topic,omitempty"` // of the contacts' ask_about; default the kind
	Title     string          `json:"title"`
	Body      string          `json:"body,omitempty"`
	Choices   []RequestChoice `json:"choices,omitempty"` // none: the answer is words
	Link      string          `json:"link,omitempty"`    // https, or a path of the app
	About     *RequestAbout   `json:"about,omitempty"`
	Key       string          `json:"key,omitempty"`       // the same key of the same asker is one request
	Authority string          `json:"authority,omitempty"` // default fleet
	Deadline  time.Time       `json:"deadline,omitzero"`
	Urgent    bool            `json:"urgent,omitempty"` // its clock runs at night too
	// Holds are the plan tasks of the project that wait for the answer; a review holds work only when it names some.
	Holds      []string `json:"holds,omitempty"`
	Production bool     `json:"production,omitempty"` // of an urgent one: people are reminded at night too
	Except     []string `json:"except,omitempty"`     // logins or emails of those who are never asked, now or later
}

// RequestChange says an open request otherwise, or asks somebody else instead (POST {id}/change): what is empty stays.
type RequestChange struct {
	To    string   `json:"to,omitempty"`
	Title string   `json:"title,omitempty"`
	Body  string   `json:"body,omitempty"`
	Holds []string `json:"holds,omitempty"`
}

// RequestAnswer is how a request ended.
type RequestAnswer struct {
	Choice  string    `json:"choice,omitempty"`
	Text    string    `json:"text,omitempty"`
	By      Person    `json:"by"` // Login is as the surface knows them: GitHub's for github
	Surface string    `json:"surface,omitempty"`
	At      time.Time `json:"at,omitzero"`
}

// RequestReply is an answer. One that KARMAX brings from a person's chat has Choice and Text alone; its token says whose.
type RequestReply struct {
	Choice  string `json:"choice"`
	Text    string `json:"text"`
	Surface string `json:"surface,omitempty"` // where it was given: app, cli, or a short word of your client's own
	Version string `json:"version,omitempty"` // of the item that was answered: 409 when it is another now
}

// RequestList is GET /v1/requests.
type RequestList struct {
	Items []Request `json:"items"`
}

// RequestConflict is a 409 to an answer: somebody was first, or the request is another now.
type RequestConflict struct {
	Error string  `json:"error"`
	Item  Request `json:"item"`
}

// RequestNext is who is asked too when nobody answers, and when.
type RequestNext struct {
	Who string    `json:"who"`
	At  time.Time `json:"at"`
}

// RequestInfo is what an inbox item has beside a notification's fields when it is a request. The notification of
// an approval has About alone, its number: it has no State, and no Answerable, as it is decided among the approvals.
type RequestInfo struct {
	Request   int64           `json:"request,omitempty"`
	Version   string          `json:"version,omitempty"` // changes with the text, the choices and About
	Urgent    bool            `json:"urgent,omitempty"`
	Choices   []RequestChoice `json:"choices,omitempty"`
	About     *RequestAbout   `json:"about,omitempty"`
	Authority string          `json:"authority,omitempty"`
	State     string          `json:"state,omitempty"` // open, answered, withdrawn, expired, or told: it waits for no answer
	// Answerable says that who reads it may answer it now, with {id}/answer. Every request has it, also when false.
	Answerable *bool `json:"answerable,omitempty"`
	// Words says that an answer may be the person's own words alone, beside the choices.
	Words  bool           `json:"words,omitempty"`
	Answer *RequestAnswer `json:"answer,omitempty"`
	Next   *RequestNext   `json:"next,omitempty"`
}

// RequestAsked is somebody a request went to.
type RequestAsked struct {
	Person
	Role string    `json:"role,omitempty"`
	At   time.Time `json:"at"`
	// Chat is waits, sent or done; "" where it goes to no chat of theirs, and Error why.
	Chat  string `json:"chat,omitempty"`
	Error string `json:"error,omitempty"`
}

// Request is one, whole: the caller's inbox item, with more. ID, At and Read are the item's; ID is 0 for who was not asked.
type Request struct {
	Notification
	Project  string         `json:"project,omitempty"`
	Asker    string         `json:"asker,omitempty"`
	People   []RequestAsked `json:"people"`
	Mine     bool           `json:"mine,omitempty"` // the caller was asked
	Created  time.Time      `json:"created"`
	Deadline time.Time      `json:"deadline,omitzero"`
	Existing bool           `json:"existing,omitempty"` // its key was there already: nothing new was sent
	Holds    []string       `json:"holds,omitempty"`    // the plan tasks that wait for it
	Remind   time.Time      `json:"remind,omitzero"`    // when everybody who was asked is reminded
	Note     string         `json:"note,omitempty"`     // what became of it otherwise than asked
}
