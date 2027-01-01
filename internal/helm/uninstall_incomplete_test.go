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
	"github.com/skyhook-io/radar/internal/helm/helmtest"
	"helm.sh/helm/v3/pkg/release"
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
			want:    []string{"1 of 3 resources couldn't be deleted. The rest are deleted or being deleted", `cannot delete resource "httproutes"`, "still in Helm's list"},
			deleted: []string{"configmaps/flags", "configmaps/settings"},
		},
		{
			name:   "all refused",
			setup:  func(a *helmtest.API) { a.Deny["httproutes"], a.Deny["configmaps"] = true, true },
			status: http.StatusForbidden,
			want:   []string{"3 of 3 resources couldn't be deleted. The release is still", `"flags" is forbidden`, `"settings" is forbidden`, `"web" is forbidden`},
		},
		{
			name: "refused and failed",
			setup: func(a *helmtest.API) {
				a.Deny["httproutes"] = true
				a.Break["configmaps/flags"] = "storage unavailable, password=hunter2hunter2"
			},
			status:  http.StatusInternalServerError,
			want:    []string{"2 of 3 resources", "storage unavailable", `cannot delete resource "httproutes"`},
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
	if !strings.Contains(got, "12 of the release's 30") || !strings.Contains(got, "refused 00; refused 01") || !strings.HasSuffix(got, "refused 09; and 2 more") {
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

func TestUninstallPreviewChecksDeleteAccess(t *testing.T) {
	maps := helmtest.ConfigMap("one") + helmtest.ConfigMap("two")
	many := ""
	for i := range maxUninstallAccessReviews + 5 {
		many += helmtest.ConfigMap(fmt.Sprintf("m%03d", i))
	}
	for _, tt := range []struct {
		name                       string
		manifest                   string
		setup                      func(*helmtest.API)
		denied, unknown, unchecked string
		reviews                    int
	}{
		{name: "allowed: one review per kind", manifest: many, reviews: 1},
		{name: "one kind denied", manifest: maps + helmtest.Route("web"), setup: func(a *helmtest.API) { a.Deny["httproutes"] = true }, denied: "web", reviews: 2},
		{name: "allowed by name only", manifest: maps, setup: func(a *helmtest.API) { a.Deny["configmaps"], a.Allow["configmaps/two"] = true, true }, denied: "one", reviews: 3},
		{name: "review fails", manifest: maps, setup: func(a *helmtest.API) { a.FailReviews = true }, unchecked: "one,two", reviews: 1},
		{name: "kind no longer served", manifest: maps + helmtest.Route("web"), setup: func(a *helmtest.API) { a.WithoutRoutes = true }, unknown: "web", reviews: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			api := helmtest.New(t, tt.manifest)
			if tt.setup != nil {
				tt.setup(api)
			}
			got := previewAsCaller(t)
			if refNames(got.CannotDelete) != tt.denied || refNames(got.UnknownKind) != tt.unknown || refNames(got.Unchecked) != tt.unchecked {
				t.Errorf("cannotDelete=%s unknownKind=%s unchecked=%s", refNames(got.CannotDelete), refNames(got.UnknownKind), refNames(got.Unchecked))
			}
			if api.Reviews() != tt.reviews {
				t.Errorf("%d reviews, want %d", api.Reviews(), tt.reviews)
			}
		})
	}

	t.Run("reviews are capped", func(t *testing.T) {
		api := helmtest.New(t, many)
		api.Deny["configmaps"] = true
		got := previewAsCaller(t)
		if api.Reviews() != maxUninstallAccessReviews || len(got.CannotDelete) != maxUninstallAccessReviews-1 || len(got.Unchecked) != 6 {
			t.Fatalf("%d reviews, %d denied, %d unchecked", api.Reviews(), len(got.CannotDelete), len(got.Unchecked))
		}
	})
}

func previewAsCaller(t *testing.T) *MCPUninstallPreview {
	t.Helper()
	Initialize(nil)
	t.Cleanup(ResetTestClient)
	got, err := GetClient(t.Context()).UninstallPreviewAsUser(t.Context(), helmtest.Namespace, helmtest.Release, &auth.User{Username: helmtest.User})
	if err != nil {
		t.Fatal(err)
	}
	return got
}
