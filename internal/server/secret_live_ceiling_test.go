package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/readreason"
)

// serveCeilingSecretAPI is serveSecretAPI behind constrained impersonation:
// Radar's ceiling allows listing Secrets only in allowed, so the API server
// refuses the person's reads elsewhere and Radar's own ceiling checks
// (SelfSubjectAccessReviews) answer the same.
func serveCeilingSecretAPI(t *testing.T, secrets map[string][]corev1.Secret, allowed ...string) *secretAPI {
	t.Helper()
	setConstrainedImpersonation(t)
	api := &secretAPI{secrets: secrets, denied: map[string]bool{}}
	for ns := range secrets {
		api.denied[ns] = !slices.Contains(allowed, ns)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/subjectaccessreviews") {
			// The person's own review: they may read Secrets everywhere.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"authorization.k8s.io/v1","kind":"SubjectAccessReview","status":{"allowed":true}}`))
			return
		}
		if strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews") {
			var review authv1.SelfSubjectAccessReview
			raw, _ := io.ReadAll(r.Body)
			if _, _, err := scheme.Codecs.UniversalDeserializer().Decode(raw, nil, &review); err != nil || review.Spec.ResourceAttributes == nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			attrs := review.Spec.ResourceAttributes
			if r.Header.Get("Impersonate-User") != "" {
				// The person's own review: they may read Secrets everywhere.
				review.Status.Allowed = true
			} else {
				api.mu.Lock()
				api.requests = append(api.requests, secretAPIRequest{path: "ceiling:" + attrs.Namespace})
				api.mu.Unlock()
				review.Status.Allowed = attrs.Resource == "secrets" && slices.Contains(allowed, attrs.Namespace)
			}
			review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(review)
			return
		}
		api.serve(w, r)
	}))
	t.Cleanup(srv.Close)
	prev := k8s.SetTestConfig(&rest.Config{Host: srv.URL})
	t.Cleanup(func() { k8s.SetTestConfig(prev) })
	return api
}

func ceilingGaps(body secretListBody) map[readreason.Code][]string {
	gaps := map[readreason.Code][]string{}
	for _, gap := range body.Coverage.Gaps {
		if gap.Namespaces != nil {
			gaps[gap.Code] = append(gaps[gap.Code], gap.Namespaces.Names...)
		} else {
			gaps[gap.Code] = append(gaps[gap.Code], "")
		}
	}
	return gaps
}

// A namespace the ceiling refuses is Radar's gap, naming the grant, not the
// person's; a Secret page there says what to grant.
func TestLiveSecretsNameTheCeiling(t *testing.T) {
	env := newAuthTestServer(t)
	useUncollectedSecrets(t, "alpha", "beta")
	serveCeilingSecretAPI(t, map[string][]corev1.Secret{"alpha": opaqueSecrets("alpha", "a1"), "beta": opaqueSecrets("beta", "b1")}, "alpha")
	seedSecretReader(env, "alice", []string{"alpha", "beta"}, "alpha", "beta")

	body := decodeSecretList(t, env.authGet(t, "/api/resources/secrets?namespaces=alpha,beta", "alice", ""))
	gaps := ceilingGaps(body)
	if got := itemNames(body); !slices.Equal(got, []string{"alpha/a1"}) || !slices.Equal(gaps[readreason.RadarCeiling], []string{"beta"}) || len(gaps[readreason.UserForbidden]) != 0 {
		t.Fatalf("rows = %v, gaps = %v", got, gaps)
	}

	resp := env.authGet(t, "/api/resources/secrets/beta/b1", "alice", "")
	defer resp.Body.Close()
	var get struct {
		Error     string           `json:"error"`
		ErrorCode string           `json:"error_code"`
		Ceiling   *k8s.CeilingNeed `json:"ceiling"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&get); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden || get.ErrorCode != string(readreason.RadarCeiling) || get.Error != "Not enabled for Radar on this cluster: needs secrets in beta." ||
		get.Ceiling == nil || get.Ceiling.Namespace != "beta" || !slices.Equal(get.Ceiling.Capabilities, []string{"secrets"}) {
		t.Fatalf("get = %d %+v", resp.StatusCode, get)
	}
}

// In constrained mode an "all namespaces" list goes namespace by namespace,
// only where the ceiling allows, and never as one cluster-wide list.
func TestLiveSecretsAllNamespacesFollowTheCeiling(t *testing.T) {
	env := newAuthTestServer(t)
	useUncollectedSecrets(t, "alpha", "beta", "gamma")
	api := serveCeilingSecretAPI(t, map[string][]corev1.Secret{"alpha": opaqueSecrets("alpha", "a1"), "beta": opaqueSecrets("beta", "b1"), "gamma": opaqueSecrets("gamma", "g1")}, "alpha", "gamma")
	perms := &auth.UserPermissions{}
	perms.SetCanI("list", "", "secrets", "", true)
	perms.SetCanI("list", "", "secrets", "beta", true)
	env.srv.seedUserPerms("admin", nil, perms)

	body := decodeSecretList(t, env.authGet(t, "/api/resources/secrets", "admin", ""))
	gaps := ceilingGaps(body)
	if got := itemNames(body); !slices.Equal(got, []string{"alpha/a1", "gamma/g1"}) || !slices.Equal(gaps[readreason.RadarCeiling], []string{"beta"}) {
		t.Fatalf("rows = %v, gaps = %v, error = %q", got, gaps, body.Error)
	}
	for _, req := range api.recorded() {
		if req.path == "/api/v1/secrets" || strings.Contains(req.path, "/beta/") {
			t.Fatalf("sent %s; want per-namespace lists only where the ceiling allows", req.path)
		}
	}

	resp := env.authGet(t, "/api/resources/secrets?namespaces=beta", "admin", "")
	body = decodeSecretList(t, resp)
	if resp.StatusCode != http.StatusForbidden || body.ErrorCode != string(readreason.RadarCeiling) || !strings.Contains(body.Error, "needs secrets in beta") {
		t.Fatalf("only a refused namespace = %d %+v", resp.StatusCode, body)
	}
}
