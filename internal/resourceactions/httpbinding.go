package resourceactions

import (
	"net/http"
	"slices"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// RouteBinding pairs a mounted HTTP handler with the concrete catalog action
// IDs it executes.
type RouteBinding struct {
	ActionIDs []pkgactions.ActionID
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

// BindHTTPHandler pairs one or more concrete ActionIDs with handler at route
// registration without altering request handling or middleware order.
func BindHTTPHandler(handler http.Handler, ids ...pkgactions.ActionID) *BoundHTTPHandler {
	return &BoundHTTPHandler{
		Handler: handler,
		Binding: RouteBinding{
			ActionIDs: slices.Clone(ids),
		},
	}
}

// UnwrapRouteBinding extracts the RouteBinding attached to a registered
// http.Handler (walking through wrapper handlers that expose Unwrap()).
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
