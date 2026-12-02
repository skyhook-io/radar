package server

import (
	"context"
	"net/http"
	"sync"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
)

type cloudClusterAccess struct {
	ExecDisabled         bool                `json:"execDisabled"`
	ConfiguredNamespaces []string            `json:"configuredNamespaces"`
	AgentSecretReads     *clusterSecretReads `json:"agentSecretReads,omitempty"`
}

type clusterSecretReads struct {
	List  *bool `json:"list"`
	Watch *bool `json:"watch"`
	Get   *bool `json:"get"`
}

// handleCloudClusterAccess serves installation evidence independently of the
// managed Owner grants. Secret reviews are opt-in so visiting Access doesn't
// turn live authorization checks into routine polling.
func (s *Server) handleCloudClusterAccess(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !cloudMode() || !cloud.IsAuthenticatedTunnelRequest(r.Context()) {
		s.writeError(w, http.StatusNotFound, "Not found")
		return
	}
	user := auth.UserFromContext(r.Context())
	if user == nil || user.Username == "" || user.System {
		s.writeError(w, http.StatusForbidden, "Only Cloud Owners can review cluster access")
		return
	}
	if !s.requireCloudRole(w, r, auth.RoleOwner, "review cluster access") {
		return
	}

	ctx := k8s.CaptureConnection(r.Context())
	conn := k8s.BoundOrCurrent(ctx)
	namespaces := append([]string{}, k8s.RBACNamespaces()...)
	if k8s.ForceNamespaceScope {
		namespaces = nil
		if target := conn.NamespaceScopeTarget(); target != "" {
			namespaces = []string{target}
		}
	}
	out := cloudClusterAccess{ExecDisabled: k8s.ForceDisableExec, ConfiguredNamespaces: namespaces}
	if r.URL.Query().Get("checkSecrets") == "true" {
		if !s.requireConnected(w) {
			return
		}
		// ClientInterface owns the install credential. ClientFromContext would
		// use the requesting person's identity instead.
		client := conn.ClientInterface()
		if client == nil {
			s.writeError(w, http.StatusServiceUnavailable, "Kubernetes connection unavailable")
			return
		}
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		reads := checkAgentSecretReads(ctx, client)
		out.AgentSecretReads = &reads
	}
	s.writeJSON(w, out)
}

func checkAgentSecretReads(ctx context.Context, client kubernetes.Interface) clusterSecretReads {
	var reads clusterSecretReads
	var checks sync.WaitGroup
	for verb, result := range map[string]**bool{"list": &reads.List, "watch": &reads.Watch, "get": &reads.Get} {
		checks.Go(func() {
			// Empty namespace and name check broad authorization, without reading a Secret.
			review, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authv1.SelfSubjectAccessReview{
				Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authv1.ResourceAttributes{
					Resource: "secrets", Verb: verb,
				}},
			}, metav1.CreateOptions{})
			if err == nil && (review.Status.Allowed || review.Status.Denied || review.Status.EvaluationError == "") {
				*result = &review.Status.Allowed
			}
		})
	}
	checks.Wait()
	return reads
}
