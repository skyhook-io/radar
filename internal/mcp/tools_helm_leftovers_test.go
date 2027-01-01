package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/errorlog"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/k8s"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/release"
	"helm.sh/helm/v3/pkg/storage/driver"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

// Each release's revision 2 adds <release>-old, which nobody may delete, so
// rolling back to revision 1 leaves it behind.
func setupHelmLeftovers(t *testing.T, releases ...string) {
	t.Helper()
	secrets := fake.NewClientset().CoreV1().Secrets("team-a")
	storage := driver.NewSecrets(secrets)
	configMap := func(name string) string {
		return "---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: " + name + "\n"
	}
	for _, name := range releases {
		for version, manifest := range map[int]string{1: configMap(name + "-app"), 2: configMap(name+"-app") + configMap(name+"-old")} {
			status := release.StatusSuperseded
			if version == 2 {
				status = release.StatusDeployed
			}
			if err := storage.Create(fmt.Sprintf("sh.helm.release.v1.%s.v%d", name, version), &release.Release{Name: name, Namespace: "team-a", Version: version, Manifest: manifest,
				Chart:  &chart.Chart{Metadata: &chart.Metadata{Name: "fixture", Version: "1.0.0"}},
				Config: map[string]any{"auth": map[string]any{"password": "Stored9Pass"}}, Info: &release.Info{Status: status}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		answer := func(obj any, err error) {
			if err != nil {
				t.Errorf("%s %s: %v", r.Method, r.URL.Path, err)
			}
			_ = json.NewEncoder(w).Encode(obj)
		}
		const inNamespace = "/api/v1/namespaces/team-a/"
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		switch path := r.URL.Path; {
		case path == "/version":
			answer(map[string]string{"gitVersion": "v1.34.0"}, nil)
		case path == "/api":
			answer(metav1.APIVersions{TypeMeta: metav1.TypeMeta{Kind: "APIVersions"}, Versions: []string{"v1"}}, nil)
		case path == "/apis":
			answer(metav1.APIGroupList{TypeMeta: metav1.TypeMeta{Kind: "APIGroupList", APIVersion: "v1"}}, nil)
		case path == "/api/v1":
			answer(metav1.APIResourceList{TypeMeta: metav1.TypeMeta{Kind: "APIResourceList"}, GroupVersion: "v1",
				APIResources: []metav1.APIResource{{Name: "configmaps", Namespaced: true, Kind: "ConfigMap"}}}, nil)
		case path == "/apis/authorization.k8s.io/v1/subjectaccessreviews":
			answer(authv1.SubjectAccessReview{TypeMeta: metav1.TypeMeta{APIVersion: "authorization.k8s.io/v1", Kind: "SubjectAccessReview"}, Status: authv1.SubjectAccessReviewStatus{Allowed: true}}, nil)
		case path == "/api/v1/namespaces/team-a":
			answer(corev1.Namespace{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"}, ObjectMeta: metav1.ObjectMeta{Name: name}}, nil)
		case strings.HasPrefix(path, inNamespace+"secrets") && r.Method == http.MethodGet && name == "secrets":
			list, err := secrets.List(r.Context(), metav1.ListOptions{LabelSelector: r.URL.Query().Get("labelSelector")})
			list.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "SecretList"}
			answer(list, err)
		case strings.HasPrefix(path, inNamespace+"secrets"):
			secret := &corev1.Secret{}
			var err error
			if r.Method == http.MethodGet {
				secret, err = secrets.Get(r.Context(), name, metav1.GetOptions{})
			} else if err = json.NewDecoder(r.Body).Decode(secret); err == nil && r.Method == http.MethodPost {
				secret, err = secrets.Create(r.Context(), secret, metav1.CreateOptions{})
			} else if err == nil {
				secret, err = secrets.Update(r.Context(), secret, metav1.UpdateOptions{})
			}
			secret.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"}
			answer(secret, err)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusForbidden)
			answer(metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusFailure, Reason: metav1.StatusReasonForbidden, Code: http.StatusForbidden,
				Message: fmt.Sprintf("%s: %s may not delete it (Stored9Pass, Authorization: Bearer abcdefghijklmnop1234567890)", name, r.Header.Get("Impersonate-User"))}, nil)
		default:
			_, _ = io.Copy(io.Discard, r.Body)
			answer(corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}, ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "team-a"}}, nil)
		}
	}))
	cfg := &rest.Config{Host: api.URL, QPS: -1, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	helm.Initialize(nil)
	oldClient, oldConfig, oldStatus := k8s.SetTestClient(client), k8s.SetTestConfig(cfg), k8s.GetConnectionStatus()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	errorlog.Reset()
	t.Cleanup(func() {
		k8s.SetTestClient(oldClient)
		k8s.SetTestConfig(oldConfig)
		k8s.PublishTestConnectionStatus(oldStatus)
		helm.ResetTestClient()
		errorlog.Reset()
		api.Close()
	})
}

