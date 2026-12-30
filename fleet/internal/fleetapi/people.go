package fleetapi

import "time"

const (
	PathPeopleSetup = "/v1/people/setup" // GET: PeopleSetup
	PathSetupCard   = "/v1/setup/card"   // POST: SetupCard of the signed-in person; GET: SetupCards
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
	// Card is where they last stood in a client's setup, nil when no client said so.
	Card *SetupCard `json:"card,omitempty"`
}

type PeopleTotals struct {
	People   int `json:"people"`
	SetUp    int `json:"set_up"`
	NoVisit  int `json:"no_visit"`
	NoClient int `json:"no_client"`
	NoToken  int `json:"no_token"`
}

// SetupCardNames are the cards of a client's setup that a client may report, in their order.
var SetupCardNames = []string{"tools", "github", "claude", "google", "memory", "done"}

// SetupCardReasons are why a person stopped at a card; "" is no reason.
var SetupCardReasons = []string{"", "missing", "too_old", "wrong_account", "waiting_browser", "left"}

// SetupCard is where a person stands in a client's setup. A POST gives Card and Reason; fleetd fills in Login and At.
type SetupCard struct {
	Login  string    `json:"login,omitempty"`
	Card   string    `json:"card"`
	Reason string    `json:"reason,omitempty"`
	At     time.Time `json:"at,omitzero"`
}

// SetupCards is each person's last card, by login.
type SetupCards struct {
	Cards []SetupCard `json:"cards"`
}
