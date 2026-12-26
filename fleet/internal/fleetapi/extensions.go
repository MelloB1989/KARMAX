package fleetapi

// PathExtensions lists the extensions of fleetd that the caller may use.
const PathExtensions = "/v1/x"

// Extensions is the answer of GET /v1/x.
type Extensions struct {
	Extensions []Extension `json:"extensions"`
}

// Extension is one of them, with the APIs the caller has.
type Extension struct {
	Name  string `json:"name"`
	About string `json:"about"`
	// Screen is the tab it has in the fleet's own fleetctl, "" for none.
	Screen string   `json:"screen,omitempty"`
	APIs   []string `json:"apis"`
}
