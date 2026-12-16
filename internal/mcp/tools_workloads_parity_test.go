package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
)

type mcpRoundTripFunc func(*http.Request) (*http.Response, error)

func (f mcpRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestMCPPatchOnlyParityForScalarAndNativeRestartTools(t *testing.T) {
	var (
		mu         sync.Mutex
		getCount   int
		patchPaths []string
	)
	cfg := &rest.Config{
		Host: "http://apiserver.test",
		Transport: mcpRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			mu.Lock()
			defer mu.Unlock()
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodGet {
				getCount++
				rec.WriteHeader(http.StatusForbidden)
				_ = json.NewEncoder(rec).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "Forbidden", "code": 403})
				return rec.Result(), nil
			}
			if r.Method == http.MethodPatch {
				patchPaths = append(patchPaths, r.URL.Path)
				_ = json.NewEncoder(rec).Encode(map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{"name": "web", "namespace": "shop", "uid": "write-uid"}})
				return rec.Result(), nil
			}
			rec.WriteHeader(http.StatusMethodNotAllowed)
			return rec.Result(), nil
		}),
	}
	dynClient, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatalf("dynamic.NewForConfig: %v", err)
	}
	if err := k8s.InitTestDynamicResourceCache(dynClient, []k8s.APIResource{
		{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true, Verbs: []string{"patch"}},
		{Group: "apps", Version: "v1", Kind: "StatefulSet", Name: "statefulsets", Namespaced: true, Verbs: []string{"patch"}},
		{Group: "apps", Version: "v1", Kind: "DaemonSet", Name: "daemonsets", Namespaced: true, Verbs: []string{"patch"}},
		{Group: "batch", Version: "v1", Kind: "CronJob", Name: "cronjobs", Namespaced: true, Verbs: []string{"patch"}},
		{Group: "argoproj.io", Version: "v1alpha1", Kind: "Rollout", Name: "rollouts", Namespaced: true, IsCRD: true, Verbs: []string{"patch"}},
	}); err != nil {
		t.Fatalf("InitTestDynamicResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	ctx := context.Background()
	r3 := int32(3)
	for _, tc := range []manageWorkloadInput{
		{Action: "scale", Kind: "deployment", Namespace: "shop", Name: "web", Replicas: &r3},
		{Action: "scale", Kind: "statefulset", Namespace: "shop", Name: "db", Replicas: &r3},
		{Action: "scale", Kind: "rollout", Namespace: "shop", Name: "canary", Replicas: &r3},
		{Action: "pause", Kind: "deployment", Namespace: "shop", Name: "web"},
		{Action: "resume", Kind: "deployment", Namespace: "shop", Name: "web"},
		{Action: "restart", Kind: "statefulset", Namespace: "shop", Name: "db"},
		{Action: "restart", Kind: "daemonset", Namespace: "shop", Name: "agent"},
	} {
		res, _, err := handleManageWorkload(ctx, nil, tc)
		if err != nil {
			t.Fatalf("manage_workload %+v failed: %v", tc, err)
		}
		if res == nil || len(res.Content) == 0 {
			t.Fatalf("manage_workload %+v returned empty result", tc)
		}
		if tc.Action == "scale" && tc.Kind == "deployment" {
			var receipt struct {
				Action, Group, Kind, Namespace, Name, UID string
				Replicas                                  int32
				ScaledAt                                  time.Time
			}
			if err := json.Unmarshal([]byte(extractText(t, res)), &receipt); err != nil ||
				receipt.Action != "scale" || receipt.UID != "write-uid" || receipt.Kind != "Deployment" || receipt.Group != "apps" ||
				receipt.Namespace != tc.Namespace || receipt.Name != tc.Name || receipt.Replicas != r3 || receipt.ScaledAt.IsZero() {
				t.Fatalf("scale response lost the patch identity: %+v, %v", receipt, err)
			}
		}
	}

	for _, action := range []string{"suspend", "resume"} {
		res, _, err := handleManageCronJob(ctx, nil, manageCronJobInput{
			Action: action, Namespace: "ops", Name: "nightly",
		})
		if err != nil {
			t.Fatalf("manage_cronjob %s failed: %v", action, err)
		}
		if res == nil || len(res.Content) == 0 {
			t.Fatalf("manage_cronjob %s returned empty result", action)
		}
	}

	if getCount != 0 {
		t.Fatalf("installed MCP PATCH-only tools issued %d GET requests, want 0", getCount)
	}
	if len(patchPaths) != 9 {
		t.Fatalf("patch count = %d, want 9 (%s)", len(patchPaths), strings.Join(patchPaths, ", "))
	}
}
