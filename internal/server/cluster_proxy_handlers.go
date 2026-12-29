package server

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/settings"
	"github.com/skyhook-io/radar/pkg/prom"
)

// clusterProxyUnavailable gates saving a per-context proxy like the local
// terminal: the proxy reroutes how this host reaches the cluster, so only the
// person at a loopback-bound local Radar may set it. On a shared listener
// without authentication anyone reaching the address could otherwise send
// Radar's Kubernetes traffic through a proxy of their choosing.
func (s *Server) clusterProxyUnavailable(r *http.Request) (int, string) {
	if s.configManagement() != "local" {
		return http.StatusForbidden, "A cluster proxy can be set only in local CLI and Desktop Radar."
	}
	if cloud.IsAuthenticatedTunnelRequest(r.Context()) {
		return http.StatusForbidden, "A cluster proxy can't be set over the Radar Hub tunnel."
	}
	if s.sharedListener() || !requestHostIsLoopback(r) {
		return http.StatusForbidden, "A cluster proxy can be set only over a loopback address."
	}
	return 0, ""
}

type contextProxyRequest struct {
	ProxyURL string `json:"proxyUrl"`
	// AcknowledgeInsecureTLS accepts that the proxy can read what Radar sends
	// to a cluster whose certificate isn't verified. Without it such a
	// context is refused before the test, which already sends credentials.
	AcknowledgeInsecureTLS bool `json:"acknowledgeInsecureTls"`
}

type contextProxyResponse struct {
	Context  string `json:"context"`
	ProxyURL string `json:"proxyUrl,omitempty"`
	// Current is true when the context is the active one: the caller retries
	// the connection to start using the proxy.
	Current bool `json:"current"`
}

// handleSetContextProxy saves (or, with an empty proxyUrl, removes) the proxy
// Radar uses for a context, like Lens's per-cluster HTTP proxy setting,
// without editing the kubeconfig. A new proxy is saved only after the
// context's API server answered through it, together with that server: Radar
// stops using the proxy when the kubeconfig entry points elsewhere. The active
// connection is left alone until the caller retries it.
func (s *Server) handleSetContextProxy(w http.ResponseWriter, r *http.Request) {
	if status, message := s.clusterProxyUnavailable(r); status != 0 {
		s.writeError(w, status, message)
		return
	}
	name, err := url.PathUnescape(chi.URLParam(r, "name"))
	if err != nil || name == "" {
		s.writeError(w, http.StatusBadRequest, "context name is required")
		return
	}
	var req contextProxyRequest
	if err := decodeBoundedJSONBody(w, r, 8*1024, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			s.writeError(w, http.StatusRequestEntityTooLarge, "proxy request is too large")
			return
		}
		s.writeError(w, http.StatusBadRequest, "invalid proxy request")
		return
	}
	proxyURL := strings.TrimSpace(req.ProxyURL)
	var probed k8s.ProxyTarget
	if proxyURL != "" {
		if _, err := k8s.ParseClusterProxyURL(proxyURL); err != nil {
			s.writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		// The one thing allowed after the host and port; not kept, so the
		// address reads the same wherever it is shown.
		proxyURL = strings.TrimSuffix(proxyURL, "/")
		// A 401 or 403 came from the API server, so the proxy got through;
		// the credentials are a separate problem the connection screen explains.
		probed, err = testContextProxy(r.Context(), name, proxyURL, req.AcknowledgeInsecureTLS)
		if err != nil && !apierrors.IsUnauthorized(err) && !apierrors.IsForbidden(err) {
			switch {
			case errors.Is(err, k8s.ErrProxyInsecureTLS):
				s.writeErrorCode(w, http.StatusConflict, "insecure_tls_unconfirmed", "This cluster doesn't verify the API server's certificate, so the proxy could read what Radar sends to it, including a sign-in token. The proxy wasn't tested or saved.")
			case k8s.IsContextNotFound(err):
				s.writeError(w, http.StatusNotFound, err.Error())
			case k8s.IsClientSetupFailed(err):
				s.writeError(w, http.StatusBadRequest, err.Error())
			default:
				s.writeErrorCode(w, http.StatusBadRequest, "proxy_test_failed", proxyTestFailure(err)+": "+err.Error())
			}
			return
		}
	}
	binding := k8s.ContextBindingFor(name)
	if binding == "" || (proxyURL == "" && !contextExists(name)) {
		s.writeError(w, http.StatusNotFound, fmt.Sprintf("kubeconfig context %q not found", name))
		return
	}
	if proxyURL != "" && binding != probed.Binding {
		s.writeError(w, http.StatusConflict, fmt.Sprintf("kubeconfig context %q changed while Radar tested the proxy; try again", name))
		return
	}
	if err := settings.SetClusterProxy(binding, settings.ClusterProxy{URL: proxyURL, Server: probed.Server, InsecureTLS: probed.InsecureTLS}); err != nil {
		log.Printf("[proxy] Failed to save proxy for context %q: %v", name, err)
		s.writeError(w, http.StatusInternalServerError, "failed to save the proxy: "+err.Error())
		return
	}
	// Not current when the connection changed during the test: the caller
	// reconnects on current, and would reconnect whatever is connected now.
	current := k8s.StillBound(r.Context()) && name == k8s.BoundOrCurrent(r.Context()).ContextName()
	s.writeJSON(w, contextProxyResponse{Context: name, ProxyURL: prom.SafeAddress(proxyURL), Current: current})
}

