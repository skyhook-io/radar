package server

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/resourceactions"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func TestCapabilitiesPublishesReviewedActionsAndLegacyFeature(t *testing.T) {
	t.Run("default server advertises live reviewable actions and legacy flag", func(t *testing.T) {
		resp := get(t, "/api/capabilities")
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		var caps k8s.Capabilities
		if err := json.NewDecoder(resp.Body).Decode(&caps); err != nil {
			t.Fatalf("decode capabilities: %v", err)
		}
		if !caps.Features.ReviewedWorkloadActions {
			t.Fatal("features.reviewedWorkloadActions = false, want true")
		}
		if !caps.Features.ReviewedRoutingActions {
			t.Fatal("features.reviewedRoutingActions = false, want true")
		}
		if !caps.Features.ReviewedContainerResources {
			t.Fatal("features.reviewedContainerResources = false, want true")
		}
		if !caps.Features.ReviewedActionAccess {
			t.Fatal("features.reviewedActionAccess = false, want true")
		}
		if caps.ReviewedActions == nil {
			t.Fatal("reviewedActions is nil")
		}
		want := resourceactions.Default().ReviewedCapability()
		if caps.ReviewedActions.ContractVersion != pkgactions.ContractVersion {
			t.Fatalf("contractVersion = %d, want %d", caps.ReviewedActions.ContractVersion, pkgactions.ContractVersion)
		}
		if !slices.Equal(caps.ReviewedActions.Actions, want.Actions) {
			t.Fatalf("reviewedActions.actions = %v, want %v", caps.ReviewedActions.Actions, want.Actions)
		}
		for _, actionID := range []pkgactions.ActionID{
			pkgactions.ActionDeploymentSetPodTemplateLabel,
			pkgactions.ActionServiceSetSelectorLabel,
			pkgactions.ActionDeploymentSetContainerResources,
		} {
			if !slices.Contains(caps.ReviewedActions.Actions, actionID) {
				t.Fatalf("reviewedActions.actions missing %q: %v", actionID, caps.ReviewedActions.Actions)
			}
		}
	})

	t.Run("projection is computed from the server's live registry", func(t *testing.T) {
		customReg := resourceactions.NewRegistry()
		scaleEntry, ok := resourceactions.Default().LookupByID(pkgactions.ActionDeploymentScale)
		if !ok {
			t.Fatal("missing default deployment scale entry")
		}
		if err := customReg.Register(scaleEntry); err != nil {
			t.Fatal(err)
		}
		s := &Server{actionRegistry: customReg}
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/capabilities", nil)
		s.handleCapabilities(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		var caps k8s.Capabilities
		if err := json.Unmarshal(w.Body.Bytes(), &caps); err != nil {
			t.Fatal(err)
		}
		if caps.ReviewedActions == nil || !slices.Equal(caps.ReviewedActions.Actions, []pkgactions.ActionID{pkgactions.ActionDeploymentScale}) {
			t.Fatalf("reviewedActions = %+v, want only %q", caps.ReviewedActions, pkgactions.ActionDeploymentScale)
		}
	})
}

func TestManualScaleZeroVsMissingNullAndBounds(t *testing.T) {
	t.Run("explicit zero scales to zero with a single patch", func(t *testing.T) {
		for _, tc := range []struct {
			kind, version, pathKind string
		}{
			{"Deployment", "apps/v1", "deployments"},
			{"StatefulSet", "apps/v1", "statefulsets"},
			{"Rollout", "argoproj.io/v1alpha1", "rollouts"},
		} {
			t.Run(tc.kind, func(t *testing.T) {
				obj := reviewedDeployment()
				obj.SetKind(tc.kind)
				obj.SetAPIVersion(tc.version)
				obj.Object["spec"] = map[string]any{"replicas": int64(3)}
				router, dyn := reviewedRestartRouter(t, obj)

				req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/"+tc.pathKind+"/prod/web/scale", strings.NewReader(`{"replicas":0}`))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)

				if w.Code != http.StatusOK {
					t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
				}
				var out map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
					t.Fatal(err)
				}
				if out["message"] != "Workload scaled" || out["replicas"] != float64(0) {
					t.Fatalf("unexpected body: %v", out)
				}
				actions := dyn.Actions()
				if len(actions) != 1 || actions[0].GetVerb() != "patch" {
					t.Fatalf("expected single patch-only call, got %v", actions)
				}
				var patch map[string]any
				if err := json.Unmarshal(actions[0].(clienttesting.PatchAction).GetPatch(), &patch); err != nil {
					t.Fatal(err)
				}
				if got, found, _ := unstructured.NestedFieldNoCopy(patch, "spec", "replicas"); !found || got != float64(0) {
					t.Fatalf("patch = %v, want spec.replicas=0", patch)
				}
			})
		}
	})

	t.Run("missing, null, negative, over-cap, and invalid bodies are rejected without touching Kubernetes", func(t *testing.T) {
		router, dyn := reviewedRestartRouter(t, reviewedDeployment())
		for _, body := range []string{
			``,
			`null`,
			`{}`,
			`{"replicas":null}`,
			`{"replicas":-1}`,
			`{"replicas":10001}`,
			`{"replicas":"0"}`,
		} {
			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/deployments/prod/web/scale", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest {
				t.Errorf("body %q: status = %d, want 400 (body %s)", body, w.Code, w.Body.String())
			}
		}

		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/daemonsets/prod/web/scale", strings.NewReader(`{"replicas":2}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("daemonset scale: status = %d, want 400", w.Code)
		}

		if len(dyn.Actions()) != 0 {
			t.Fatalf("rejected scale requests reached Kubernetes: %v", dyn.Actions())
		}
	})

	t.Run("extra fields remain tolerated for existing manual scale callers", func(t *testing.T) {
		obj := reviewedDeployment()
		obj.Object["spec"] = map[string]any{"replicas": int64(2)}
		router, dyn := reviewedRestartRouter(t, obj)

		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/deployments/prod/web/scale", strings.NewReader(`{"replicas":4,"extra":true}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		if len(dyn.Actions()) != 1 || dyn.Actions()[0].GetVerb() != "patch" {
			t.Fatalf("expected single patch, got %v", dyn.Actions())
		}
	})
}

