package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// constrainedReviewAPI answers SelfSubjectAccessReviews as a constrained API
// server would: impersonated ones for the user (allowed for everything here),
// Radar's own ones on the constrained verb from ceiling ("verb resource ns").
func constrainedReviewAPI(t *testing.T, ceiling map[string]bool) *httptest.Server {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
			http.NotFound(w, r)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var review authv1.SelfSubjectAccessReview
		if _, _, err := scheme.Codecs.UniversalDeserializer().Decode(body, nil, &review); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		a := review.Spec.ResourceAttributes
		if r.Header.Get("Impersonate-User") != "" {
			review.Status.Allowed = true
		} else {
			verb, ok := strings.CutPrefix(a.Verb, "impersonate-on:user-info:")
			review.Status.Allowed = ok && ceiling[verb+" "+a.Resource+" "+a.Namespace]
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review)
	}))
	t.Cleanup(api.Close)
	return api
}

func TestDeleteAccessFollowsTheCeiling(t *testing.T) {
	env := newAuthTestServer(t)
	old := k8s.GetConnectionStatus()
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(old) })
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	withOwnershipDiscovery(t)
	api := constrainedReviewAPI(t, map[string]bool{"delete deployments shop": true, "patch deployments shop": true})
	previous := k8s.SetTestConfig(&rest.Config{Host: api.URL})
	t.Cleanup(func() { k8s.SetTestConfig(previous) })

	get := func(path string) deleteAccessResponse {
		t.Helper()
		resp := env.authGet(t, path, "alice", "devs")
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			t.Fatalf("%s: %d %s", path, resp.StatusCode, body)
		}
		var out deleteAccessResponse
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	allowed := func(a accessAnswer) bool { return a.Allowed != nil && *a.Allowed }

	// Legacy: the user's own permission decides.
	if got := get("/api/resources/namespaces/_/shop/delete-access"); !allowed(got.Delete) || !allowed(got.ForceDelete) {
		t.Fatalf("legacy namespace delete = %+v", got)
	}

	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained, Profile: "operate"})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })

	if got := get("/api/resources/namespaces/_/shop/delete-access"); allowed(got.Delete) || got.Delete.ReasonCode != k8s.ReasonRadarCeiling || got.ForceDelete.ReasonCode != k8s.ReasonRadarCeiling {
		t.Fatalf("constrained namespace delete = %+v", got)
	}
	if got := get("/api/resources/deployments/shop/web/delete-access"); !allowed(got.Delete) || !allowed(got.ForceDelete) {
		t.Fatalf("deployment in shop = %+v", got)
	}
	if got := get("/api/resources/deployments/other/web/delete-access"); allowed(got.Delete) || got.Delete.ReasonCode != k8s.ReasonRadarCeiling {
		t.Fatalf("deployment in other = %+v", got)
	}
}
