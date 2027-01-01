package helm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/errorlog"
	"github.com/skyhook-io/radar/internal/helm/helmtest"
	"github.com/skyhook-io/radar/internal/k8s"
	"helm.sh/helm/v3/pkg/release"
	authv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// uninstallOverREST runs DELETE on the release as the restricted caller.
func uninstallOverREST(t *testing.T) (int, map[string]any) {
	t.Helper()
	Initialize(nil)
	t.Cleanup(ResetTestClient)
	router := chi.NewRouter()
	router.Delete("/releases/{namespace}/{name}", (&Handlers{}).handleUninstall)
	req := httptest.NewRequest(http.MethodDelete, "/releases/"+helmtest.Namespace+"/"+helmtest.Release, nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: helmtest.User})))
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("%v: %s", err, rec.Body.String())
	}
	return rec.Code, body
}

func TestUninstallOverRESTReportsWhatHelmHides(t *testing.T) {
	manifest := helmtest.ConfigMap("settings") + helmtest.ConfigMap("flags") + helmtest.Route("web")
	for _, tt := range []struct {
		name    string
		setup   func(*helmtest.API)
		status  int
		want    []string
		deleted []string
	}{
		{
			name:    "one refused",
			setup:   func(a *helmtest.API) { a.Deny["httproutes"] = true },
			status:  http.StatusForbidden,
			want:    []string{"Helm couldn't delete 1 of the 3 resources it tried. The other 2 are deleted or being deleted", `cannot delete resource "httproutes"`, "still in Helm's list"},
			deleted: []string{"configmaps/flags", "configmaps/settings"},
		},
		{
			name:   "all refused",
			setup:  func(a *helmtest.API) { a.Deny["httproutes"], a.Deny["configmaps"] = true, true },
			status: http.StatusForbidden,
			want:   []string{"Helm couldn't delete 3 of the 3 resources it tried. The release is still", `"flags" is forbidden`, `"settings" is forbidden`, `"web" is forbidden`},
		},
		{
			name: "refused and failed",
			setup: func(a *helmtest.API) {
				a.Deny["httproutes"] = true
				a.Break["configmaps/flags"] = "storage unavailable, password=hunter2hunter2"
			},
			status:  http.StatusInternalServerError,
			want:    []string{"couldn't confirm deleting 2 of the 3 resources", `ConfigMap "flags": `, "storage unavailable", `cannot delete resource "httproutes"`},
			deleted: []string{"configmaps/settings"},
		},
		{
			name:   "kind no longer served",
			setup:  func(a *helmtest.API) { a.WithoutRoutes = true },
			status: http.StatusInternalServerError,
			want:   []string{"stopped before deleting any", `no matches for kind "HTTPRoute"`},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			api := helmtest.New(t, manifest)
			tt.setup(api)
			code, body := uninstallOverREST(t)
			message, _ := body["error"].(string)
			if code != tt.status || body["error_code"] != "uninstall_incomplete" {
				t.Fatalf("status %d, body %v", code, body)
			}
			for _, want := range tt.want {
				if !strings.Contains(message, want) {
					t.Errorf("missing %q in: %s", want, message)
				}
			}
			if strings.Contains(message, "hunter2") {
				t.Errorf("credential in the response: %s", message)
			}
			if got := api.Deleted(); !slices.Equal(got, tt.deleted) {
				t.Errorf("deleted %v, want %v", got, tt.deleted)
			}
			if rel := api.Stored(); rel == nil || rel.Info.Status != release.StatusUninstalling {
				t.Errorf("the release must stay stored: %+v", rel)
			}
		})
	}
}

// Diagnostics shows the error log to everyone, whatever they may read.
func TestUninstallReasonsStayOutOfTheSharedErrorLog(t *testing.T) {
	api := helmtest.New(t, helmtest.ConfigMap("settings")+helmtest.Route("web"))
	api.Deny["httproutes"] = true
	api.Break["configmaps/settings"] = "storage unavailable"
	errorlog.Reset()
	t.Cleanup(errorlog.Reset)
	if code, body := uninstallOverREST(t); code != http.StatusInternalServerError {
		t.Fatalf("%d %v", code, body)
	}
	entries := errorlog.GetEntries()
	if len(entries) != 1 || !strings.HasPrefix(entries[0].Message, "Helm couldn't confirm deleting 2 of the 2 resources it tried.") {
		t.Fatalf("%+v", entries)
	}
	for _, private := range []string{"web", "settings", helmtest.User, helmtest.Namespace, "storage"} {
		if strings.Contains(entries[0].Message, private) {
			t.Errorf("%q in the shared log: %s", private, entries[0].Message)
		}
	}
}

