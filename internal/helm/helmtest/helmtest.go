// Package helmtest serves enough of the Kubernetes API for a real Helm action
// to run against, with RBAC that refuses chosen resources.
package helmtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage/driver"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
)

const (
	Namespace = "team-a"
	Release   = "demo"
	User      = "helm-reviewer"
)

// API is a fake cluster holding ConfigMaps and HTTPRoutes.
type API struct {
	mu      sync.Mutex
	t       *testing.T
	secrets typedcorev1.SecretInterface
	// Deny refuses deleting "<resource>" or "<resource>/<name>".
	Deny map[string]bool
	// Break answers deleting "<resource>/<name>" with a 500 and this message.
	Break map[string]string
	// DenySecrets hides Helm's release Secrets, and so the release, from the caller.
	DenySecrets bool
	// FailReviews makes every delete access review error.
	FailReviews bool
	// OnReview sees every delete access review.
	OnReview func(http.Header, *authv1.ResourceAttributes)
	// WithoutRoutes drops the HTTPRoute kind, as if its CRD was removed.
	WithoutRoutes bool
	deleted       []string
}

// New connects Radar to a fake cluster holding one release with manifest.
func New(t *testing.T, manifest string, hooks ...*release.Hook) *API {
	t.Helper()
	a := &API{t: t, secrets: fake.NewClientset().CoreV1().Secrets(Namespace), Deny: map[string]bool{}, Break: map[string]string{}}
	rel := release.Mock(&release.MockReleaseOptions{Name: Release, Namespace: Namespace, Version: 1, Status: release.StatusDeployed})
	rel.Manifest, rel.Hooks = manifest, hooks
	if err := driver.NewSecrets(a.secrets).Create("sh.helm.release.v1."+Release+".v1", rel); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(a.serve))
	t.Cleanup(srv.Close)
	cfg := &rest.Config{Host: srv.URL, QPS: -1, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.SetTestClient(client)
	k8s.SetTestConfig(cfg)
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	return a
}

// Stored returns the stored release, or nil once its history is purged.
func (a *API) Stored() *release.Release {
	a.t.Helper()
	rel, err := driver.NewSecrets(a.secrets).Get("sh.helm.release.v1." + Release + ".v1")
	if errors.Is(err, driver.ErrReleaseNotFound) {
		return nil
	}
	if err != nil {
		a.t.Fatal(err)
	}
	return rel
}

// Deleted lists the objects deleted so far, as "<resource>/<name>", sorted.
func (a *API) Deleted() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Sorted(slices.Values(a.deleted))
}

func (a *API) refuses(resource, name string) bool {
	return a.Deny[resource] || a.Deny[resource+"/"+name]
}

