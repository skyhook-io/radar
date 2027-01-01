package helm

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
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/errorlog"
	"github.com/skyhook-io/radar/internal/helm/helmtest"
	"github.com/skyhook-io/radar/internal/k8s"
	"helm.sh/helm/v3/pkg/release"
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
			want:    []string{"Helm couldn't delete 1 of the 3 resources it tried. The other 2 are deleted or being deleted", `cannot delete resource "httproutes"`, "Helm still has the release and its history"},
			deleted: []string{"configmaps/flags", "configmaps/settings"},
		},
		{
			name:   "all refused",
			setup:  func(a *helmtest.API) { a.Deny["httproutes"], a.Deny["configmaps"] = true, true },
			status: http.StatusForbidden,
			want:   []string{"Helm couldn't delete 3 of the 3 resources it tried. Helm still has the release", `"flags" is forbidden`, `"settings" is forbidden`, `"web" is forbidden`},
		},
		{
			name: "refused and failed",
			setup: func(a *helmtest.API) {
				a.Deny["httproutes"] = true
				a.Break["configmaps/flags"] = "storage unavailable, password=hunter2hunter2"
			},
			status:  http.StatusInternalServerError,
			want:    []string{"couldn't confirm deleting 2 of the 3 resources", "ConfigMap team-a/flags: ", "storage unavailable", `cannot delete resource "httproutes"`},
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
			api.OnRequest = func(r *http.Request) {
				if got := r.Header.Get("Impersonate-User"); got != helmtest.User {
					t.Errorf("%s %s as %q, want the caller", r.Method, r.URL.Path, got)
				}
			}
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

func TestUninstallMentionsHooksOnlyWhenTheyRunAgain(t *testing.T) {
	hook := &release.Hook{Name: "drop-db", Events: []release.HookEvent{release.HookPreDelete}, DeletePolicies: []release.HookDeletePolicy{release.HookFailed}}
	other := &release.Hook{Name: "seed-db", Events: []release.HookEvent{release.HookPostDelete}, DeletePolicies: []release.HookDeletePolicy{release.HookFailed}}
	recreated := "That also deletes anything recreated under the same names."
	for _, tt := range []struct {
		name    string
		hook    *release.Hook
		missing bool
		end     string
	}{
		{"pre-delete hook", hook, false, "then uninstall again. That also reruns pre-delete hooks and deletes anything recreated under the same names."},
		{"another hook", other, false, "then uninstall again. " + recreated},
		{"pre-delete hook, nothing deleted", hook, true, "then uninstall again. That also reruns pre-delete hooks."},
		{"another hook, nothing deleted", other, true, "then uninstall again."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			api := helmtest.New(t, helmtest.ConfigMap("settings")+helmtest.Route("web"), tt.hook)
			api.Deny["httproutes"], api.WithoutRoutes = true, tt.missing
			_, body := uninstallOverREST(t)
			if got, _ := body["error"].(string); !strings.HasSuffix(got, tt.end) {
				t.Errorf("got %q, want it to end %q", got, tt.end)
			}
		})
	}
	if got := (&UninstallIncompleteError{Requested: 1}).RetryEffects(); !strings.Contains(got, "pre-delete hooks") {
		t.Errorf("unknown hooks left out: %q", got)
	}
}

func TestUninstallOverRESTRetriesOnceAllowed(t *testing.T) {
	api := helmtest.New(t, helmtest.ConfigMap("settings")+helmtest.Route("web"))
	api.Deny["httproutes"] = true
	if code, body := uninstallOverREST(t); code != http.StatusForbidden {
		t.Fatalf("%d %v", code, body)
	}
	delete(api.Deny, "httproutes")
	var mu sync.Mutex
	var retried []string
	api.OnDelete = func(resource string) {
		mu.Lock()
		defer mu.Unlock()
		retried = append(retried, resource)
	}
	if code, body := uninstallOverREST(t); code != http.StatusOK || api.Stored() != nil {
		t.Fatalf("retry: %d %v, stored %v", code, body, api.Stored())
	}
	if want := []string{"configmaps", "httproutes", "secrets"}; !slices.Equal(retried, want) {
		t.Errorf("retry deleted %v, want %v", retried, want)
	}
	if want := []string{"configmaps/settings", "httproutes/web"}; !slices.Equal(api.Deleted(), want) {
		t.Errorf("deleted %v, want %v", api.Deleted(), want)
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

// A post-delete hook can be refused after Helm removed everything else.
func TestUninstallKeepsWhatHelmDidBeforeABlockedHook(t *testing.T) {
	rec := httptest.NewRecorder()
	writeUninstallError(rec, errors.New(`uninstall failed: uninstallation completed with 1 error(s): hook failed: Blocked in Radar: you can't change anything, open a shell or forward a port in namespace "radar" here. Use Helm or kubectl, or ask a cluster admin.`))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "uninstallation completed") || strings.Contains(rec.Body.String(), "insufficient permissions") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestRefusedHelmWriteNamesTheResource(t *testing.T) {
	rec := httptest.NewRecorder()
	writeHelmForbidden(rec, "apply Helm values", errors.New(`upgrade failed: services "web" is forbidden: User "dev" cannot patch resource "services"`))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "insufficient permissions to apply Helm values") || !strings.Contains(rec.Body.String(), `cannot patch resource`) {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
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

// Radar hands Helm one resource at a time, so it has to keep Helm's rule:
// one kind's deletes overlap, and finish before the next kind starts.
func TestUninstallFinishesOneKindBeforeTheNext(t *testing.T) {
	manifest := ""
	for i := range 4 {
		manifest += helmtest.Route(fmt.Sprintf("r%d", i)) + helmtest.ConfigMap(fmt.Sprintf("c%d", i))
	}
	api := helmtest.New(t, manifest)
	var mu sync.Mutex
	running, most := map[string]int{}, map[string]int{}
	var order []string
	api.OnDelete = func(resource string) {
		if resource == "secrets" {
			return
		}
		mu.Lock()
		if !slices.Contains(order, resource) {
			order = append(order, resource)
		}
		running[resource]++
		most[resource] = max(most[resource], running[resource])
		if running["configmaps"] > 0 && running["httproutes"] > 0 {
			t.Error("two kinds were being deleted at once")
		}
		mu.Unlock()
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		running[resource]--
		mu.Unlock()
	}
	if code, body := uninstallOverREST(t); code != http.StatusOK {
		t.Fatalf("%d %v", code, body)
	}
	if want := []string{"configmaps", "httproutes"}; !slices.Equal(order, want) {
		t.Errorf("kinds deleted in order %v, Helm's is %v", order, want)
	}
	if most["configmaps"] < 2 || most["httproutes"] < 2 || len(api.Deleted()) != 8 {
		t.Errorf("overlapping deletes per kind: %v, deleted %v", most, api.Deleted())
	}
}
