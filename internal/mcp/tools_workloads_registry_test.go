package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/rollouts"
)

func TestManageWorkloadScalePreservesMCPBoundsAndPatchOnly(t *testing.T) {
	int32p := func(v int32) *int32 { return &v }

	for _, tc := range []struct {
		name     string
		kind     string
		gvr      schema.GroupVersionResource
		listKind string
		apiRes   k8s.APIResource
		obj      *unstructured.Unstructured
		replicas int32
	}{
		{
			name:     "deployment scale to zero",
			kind:     "deployment",
			gvr:      schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"},
			listKind: "DeploymentList",
			apiRes:   k8s.APIResource{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true},
			obj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"name": "web", "namespace": "prod"},
				"spec":     map[string]any{"replicas": int64(2)},
			}},
			replicas: 0,
		},
		{
			name:     "deployment preserves MCP range above 10000",
			kind:     "deployment",
			gvr:      schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"},
			listKind: "DeploymentList",
			apiRes:   k8s.APIResource{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true},
			obj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"name": "web", "namespace": "prod"},
				"spec":     map[string]any{"replicas": int64(2)},
			}},
			replicas: 10001,
		},
		{
			name:     "statefulset accepts MaxInt32",
			kind:     "statefulset",
			gvr:      schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "statefulsets"},
			listKind: "StatefulSetList",
			apiRes:   k8s.APIResource{Group: "apps", Version: "v1", Kind: "StatefulSet", Name: "statefulsets", Namespaced: true},
			obj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "apps/v1", "kind": "StatefulSet",
				"metadata": map[string]any{"name": "web", "namespace": "prod"},
				"spec":     map[string]any{"replicas": int64(1)},
			}},
			replicas: math.MaxInt32,
		},
		{
			name:     "rollout scale",
			kind:     "rollout",
			gvr:      rollouts.GVR,
			listKind: "RolloutList",
			apiRes:   k8s.APIResource{Group: "argoproj.io", Version: "v1alpha1", Kind: "Rollout", Name: "rollouts", Namespaced: true},
			obj: &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
				"metadata": map[string]any{"name": "web", "namespace": "prod"},
				"spec":     map[string]any{"replicas": int64(2)},
			}},
			replicas: 4,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dyn := setupMCPDynamicResource(t, tc.gvr, tc.listKind, tc.apiRes, tc.obj).(*dynamicfake.FakeDynamicClient)

			res, _, err := handleManageWorkload(context.Background(), nil, manageWorkloadInput{
				Action: "scale", Kind: tc.kind, Namespace: "prod", Name: "web", Replicas: int32p(tc.replicas),
			})
			if err != nil {
				t.Fatalf("handleManageWorkload: %v", err)
			}
			body := decodeToolResult(t, res)
			if body["status"] != "ok" || body["replicas"] != float64(tc.replicas) {
				t.Fatalf("body = %v, want status=ok replicas=%d", body, tc.replicas)
			}
			if len(dyn.Actions()) != 1 || dyn.Actions()[0].GetVerb() != "patch" {
				t.Fatalf("expected 1 patch-only call, got %v", dyn.Actions())
			}
			var patch map[string]any
			if err := json.Unmarshal(dyn.Actions()[0].(clienttesting.PatchAction).GetPatch(), &patch); err != nil {
				t.Fatal(err)
			}
			if got, found, _ := unstructured.NestedFieldNoCopy(patch, "spec", "replicas"); !found || got != float64(tc.replicas) {
				t.Fatalf("patch = %v, want spec.replicas=%d", patch, tc.replicas)
			}
		})
	}

	t.Run("rejects nil, negative, and daemonset without patching", func(t *testing.T) {
		dyn := setupPauseDeployment(t, false)

		if _, _, err := handleManageWorkload(context.Background(), nil, manageWorkloadInput{
			Action: "scale", Kind: "deployment", Namespace: "prod", Name: "web",
		}); err == nil || !strings.Contains(err.Error(), "replicas is required") {
			t.Errorf("nil replicas err = %v", err)
		}

		if _, _, err := handleManageWorkload(context.Background(), nil, manageWorkloadInput{
			Action: "scale", Kind: "deployment", Namespace: "prod", Name: "web", Replicas: int32p(-1),
		}); err == nil {
			t.Error("negative replicas succeeded, want error")
		}

		if _, _, err := handleManageWorkload(context.Background(), nil, manageWorkloadInput{
			Action: "scale", Kind: "daemonset", Namespace: "prod", Name: "web", Replicas: int32p(2),
		}); err == nil || !strings.Contains(err.Error(), "DaemonSets") {
			t.Errorf("daemonset scale err = %v", err)
		}

		if len(dyn.Actions()) != 0 {
			t.Fatalf("invalid scale calls reached Kubernetes: %v", dyn.Actions())
		}
	})
}

