package fleetapi

import "time"

const (
	PathPeopleSetup = "/v1/people/setup" // GET: PeopleSetup
	// ClientHeader is how a client says its name and version: "name/version".
	ClientHeader = "X-Client"
)

// What a person can lack, in PersonSetup.Missing.
const (
	MissingVisit  = "visit"  // they never came
	MissingClient = "client" // no client of theirs said its version
	MissingToken  = "token"  // their Claude token is needed, refused or ended
)

// PeopleSetup is who may chat and how far each is set up, those with something missing first.
type PeopleSetup struct {
	People []PersonSetup `json:"people"`
	Totals PeopleTotals  `json:"totals"`
	// Warning says why somebody may not be in the list, "" when all are.
	Warning string `json:"warning,omitempty"`
}

type PersonSetup struct {
	Login     string    `json:"login"`
	Groups    []string  `json:"groups"`
	Client    string    `json:"client,omitempty"` // name/version, as it said itself
	LastFile  string    `json:"last_file,omitempty"`
	LastFetch time.Time `json:"last_fetch,omitzero"`
	// Token is the state of their Claude token, "" when the fleet asks them for none.
	Token     string    `json:"token,omitempty"`
	LastSeen  time.Time `json:"last_seen,omitzero"`
	ChatsOpen int       `json:"chats_open"`
	Missing   []string  `json:"missing"`
}

type PeopleTotals struct {
	People   int `json:"people"`
	SetUp    int `json:"set_up"`
	NoVisit  int `json:"no_visit"`
	NoClient int `json:"no_client"`
	NoToken  int `json:"no_token"`
}
