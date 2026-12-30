package server

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
)

func TestRerunJobStatuses(t *testing.T) {
	finished := map[string]any{"conditions": []any{map[string]any{"type": "Complete", "status": "True"}}}
	for _, tc := range []struct {
		name, path, body string
		status           map[string]any
		manualSelector   bool
		createErr        error
		want             int
		wantCreated      bool
	}{
		{name: "finished", path: "migrate", status: finished, want: http.StatusOK, wantCreated: true},
		{name: "no uid", path: "migrate", body: `{}`, status: finished, want: http.StatusBadRequest},
		{name: "replaced", path: "migrate", body: `{"uid":"old"}`, status: finished, want: http.StatusConflict},
		{name: "running", path: "migrate", want: http.StatusConflict},
		{name: "own selector", path: "migrate", status: finished, manualSelector: true, want: http.StatusUnprocessableEntity},
		{name: "missing", path: "gone", status: finished, want: http.StatusNotFound},
		{name: "forbidden", path: "migrate", status: finished, createErr: apierrors.NewForbidden(schema.GroupResource{Group: "batch", Resource: "jobs"}, "", errors.New("no")), want: http.StatusForbidden, wantCreated: true},
		{name: "throttled", path: "migrate", status: finished, createErr: apierrors.NewTooManyRequests("slow down", 1), want: http.StatusTooManyRequests, wantCreated: true},
		{name: "answered by a proxy", path: "migrate", status: finished, createErr: apierrors.NewGenericServerResponse(http.StatusForbidden, "post", schema.GroupResource{Group: "batch", Resource: "jobs"}, "", "<html>blocked</html>", 0, true), want: http.StatusBadGateway, wantCreated: true},
		{name: "unknown field", path: "migrate", body: `{"name":"x"}`, status: finished, want: http.StatusBadRequest},
		{name: "JSON null", path: "migrate", body: `null`, status: finished, want: http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.body == "" {
				tc.body = `{"uid":"job-uid"}`
			}
			dyn, _ := setupTriggerCronJobTest(t)
			spec := map[string]any{"manualSelector": tc.manualSelector, "template": map[string]any{}}
			job := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "batch/v1", "kind": "Job",
				"metadata": map[string]any{"name": "migrate", "namespace": "prod", "uid": "job-uid"},
				"spec":     spec,
			}}
			if tc.status != nil {
				job.Object["status"] = tc.status
			}
			if err := dyn.Tracker().Create(triggerJobsGVR, job, "prod"); err != nil {
				t.Fatal(err)
			}
			if tc.createErr != nil {
				dyn.PrependReactor("create", "jobs", func(clienttesting.Action) (bool, runtime.Object, error) {
					return true, nil, tc.createErr
				})
			}
			router := chi.NewRouter()
			router.Post("/api/jobs/{namespace}/{name}/rerun", (&Server{}).handleRerunJob)

			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/jobs/prod/"+tc.path+"/rerun", strings.NewReader(tc.body)))

			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %s)", w.Code, tc.want, w.Body.String())
			}
			if got := createdTriggerJob(dyn) != nil; got != tc.wantCreated {
				t.Errorf("create attempted = %v, want %v", got, tc.wantCreated)
			}
		})
	}
}

func TestRerunJobRefusesANamespaceOutsideThePin(t *testing.T) {
	dyn, _ := setupTriggerCronJobTest(t)
	previous := k8s.ForceNamespaceScope
	k8s.ForceNamespaceScope = true
	k8s.SetFallbackNamespace("other")
	t.Cleanup(func() { k8s.ForceNamespaceScope = previous; k8s.SetFallbackNamespace("") })
	router := chi.NewRouter()
	router.Post("/api/jobs/{namespace}/{name}/rerun", (&Server{}).handleRerunJob)

	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/jobs/prod/migrate/rerun", strings.NewReader(`{"uid":"job-uid"}`)))

	if w.Code != http.StatusForbidden || len(dyn.Actions()) != 0 {
		t.Fatalf("status = %d, actions = %v", w.Code, dyn.Actions())
	}
}
