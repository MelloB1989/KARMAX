package server

import "net/http"

// diffRoutes registers GET /v1/diff; a stub until the snapshots and diffs track lands.
func diffRoutes(route func(string, func(http.ResponseWriter, *http.Request) (any, error), ...scope), ops Ops) {
}
