package api

import "net/http"

// Services are the domain services handlers call. Tasks 9 and 11 fill them.
type Services struct{}

// handlers maps operationIds to their handlers; others answer 501.
func (s *Server) handlers() map[string]http.HandlerFunc {
	return map[string]http.HandlerFunc{}
}
