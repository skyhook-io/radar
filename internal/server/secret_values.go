package server

import (
	"net/http"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/sveltos"
	"github.com/skyhook-io/radar/pkg/topology"
)

// secretValuesWithheld says why a Secret was served without its values. The
// fields mirror an error body, so the UI can read it like a refusal.
type secretValuesWithheld struct {
	ErrorCode string            `json:"error_code"`
	Error     string            `json:"error"`
	Ceiling   *auth.CeilingNeed `json:"ceiling,omitempty"`
}

// secretValuesWithheldFor reports whether Secret values in namespace must be
// withheld from the request's user, and why; nil when they may be served.
// Radar's cache holds Secrets as its own identity, so serving their values
// from it would bypass the ceiling the operator set on reading them. The
// ceiling is checked the way buttons check it; a check that fails withholds.
func (s *Server) secretValuesWithheldFor(r *http.Request, namespace string) *secretValuesWithheld {
	user := auth.UserFromContext(r.Context())
	allowed, reason := ceilingVerdict(r.Context(), user, authv1.ResourceAttributes{Verb: "get", Resource: "secrets", Namespace: namespace})
	if allowed {
		return nil
	}
	if reason == k8s.ReasonRadarCeiling {
		need := &k8s.CeilingNeed{Capabilities: []string{string(k8s.CapabilitySecrets)}, Namespace: namespace}
		refusal := k8s.RefusalForReason(reason, need, user)
		return &secretValuesWithheld{ErrorCode: refusal.Code, Error: refusal.Message, Ceiling: refusal.Need}
	}
	if refusal := k8s.RefusalForReason(reason, nil, user); refusal != nil {
		return &secretValuesWithheld{ErrorCode: refusal.Code, Error: refusal.Message}
	}
	return &secretValuesWithheld{ErrorCode: string(k8s.ReasonCheckFailed), Error: "Radar couldn't check whether it may show this Secret's values; retry shortly."}
}

func (s *Server) resourceReadResponseFor(r *http.Request, read topology.ResourceWithRelationships) resourceReadResponse {
	out := newResourceReadResponse(read)
	if u, ok := read.Resource.(*unstructured.Unstructured); ok && u.GetKind() != "ClusterSummary" {
		if out.Sveltos == nil && SveltosClusterPage(k8s.BoundOrCurrent(r.Context()), u) {
			out.Sveltos = &sveltos.ResourceFacts{}
		}
		if resourceid.GroupFromAPIVersion(u.GetAPIVersion()) == sveltos.ClusterGroup {
			switch u.GetKind() {
			case "Set", "ClusterSet":
				out.Sveltos = &sveltos.ResourceFacts{Selection: s.sveltosInventory(r, u).selection(u)}
			case "Classifier", "ManagementClusterClassifier":
				out.Sveltos = &sveltos.ResourceFacts{Classification: s.sveltosInventory(r, u).classification(u)}
			}
		}
		if out.Sveltos != nil && out.Sveltos.Selection == nil && out.Sveltos.Classification == nil {
			out.Sveltos.Results = s.sveltosResults(r, u)
			if sveltos.IsManagedCluster(u) {
				out.Sveltos.Classification = s.sveltosInventory(r, u).classification(u)
			}
		}
	}
	if secret, ok := read.Resource.(*corev1.Secret); ok {
		out.SecretValuesWithheld = s.secretValuesWithheldFor(r, secret.Namespace)
	}
	return out
}

// withoutSecretValues returns a copy of secret whose keys have no values. It
// never modifies secret.
func withoutSecretValues(secret *corev1.Secret) *corev1.Secret {
	out := *secret
	out.Data = nil
	if len(secret.Data) > 0 {
		out.Data = make(map[string][]byte, len(secret.Data))
		for key := range secret.Data {
			out.Data[key] = nil
		}
	}
	out.StringData = nil
	return &out
}

// Secret lists always omit values, even when the caller can read a Secret
// in full. Keep the keys and leave the informer's objects unchanged.
func secretListItems(items []*corev1.Secret) []*corev1.Secret {
	rows := make([]*corev1.Secret, len(items))
	for i, item := range items {
		rows[i] = withoutSecretValues(item)
	}
	return rows
}
