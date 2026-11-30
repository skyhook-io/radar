package resourceactions

import (
	"net/http"
	"slices"
)

// RouteBinding pairs a mounted HTTP handler with the concrete catalog ActionIDs
// it executes.
type RouteBinding struct {
	ActionIDs []ActionID
}

// BoundHTTPHandler wraps an http.Handler with its RouteBinding while preserving
// ServeHTTP, WebSocket hijacking, SSE flushing, and middleware behavior.
type BoundHTTPHandler struct {
	http.Handler
	Binding RouteBinding
}

// BindHTTPHandler pairs one or more concrete ActionIDs with handler at route
// registration without altering request handling or middleware order.
func BindHTTPHandler(handler http.Handler, ids ...ActionID) *BoundHTTPHandler {
	return &BoundHTTPHandler{
		Handler: handler,
		Binding: RouteBinding{
			ActionIDs: slices.Clone(ids),
		},
	}
}
