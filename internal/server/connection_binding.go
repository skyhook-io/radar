package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/skyhook-io/radar/internal/k8s"
)

func bindRequestConnection(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isConnectionLifecycleRequest(r) {
			next.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r.WithContext(k8s.CaptureConnection(r.Context())))
	})
}

// Connection-lifecycle routes change or report the active connection and then
// read the new one, so they must not stay pinned to the pre-switch connection.
func isConnectionLifecycleRequest(r *http.Request) bool {
	p := r.URL.Path
	switch r.Method {
	case http.MethodGet:
		return p == "/api/connection"
	case http.MethodPost:
		return p == "/api/connection/retry" ||
			p == "/api/cluster/namespace" ||
			strings.HasPrefix(p, "/api/contexts/") ||
			(strings.HasPrefix(p, "/api/capi/clusters/") && strings.HasSuffix(p, "/connect"))
	}
	return false
}

// connectionHeader carries the connection a browser tab is on; connectionParam
// carries it on a WebSocket URL.
const (
	connectionHeader = "X-Radar-Connection"
	connectionParam  = "connection"
)

const (
	errCodeContextChanged     = "context_changed"
	errCodeClusterUnavailable = "cluster_unavailable"
)

// bindWrite admits a write against the connection the caller is showing.
//
// It captures the serving connection's ID, clients and discovery in one step
// and runs the handler on that capture, so a switch that lands mid-request
// can't redirect the write. A request that names a connection other than the
// one serving is refused before any Kubernetes work; one that names none is
// admitted against the current connection (API and MCP callers, older UIs).
func (s *Server) bindWrite(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		admitted, ok := s.admitWrite(w, r)
		if !ok {
			return
		}
		next(w, r.WithContext(admitted.Bind(r.Context())))
	}
}

func (s *Server) bindWriteHandler(next http.Handler) http.Handler {
	return s.bindWrite(next.ServeHTTP)
}

type connectionAdmissionState int

const (
	admissionAllowed connectionAdmissionState = iota
	admissionUnavailable
	admissionContextChanged
)

// admitConnection captures the serving connection and verifies any caller-named
// connection ID against it. Shared by bindWrite/admitWrite and the D4
// resource-action handlers, which each encode rejections in their own envelope.
func admitConnection(r *http.Request) (k8s.Admission, connectionAdmissionState, error) {
	admitted, err := k8s.CaptureServingConnection()
	if err != nil {
		return k8s.Admission{}, admissionUnavailable, err
	}
	want := r.Header.Get(connectionHeader)
	if want == "" {
		// A browser can't set headers on a WebSocket; it names the connection in the URL.
		want = r.URL.Query().Get(connectionParam)
	}
	if connectionIdentityPublished() && want != "" && want != admitted.ID() {
		return k8s.Admission{}, admissionContextChanged, nil
	}
	// Refused before any Kubernetes work: sent now, the write would wait out a
	// transport timeout and fail with a raw network error.
	if admitted.APIUnreachable() {
		return k8s.Admission{}, admissionUnavailable, k8s.ErrClusterUnreachable
	}
	return admitted, admissionAllowed, nil
}

// admitWrite is bindWrite's check: it captures the serving connection, or
// answers the refusal and returns false. For handlers that only learn from
// the body whether a request writes to the cluster.
func (s *Server) admitWrite(w http.ResponseWriter, r *http.Request) (k8s.Admission, bool) {
	admitted, state, err := admitConnection(r)
	switch state {
	case admissionUnavailable:
		if errors.Is(err, k8s.ErrClusterUnreachable) {
			s.writeErrorCode(w, http.StatusServiceUnavailable, errCodeClusterUnavailable,
				"Nothing was changed: Radar can't reach the cluster's API server right now. Try again once it answers.")
			return k8s.Admission{}, false
		}
		// Nothing serving: a switch, rescope or rebuild in progress, a lost
		// connection, or shutdown. The caller can retry once one is serving.
		s.writeErrorCode(w, http.StatusServiceUnavailable, errCodeClusterUnavailable,
			"Nothing was changed: Radar has no usable cluster connection right now. Try again once it is connected.")
		return k8s.Admission{}, false
	case admissionContextChanged:
		s.writeErrorCode(w, http.StatusConflict, errCodeContextChanged,
			"Nothing was changed: the cluster changed since this view loaded. Check the current cluster and try again.")
		return k8s.Admission{}, false
	}
	return admitted, true
}

// execWrite is bindWrite for routes that --disable-exec turns off: that
// refusal names the setting, so it comes before the connection check.
func (s *Server) execWrite(next http.HandlerFunc) http.HandlerFunc {
	bound := s.bindWrite(next)
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.requireExecEnabled(w) {
			return
		}
		bound(w, r)
	}
}

// connectionIdentityPublished reports whether browsers see connection IDs.
// Only a Radar serving from a kubeconfig can change clusters; an in-cluster
// Radar serves one cluster for its whole life, and during a rolling update two
// of its pods (each with its own IDs) answer the same browser, so it publishes
// none and its browsers bind nothing.
func connectionIdentityPublished() bool {
	return !k8s.IsInCluster()
}

// publishedStatus is a status as browsers may see it: without identity where
// none is published.
func publishedStatus(status k8s.ConnectionStatus) k8s.ConnectionStatus {
	if !connectionIdentityPublished() {
		status.ConnectionID = ""
	}
	return status
}

// connectionIdentityFields adds the publisher-derived fields to a status map:
// the connection ID where it is published, and since when the serving
// connection's API server has stopped answering.
func connectionIdentityFields(status k8s.ConnectionStatus, into map[string]any) map[string]any {
	if connectionIdentityPublished() {
		into["connectionId"] = status.ConnectionID
	}
	if status.APIUnreachableSince != "" {
		into["apiUnreachableSince"] = status.APIUnreachableSince
	}
	return into
}
