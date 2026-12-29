package server

import "github.com/MelloB1989/karmax/fleet/internal/fleetapi"

// deskRoutesOnly are the routes of a machine that serves a desk and no fleet
// (internal/deskhost). A route that is not here is a 404 there, and is not in
// GET /v1: a new one has to be put here to be served.
var deskRoutesOnly = map[string]bool{
	"GET /v1": true, "GET /v1/whoami": true, "GET " + fleetapi.PathAbout: true,

	"GET " + fleetapi.PathAccess: true, "POST " + fleetapi.PathAccess: true, "GET " + fleetapi.PathAccessLog: true,
	"GET " + fleetapi.PathAccessCheck: true, "POST " + fleetapi.PathAccessCheck: true, "GET " + fleetapi.PathAccessExplain: true,

	"GET " + fleetapi.PathDesk: true, "POST " + fleetapi.PathDesk: true,
	"PATCH " + fleetapi.PathDesk + "/{name}": true, "DELETE " + fleetapi.PathDesk + "/{name}": true,
	"POST " + fleetapi.PathDesk + "/{name}" + fleetapi.PathDeskTell: true,
	"GET " + fleetapi.PathDeskDirs:                                  true, "GET " + fleetapi.PathDeskFile: true, "POST " + fleetapi.PathDeskPaste: true,
	"POST " + fleetapi.PathDeskWorkspaces: true, "PATCH " + fleetapi.PathDeskWorkspaces + "/{id}": true, "DELETE " + fleetapi.PathDeskWorkspaces + "/{id}": true,

	// Its other workers are agents, and there are none.
	"GET " + fleetapi.PathTerm + "{worker}": true,

	"GET " + fleetapi.PathChatProfiles: true, "GET " + fleetapi.PathChatFolders: true,
	"GET " + fleetapi.PathChat: true, "POST " + fleetapi.PathChat: true,
	"GET " + fleetapi.PathChat + "/{id}": true, "PATCH " + fleetapi.PathChat + "/{id}": true, "DELETE " + fleetapi.PathChat + "/{id}": true,
	"GET " + fleetapi.PathChat + "/{id}" + fleetapi.PathChatStream:                                          true,
	"GET " + fleetapi.PathChat + "/{id}" + fleetapi.PathChatMessages:                                        true,
	"POST " + fleetapi.PathChat + "/{id}" + fleetapi.PathChatMessages:                                       true,
	"DELETE " + fleetapi.PathChat + "/{id}" + fleetapi.PathChatMessages + "/{message}":                      true,
	"POST " + fleetapi.PathChat + "/{id}" + fleetapi.PathChatMessages + "/{message}" + fleetapi.PathChatOut: true,
	"GET " + fleetapi.PathChat + "/{id}" + fleetapi.PathChatTools + "/{call}":                               true,
	"POST " + fleetapi.PathChat + "/{id}" + fleetapi.PathChatAnswer:                                         true,
	"POST " + fleetapi.PathChat + "/{id}" + fleetapi.PathChatRead:                                           true,
	"POST " + fleetapi.PathChat + "/{id}" + fleetapi.PathChatSettings:                                       true,
	"POST " + fleetapi.PathChat + "/{id}" + fleetapi.PathChatStop:                                           true,
}

// DeskOnly is ops of a machine that serves a desk and no fleet: its API has
// the routes of deskRoutesOnly and no other.
func DeskOnly(ops Ops) Ops { return deskOnly{layer{ops}} }

type deskOnly struct{ layer }

func isDeskOnly(ops Ops) bool {
	_, ok := layerOf[deskOnly](ops)
	return ok
}