func TestManageCronJobSuspendAndResumePatchOnly(t *testing.T) {
	cronGVR := schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"}
	for _, tc := range []struct {
		action      string
		wantSuspend bool
		wantPrefix  string
	}{
		{"suspend", true, "Suspended CronJob prod/report"},
		{"resume", false, "Resumed CronJob prod/report"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			dyn, _ := setupCronJobMCP(t)

			res, _, err := handleManageCronJob(context.Background(), nil, manageCronJobInput{
				Action: tc.action, Namespace: "prod", Name: "report",
			})
			if err != nil {
				t.Fatalf("handleManageCronJob: %v", err)
			}
			body := decodeToolResult(t, res)
			if body["status"] != "ok" || body["message"] != tc.wantPrefix {
				t.Fatalf("body = %v, want status=ok message=%q", body, tc.wantPrefix)
			}
			actions := dyn.Actions()
			if len(actions) != 1 || actions[0].GetVerb() != "patch" || actions[0].GetResource() != cronGVR {
				t.Fatalf("expected 1 patch on cronjobs, got %v", actions)
			}
			stored, err := dyn.Tracker().Get(cronGVR, "prod", "report")
			if err != nil {
				t.Fatal(err)
			}
			got, _, _ := unstructured.NestedBool(stored.(*unstructured.Unstructured).Object, "spec", "suspend")
			if got != tc.wantSuspend {
				t.Fatalf("spec.suspend = %v, want %v", got, tc.wantSuspend)
			}
		})
	}
}

func TestManageWorkloadRestartThroughRegistry(t *testing.T) {
	t.Run("paused deployment fails with resume guidance", func(t *testing.T) {
		dyn := setupPauseDeployment(t, true)
		_, _, err := handleManageWorkload(context.Background(), nil, manageWorkloadInput{
			Action: "restart", Kind: "deployment", Namespace: "prod", Name: "web",
		})
		if !errors.Is(err, k8score.ErrRestartPaused) || !strings.Contains(err.Error(), "action=resume") {
			t.Fatalf("err = %v, want ErrRestartPaused with action=resume", err)
		}
		if pausePatches(dyn) != 0 {
			t.Fatalf("paused deployment was patched: %v", dyn.Actions())
		}
	})

	t.Run("statefulset restart stays patch-only", func(t *testing.T) {
		stsGVR := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "statefulsets"}
		sts := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "StatefulSet",
			"metadata": map[string]any{"name": "db", "namespace": "prod"},
			"spec":     map[string]any{},
		}}
		dyn := setupMCPDynamicResource(t, stsGVR, "StatefulSetList", k8s.APIResource{
			Group: "apps", Version: "v1", Kind: "StatefulSet", Name: "statefulsets", Namespaced: true,
		}, sts).(*dynamicfake.FakeDynamicClient)

		res, _, err := handleManageWorkload(context.Background(), nil, manageWorkloadInput{
			Action: "restart", Kind: "statefulset", Namespace: "prod", Name: "db",
		})
		if err != nil {
			t.Fatalf("handleManageWorkload: %v", err)
		}
		body := decodeToolResult(t, res)
		if body["status"] != "ok" {
			t.Fatalf("body = %v", body)
		}
		if len(dyn.Actions()) != 1 || dyn.Actions()[0].GetVerb() != "patch" {
			t.Fatalf("expected 1 patch-only call, got %v", dyn.Actions())
		}
	})
}