type leftoverAnswer struct {
	Type, Status, State, Message string
	Revision                     int
	FailedDeletions              []struct{ Kind, APIVersion, Namespace, Name, Error string }
	FailedDeletionsCount         int
}

func (a leftoverAnswer) check(t *testing.T, name, reason string) {
	t.Helper()
	if len(a.FailedDeletions) != 1 {
		t.Fatalf("%s: nothing says what was left behind: %+v", name, a)
	}
	got := a.FailedDeletions[0]
	if got.Kind != "ConfigMap" || got.APIVersion != "v1" || got.Namespace != "team-a" || got.Name != name+"-old" || !strings.HasPrefix(got.Error, name+"-old: "+reason) || strings.Contains(got.Error, "abcdefghijklmnop") {
		t.Errorf("%s: %+v", name, got)
	}
}

func TestHelmRollbackReportsWhatItCouldNotDelete(t *testing.T) {
	setupHelmLeftovers(t, "red", "blue", "green")
	as := func(user string) context.Context {
		return auth.ContextWithUser(t.Context(), &auth.User{Username: user})
	}
	router := chi.NewRouter()
	helm.NewHandlers(nil).RegisterRoutes(router)

	// Two people at once: neither may see the other's failures.
	var wg sync.WaitGroup
	bodies := map[string]*httptest.ResponseRecorder{"red": httptest.NewRecorder(), "blue": httptest.NewRecorder()}
	for name, rec := range bodies {
		route := map[string]string{"red": "rollback", "blue": "rollback-stream"}[name]
		wg.Go(func() {
			router.ServeHTTP(rec, httptest.NewRequestWithContext(as(name+"-user"), http.MethodPost, "/helm/releases/team-a/"+name+"/"+route+"?revision=1", nil))
		})
	}
	wg.Wait()
	for name, rec := range bodies {
		lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
		var got leftoverAnswer
		if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[len(lines)-1], "data: ")), &got); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, rec.Body)
		}
		if rec.Code != http.StatusOK || (got.Status != "success" && got.Type != "complete") {
			t.Fatalf("%s: a deployed revision is a success: %d\n%s", name, rec.Code, rec.Body)
		}
		got.check(t, name, name+"-user may not delete it")
		if !strings.HasSuffix(got.Message, ", but Helm couldn't delete 1 of the resources it dropped") {
			t.Errorf("%s: message %q", name, got.Message)
		}
	}

	output, _, err := handleManageHelm(as("green-user"), nil, manageHelmInput{Action: "rollback", Namespace: "team-a", Name: "green", Revision: 1})
	if err != nil {
		t.Fatal(err)
	}
	var got leftoverAnswer
	if err := json.Unmarshal([]byte(output.Content[0].(*mcp.TextContent).Text), &got); err != nil {
		t.Fatal(err)
	}
	got.check(t, "green", "green-user may not delete it ([REDACTED]")
	if got.State != "completed" || got.Revision != 3 || got.FailedDeletionsCount != 1 || !strings.Contains(got.Message, "won't remove them") || !strings.Contains(got.Message, "workload readiness") {
		t.Errorf("manage_helm: %+v", got)
	}

	for _, entry := range errorlog.GetEntries() {
		if strings.Contains(entry.Message, "-old") {
			t.Errorf("every user can read this: %s", entry.Message)
		}
	}
}
