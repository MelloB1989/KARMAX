package api

import "net/http"

// Handler is the API without its listener, for a caller that serves it on a
// port of its own. Unlike Start it announces nothing on the network and starts
// no work in the background.
func (s *Server) Handler() http.Handler { return s.httpSrv.Handler }
