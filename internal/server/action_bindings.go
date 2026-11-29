package server

import (
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/skyhook-io/radar/internal/resourceactions"
)

func (s *Server) bindAction(r chi.Router, method, pattern string, id resourceactions.ActionID, handler http.HandlerFunc) {
	r.Method(method, pattern, resourceactions.BindHTTPHandler(handler, id))
}

func (s *Server) bindActions(r chi.Router, method, pattern string, actionIDs []resourceactions.ActionID, handler http.HandlerFunc) {
	r.Method(method, pattern, resourceactions.BindHTTPHandler(handler, actionIDs...))
}