func (a *API) serve(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	write := func(v any) {
		if err := json.NewEncoder(w).Encode(v); err != nil {
			a.t.Error(err)
		}
	}
	fail := func(code int, reason metav1.StatusReason, message string, details *metav1.StatusDetails) {
		w.WriteHeader(code)
		write(metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusFailure, Code: int32(code), Reason: reason, Message: message, Details: details})
	}
	const group = "gateway.networking.k8s.io"
	verbs := metav1.Verbs{"get", "list", "delete", "create", "patch", "update"}
	routes := metav1.APIGroup{Name: group, Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: group + "/v1", Version: "v1"}}, PreferredVersion: metav1.GroupVersionForDiscovery{GroupVersion: group + "/v1", Version: "v1"}}
	switch r.URL.Path {
	case "/version":
		write(map[string]string{"major": "1", "minor": "36", "gitVersion": "v1.36.2"})
		return
	case "/api":
		write(metav1.APIVersions{TypeMeta: metav1.TypeMeta{Kind: "APIVersions"}, Versions: []string{"v1"}})
		return
	case "/apis":
		list := metav1.APIGroupList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIGroupList"}}
		if !a.WithoutRoutes {
			list.Groups = append(list.Groups, routes)
		}
		write(list)
		return
	case "/api/v1":
		write(metav1.APIResourceList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIResourceList"}, GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "configmaps", Kind: "ConfigMap", Namespaced: true, Verbs: verbs}, {Name: "namespaces", Kind: "Namespace", Verbs: verbs}}})
		return
	case "/apis/" + group + "/v1":
		if a.WithoutRoutes {
			break
		}
		write(metav1.APIResourceList{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "APIResourceList"}, GroupVersion: group + "/v1", APIResources: []metav1.APIResource{{Name: "httproutes", Kind: "HTTPRoute", Namespaced: true, Verbs: verbs}}})
		return
	case "/apis/authorization.k8s.io/v1/subjectaccessreviews":
		write(authv1.SubjectAccessReview{TypeMeta: metav1.TypeMeta{APIVersion: "authorization.k8s.io/v1", Kind: "SubjectAccessReview"}, Status: authv1.SubjectAccessReviewStatus{Allowed: true}})
		return
	case "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews":
		var review authv1.SelfSubjectAccessReview
		if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
			a.t.Error(err)
		}
		attrs := review.Spec.ResourceAttributes
		if attrs != nil && attrs.Verb == "delete" {
			if a.OnReview != nil {
				a.OnReview(r.Header, attrs)
			}
			if a.FailReviews {
				fail(http.StatusInternalServerError, metav1.StatusReasonInternalError, "authorizer unavailable", nil)
				return
			}
			review.Status.Allowed = !a.refuses(attrs.Resource, attrs.Name)
		} else {
			review.Status.Allowed = true
		}
		write(review)
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	name := parts[len(parts)-1]
	if strings.Contains(r.URL.Path, "/namespaces/"+Namespace+"/secrets") {
		if a.DenySecrets {
			fail(http.StatusForbidden, metav1.StatusReasonForbidden, fmt.Sprintf("secrets is forbidden: User %q cannot %s resource \"secrets\" in API group \"\" in the namespace %q", User, strings.ToLower(r.Method), Namespace), nil)
			return
		}
		a.serveSecret(r, name, write, fail)
		return
	}
	if len(parts) >= 6 && r.Method == http.MethodDelete {
		resource := parts[len(parts)-2]
		if a.refuses(resource, name) {
			apiGroup := ""
			if resource == "httproutes" {
				apiGroup = group
			}
			fail(http.StatusForbidden, metav1.StatusReasonForbidden, fmt.Sprintf("%s.%s %q is forbidden: User %q cannot delete resource %q in API group %q in the namespace %q", resource, apiGroup, name, User, resource, apiGroup, Namespace), &metav1.StatusDetails{Name: name, Group: apiGroup, Kind: resource})
			return
		}
		key := resource + "/" + name
		if message := a.Break[key]; message != "" {
			fail(http.StatusInternalServerError, metav1.StatusReasonInternalError, message, nil)
			return
		}
		if slices.Contains(a.deleted, key) {
			fail(http.StatusNotFound, metav1.StatusReasonNotFound, name+" not found", nil)
			return
		}
		a.deleted = append(a.deleted, key)
		write(metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusSuccess})
		return
	}
	fail(http.StatusNotFound, metav1.StatusReasonNotFound, r.Method+" "+r.URL.Path+" not served", nil)
}

func (a *API) serveSecret(r *http.Request, name string, write func(any), fail func(int, metav1.StatusReason, string, *metav1.StatusDetails)) {
	var out *corev1.Secret
	var err error
	switch r.Method {
	case http.MethodGet:
		if name == "secrets" {
			list, listErr := a.secrets.List(r.Context(), metav1.ListOptions{LabelSelector: r.URL.Query().Get("labelSelector")})
			if listErr != nil {
				a.t.Error(listErr)
				return
			}
			list.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "SecretList"}
			write(list)
			return
		}
		out, err = a.secrets.Get(r.Context(), name, metav1.GetOptions{})
	case http.MethodPut:
		var secret corev1.Secret
		if err = json.NewDecoder(r.Body).Decode(&secret); err == nil {
			out, err = a.secrets.Update(r.Context(), &secret, metav1.UpdateOptions{})
		}
	case http.MethodDelete:
		err = a.secrets.Delete(r.Context(), name, metav1.DeleteOptions{})
		out = &corev1.Secret{}
	}
	if err != nil {
		fail(http.StatusNotFound, metav1.StatusReasonNotFound, err.Error(), nil)
		return
	}
	out.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"}
	write(out)
}

// ConfigMap and Route render one manifest document.
func ConfigMap(name string) string {
	return fmt.Sprintf("---\n# Source: demo/templates/%[1]s.yaml\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: %[1]s\n", name)
}

func Route(name string) string {
	return fmt.Sprintf("---\n# Source: demo/templates/%[1]s.yaml\napiVersion: gateway.networking.k8s.io/v1\nkind: HTTPRoute\nmetadata:\n  name: %[1]s\n", name)
}