type unusedClusterProxy struct {
	ID       string `json:"id"`
	ProxyURL string `json:"proxyUrl"`
}

// unusedClusterProxies returns the saved proxies no kubeconfig context Radar
// sees now would use, by store key. An entry outlives its context when the
// context is renamed, its file moves, or Radar starts with other kubeconfigs,
// and it may still hold a password, so the user must be able to remove it.
// It may also belong to a kubeconfig this process wasn't started with, so the
// UI never claims that nothing uses it.
func unusedClusterProxies() (map[string]settings.ClusterProxy, error) {
	proxies, err := settings.ClusterProxies()
	if err != nil {
		return nil, err
	}
	contexts, err := availableContexts()
	if err != nil {
		return nil, err
	}
	for _, c := range contexts {
		delete(proxies, k8s.ContextBindingFor(c.Name))
	}
	return proxies, nil
}

// handleListUnusedClusterProxies lists those entries without credentials.
// Only the address is known: the store keys entries by a hash of the
// kubeconfig file and context name.
func (s *Server) handleListUnusedClusterProxies(w http.ResponseWriter, r *http.Request) {
	if status, message := s.clusterProxyUnavailable(r); status != 0 {
		s.writeError(w, status, message)
		return
	}
	unused, err := unusedClusterProxies()
	if err != nil {
		log.Printf("[proxy] Failed to list saved proxies without a context: %v", err)
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]unusedClusterProxy, 0, len(unused))
	for id, saved := range unused {
		out = append(out, unusedClusterProxy{ID: id, ProxyURL: k8s.ClusterProxyDisplay(saved.URL)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ProxyURL != out[j].ProxyURL {
			return out[i].ProxyURL < out[j].ProxyURL
		}
		return out[i].ID < out[j].ID
	})
	s.writeJSON(w, out)
}

// handleDeleteUnusedClusterProxy removes one of those entries. A proxy a
// context still uses is refused here: removing it goes through the context's
// own route, which the UI pairs with the reconnect confirmation.
func (s *Server) handleDeleteUnusedClusterProxy(w http.ResponseWriter, r *http.Request) {
	if status, message := s.clusterProxyUnavailable(r); status != 0 {
		s.writeError(w, status, message)
		return
	}
	id := chi.URLParam(r, "id")
	unused, err := unusedClusterProxies()
	if err != nil {
		log.Printf("[proxy] Failed to list saved proxies without a context: %v", err)
		s.writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, ok := unused[id]; !ok {
		s.writeError(w, http.StatusNotFound, "no saved proxy without a kubeconfig context has that id")
		return
	}
	if err := settings.SetClusterProxy(id, settings.ClusterProxy{}); err != nil {
		log.Printf("[proxy] Failed to remove an unused saved proxy: %v", err)
		s.writeError(w, http.StatusInternalServerError, "failed to remove the proxy: "+err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// proxyTestFailure says why the proxy wasn't saved. It names the proxy or the
// sign-in only when the error proves it: a proxy that is up reports an
// unreachable cluster in its own way, and a timeout can be either side, so
// everything else is reported without blame.
func proxyTestFailure(err error) string {
	var op *net.OpError
	var cert *tls.CertificateVerificationError
	detail := err.Error()
	switch {
	case strings.Contains(detail, "getting credentials:"):
		return "The proxy wasn't tested or saved, because signing in to the cluster failed first"
	case errors.As(err, &op) && op.Op == "proxyconnect" && errors.As(err, &cert):
		// net/http verifies an https proxy with the transport's TLS settings,
		// which here are the cluster's.
		return "Radar didn't trust the https:// proxy's certificate, so it wasn't saved. It is checked with this cluster's certificate settings, as kubectl does"
	case errors.As(err, &op) && op.Op == "proxyconnect":
		return "Radar couldn't connect to the proxy, so it wasn't saved. Check the address and that the proxy is running"
	case strings.Contains(detail, "Proxy Authentication Required"),
		strings.Contains(detail, "username/password authentication failed"),
		strings.Contains(detail, "no acceptable authentication methods"):
		return "The proxy rejected the user or password, so it wasn't saved"
	default:
		return "The test request to the cluster failed, so the proxy wasn't saved"
	}
}

var (
	testContextProxy  = k8s.TestContextProxy
	availableContexts = k8s.GetAvailableContexts
	contextExists     = k8s.ContextExists
)