func TestUninstallStatusWhenRadarRefusedOnlySome(t *testing.T) {
	setConstrainedImpersonation(t)
	for _, tt := range []struct {
		name   string
		others []error
		status int
	}{
		{"only refusals", nil, http.StatusForbidden},
		{"and a failure", []error{errors.New("storage unavailable")}, http.StatusInternalServerError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			k8s.RecordImpersonationRefusals(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				client, err := kubernetes.NewForConfig(k8s.UserRESTConfig(&rest.Config{Host: "http://127.0.0.1:1"}, mastersUser))
				if err != nil {
					t.Fatal(err)
				}
				refused := client.CoreV1().ConfigMaps("shop").Delete(r.Context(), "settings", metav1.DeleteOptions{})
				if _, recorded := k8s.ImpersonationRefusal(w, fmt.Sprint(refused)); !recorded {
					t.Fatalf("no refusal recorded for %v", refused)
				}
				writeUninstallError(w, &UninstallIncompleteError{Requested: 3, Failures: append(tt.others, refused)})
			})).ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/helm/releases/shop/web", nil))
			if rec.Code != tt.status || !strings.Contains(rec.Body.String(), `"error_code":"uninstall_incomplete"`) {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestUninstallOverRESTRetriesOnceAllowed(t *testing.T) {
	api := helmtest.New(t, helmtest.ConfigMap("settings")+helmtest.Route("web"))
	api.Deny["httproutes"] = true
	if code, body := uninstallOverREST(t); code != http.StatusForbidden {
		t.Fatalf("%d %v", code, body)
	}
	delete(api.Deny, "httproutes")
	if code, body := uninstallOverREST(t); code != http.StatusOK || api.Stored() != nil {
		t.Fatalf("retry: %d %v, stored %v", code, body, api.Stored())
	}
}

func TestUninstallIncompleteErrorCapsReasons(t *testing.T) {
	incomplete := &UninstallIncompleteError{Requested: 30}
	for i := range 12 {
		incomplete.Failures = append(incomplete.Failures, fmt.Errorf("refused %02d", 11-i))
	}
	got := incomplete.Error()
	if !strings.Contains(got, "couldn't confirm deleting 12 of the 30") || !strings.Contains(got, "refused 00; refused 01") || !strings.HasSuffix(got, "refused 09; and 2 more") {
		t.Fatal(got)
	}
}

func TestRefusedHelmWriteNamesTheResource(t *testing.T) {
	rec := httptest.NewRecorder()
	writeHelmForbidden(rec, "apply Helm values", errors.New(`upgrade failed: services "web" is forbidden: User "dev" cannot patch resource "services"`))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "insufficient permissions to apply Helm values") || !strings.Contains(rec.Body.String(), `cannot patch resource`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
}

func TestUninstallPreviewReportsOnlyNamedRefusals(t *testing.T) {
	maps := helmtest.ConfigMap("one") + helmtest.ConfigMap("two")
	namespace := strings.ReplaceAll(helmtest.ConfigMap("shop"), "kind: ConfigMap", "kind: Namespace")
	for _, tt := range []struct {
		name, manifest string
		setup          func(*helmtest.API)
		refused        []string
		reviewed       []string
	}{
		{name: "one review per kind", manifest: maps, reviewed: []string{"team-a/configmaps/one"}},
		{name: "a kind refused", manifest: maps + helmtest.Route("web"), setup: func(a *helmtest.API) { a.Deny["httproutes"] = true }, refused: []string{"web"}, reviewed: []string{"team-a/configmaps/one", "team-a/httproutes/web"}},
		{name: "a Namespace is authorized inside itself", manifest: namespace, reviewed: []string{"shop/namespaces/shop"}},
		{name: "no answer is no refusal", manifest: maps, setup: func(a *helmtest.API) { a.FailReviews = true }, reviewed: []string{"team-a/configmaps/one"}},
		{name: "an unknown kind isn't reviewed", manifest: helmtest.Route("web"), setup: func(a *helmtest.API) { a.WithoutRoutes = true }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			api := helmtest.New(t, tt.manifest)
			var reviewed []string
			api.OnReview = func(h http.Header, attrs *authv1.ResourceAttributes) {
				if got := h.Get("Impersonate-User"); got != helmtest.User {
					t.Errorf("reviewed as %q, want the caller", got)
				}
				reviewed = append(reviewed, attrs.Namespace+"/"+attrs.Resource+"/"+attrs.Name)
			}
			if tt.setup != nil {
				tt.setup(api)
			}
			Initialize(nil)
			t.Cleanup(ResetTestClient)
			preview, err := GetClient(t.Context()).UninstallPreviewAsUser(t.Context(), helmtest.Namespace, helmtest.Release, &auth.User{Username: helmtest.User})
			if err != nil {
				t.Fatal(err)
			}
			var refused []string
			for _, r := range preview.Refused {
				refused = append(refused, r.Name)
			}
			slices.Sort(reviewed)
			if !slices.Equal(refused, tt.refused) || !slices.Equal(reviewed, tt.reviewed) {
				t.Errorf("refused %v, want %v; reviewed %v, want %v", refused, tt.refused, reviewed, tt.reviewed)
			}
		})
	}
}

// Without the release's Secrets a caller can't see what the release holds, so
// neither can an error.
func TestUninstallTellsNothingAboutAnUnreadableRelease(t *testing.T) {
	api := helmtest.New(t, helmtest.ConfigMap("private-settings")+helmtest.Route("private-web"))
	api.DenySecrets = true
	code, body := uninstallOverREST(t)
	if message := fmt.Sprint(body); code != http.StatusForbidden || strings.Contains(message, "private-") || body["error_code"] != nil {
		t.Errorf("%d %v", code, body)
	}
	if deleted := api.Deleted(); len(deleted) > 0 {
		t.Errorf("deleted %v", deleted)
	}
}