func TestManualCronJobSuspendAndResumePatchOnlyAndAsCaller(t *testing.T) {
	cronGVR := schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"}
	for _, tc := range []struct {
		action      string
		wantSuspend bool
		wantMessage string
	}{
		{"suspend", true, "CronJob suspended"},
		{"resume", false, "CronJob resumed"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			cj := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "batch/v1", "kind": "CronJob",
				"metadata": map[string]any{"name": "nightly", "namespace": "prod", "uid": "cj-1", "resourceVersion": "3"},
				"spec":     map[string]any{"suspend": !tc.wantSuspend},
			}}
			router, dyn := reviewedRestartRouter(t, cj)

			req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/cronjobs/prod/nightly/"+tc.action, nil)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
			}
			var out map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out["message"] != tc.wantMessage {
				t.Fatalf("message = %q, want %q", out["message"], tc.wantMessage)
			}
			actions := dyn.Actions()
			if len(actions) != 1 || actions[0].GetVerb() != "patch" || actions[0].GetResource() != cronGVR {
				t.Fatalf("expected 1 patch on batch/v1 cronjobs, got %v", actions)
			}
		})
	}

	t.Run("patches as impersonated caller", func(t *testing.T) {
		cj := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "batch/v1", "kind": "CronJob",
			"metadata": map[string]any{"name": "nightly", "namespace": "prod"},
			"spec":     map[string]any{"suspend": false},
		}}
		_, dyn := reviewedRestartRouter(t, cj)
		var calls []string
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls = append(calls, r.Method+" "+r.URL.Path+" as "+r.Header.Get("Impersonate-User"))
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(cj)
		}))
		t.Cleanup(api.Close)
		if _, err := k8s.InstallTestServingConnection("cronjob-caller", &rest.Config{Host: api.URL}, dyn, appsDiscovery()); err != nil {
			t.Fatal(err)
		}
		router := chi.NewRouter()
		(&Server{listenAddress: "0.0.0.0"}).setupAppRoutes(router)
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/cronjobs/prod/nightly/suspend", nil)
		req = req.WithContext(auth.ContextWithUser(req.Context(), &auth.User{Username: "alice"}))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
		}
		want := []string{"PATCH /apis/batch/v1/namespaces/prod/cronjobs/nightly as alice"}
		if !slices.Equal(calls, want) || len(dyn.Actions()) != 0 {
			t.Fatalf("calls = %v (want %v), shared-client actions = %v", calls, want, dyn.Actions())
		}
	})
}

func TestWorkloadActionFailedInitialGETAuditsNoWrite(t *testing.T) {
	router, _ := reviewedRestartRouter(t) // no deployment in fake tracker -> GET 404
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(prev) })

	token := strings.Repeat("ab", 32)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/workloads/Deployment/prod/web/actions/execute",
		strings.NewReader(`{"action":"scale","parameters":{"replicas":2},"uid":"uid-1","reviewToken":"`+token+`"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 (body %s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"error_code":"workload_not_found"`) {
		t.Fatalf("body = %s, want workload_not_found", w.Body.String())
	}
	if !strings.Contains(buf.String(), `outcome="no-write"`) {
		t.Fatalf("audit log = %q, want outcome=\"no-write\"", buf.String())
	}
}
