package resourceactions

import (
	"net/http"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// RouteBinding pairs a mounted HTTP handler with the concrete catalog action
// IDs it executes (and an optional per-request resolver for dynamic routes).
type RouteBinding struct {
	ActionIDs []pkgactions.ActionID
	Resolve   func(r *http.Request) (Entry, bool)
}

// BoundHTTPHandler wraps an http.Handler with its catalog RouteBinding while
// preserving ServeHTTP, WebSocket hijacking, SSE flushing, and middleware
// behavior unchanged.
type BoundHTTPHandler struct {
	Handler http.Handler
	Binding RouteBinding
}

func (b *BoundHTTPHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.Handler.ServeHTTP(w, r)
}

// BindHTTPHandler pairs one concrete ActionID with handler at route registration.
func BindHTTPHandler(reg *Registry, id pkgactions.ActionID, handler http.Handler) *BoundHTTPHandler {
	if reg == nil {
		reg = Default()
	}
	return &BoundHTTPHandler{
		Handler: handler,
		Binding: RouteBinding{
			ActionIDs: []pkgactions.ActionID{id},
			Resolve: func(*http.Request) (Entry, bool) {
				return reg.LookupByID(id)
			},
		},
	}
}

// BindDynamicHTTPHandler pairs a dynamic route handler with its finite set of
// possible ActionIDs and live per-request resolver.
func BindDynamicHTTPHandler(actionIDs []pkgactions.ActionID, resolve func(r *http.Request) (Entry, bool), handler http.Handler) *BoundHTTPHandler {
	return &BoundHTTPHandler{
		Handler: handler,
		Binding: RouteBinding{
			ActionIDs: actionIDs,
			Resolve:   resolve,
		},
	}
}

// UnwrapRouteBinding extracts the RouteBinding attached to a registered
// http.Handler (walking through wrapper handlers that expose Unwrap() or
// Endpoint).
func UnwrapRouteBinding(h http.Handler) (RouteBinding, bool) {
	for h != nil {
		if b, ok := h.(*BoundHTTPHandler); ok {
			return b.Binding, true
		}
		type unwrapper interface{ Unwrap() http.Handler }
		if u, ok := h.(unwrapper); ok {
			h = u.Unwrap()
			continue
		}
		break
	}
	return RouteBinding{}, false
}
