package server

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"

	"github.com/skyhook-io/radar/internal/k8s"
)

// Granting Radar more changes nothing for a person who lacks the permission, so
// the ceiling is named only when it alone refuses.
func TestActionAccessNamesTheCeilingOnlyWhenItAloneRefuses(t *testing.T) {
	const (
		allow   = "allow"
		user    = "user"
		ceiling = "ceiling"
		failed  = "failed"
	)
	resources := append(externalSecretsTestAPIResources(), k8s.APIResource{
		Group: "cert-manager.io", Version: "v1", Kind: "Certificate", Name: "certificates", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch", "patch", "update"},
	})
	var read, write string
	s, _ := setupInProcessK8sStubWithResources(t, resources, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		var review authv1.SelfSubjectAccessReview
		_ = json.NewDecoder(r.Body).Decode(&review)
		review.APIVersion, review.Kind = authv1.SchemeGroupVersion.String(), "SelfSubjectAccessReview"
		answer := write
		if review.Spec.ResourceAttributes.Verb == "get" {
			answer = read
		}
		switch answer {
		case allow:
			review.Status.Allowed = true
		case ceiling:
			review.Status.Reason = string(k8s.ReasonRadarCeiling)
		case failed:
			review.Status.EvaluationError = "webhook timed out"
		}
		_ = json.NewEncoder(w).Encode(review)
	})
	s.listenAddress = DefaultListenAddress

	const (
		denied        = `{"access":"denied"}`
		deniedCeiling = `{"access":"denied","reasonCode":"radar_ceiling"}`
		unknown       = `{"access":"unknown"}`
	)
	for _, action := range []string{"cert-manager.io/Certificate/renew", "external-secrets.io/ExternalSecret/sync"} {
		for _, tc := range []struct{ read, write, want string }{
			{ceiling, user, denied},
			{user, ceiling, denied},
			{ceiling, ceiling, deniedCeiling},
			{ceiling, allow, deniedCeiling},
			{allow, ceiling, deniedCeiling},
			{ceiling, failed, unknown},
			{failed, ceiling, unknown},
			{failed, user, denied},
		} {
			t.Run(action+"/read "+tc.read+", write "+tc.write, func(t *testing.T) {
				read, write = tc.read, tc.write
				rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/"+action+"/access", syncTestTarget("web"), nil)
				if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != tc.want {
					t.Fatalf("access = (%d, %s), want 200 %s", rec.Code, got, tc.want)
				}
			})
		}
	}
}
