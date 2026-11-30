package resourceactions

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

func testSizingDeployment() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"namespace":       "shop",
			"name":            "checkout",
			"uid":             "uid-deploy-1",
			"resourceVersion": "7",
			"generation":      int64(4),
		},
		"spec": map[string]any{
			"replicas": int64(3),
			"strategy": map[string]any{
				"type": "RollingUpdate",
			},
			"template": map[string]any{
				"spec": map[string]any{
					"initContainers": []any{
						map[string]any{"name": "init", "image": "init:1"},
					},
					"containers": []any{
						map[string]any{
							"name":  "proxy",
							"image": "proxy:1",
							"resources": map[string]any{
								"limits": map[string]any{"memory": "64Mi"},
							},
						},
						map[string]any{
							"name":  "api",
							"image": "checkout:1",
							"resources": map[string]any{
								"requests": map[string]any{"cpu": "250m", "memory": "128Mi"},
								"limits":   map[string]any{"cpu": "1", "memory": "256Mi", "example.com/device": "1"},
							},
						},
						map[string]any{
							"name":  "metrics",
							"image": "metrics:1",
						},
					},
				},
			},
		},
	}}
}

func previewSizing(t *testing.T, obj *unstructured.Unstructured, rawParams string) (*pkgactions.PreviewResponse, *Error) {
	t.Helper()
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(
		runtime.NewScheme(),
		map[schema.GroupVersionResource]string{gvr: "DeploymentList"},
		obj.DeepCopy(),
	)
	def, ok := DefaultEngine().Lookup(pkgactions.ActionDeploymentSetContainerResources)
	if !ok {
		t.Fatal("missing ActionDeploymentSetContainerResources")
	}
	return DefaultEngine().Preview(context.Background(), def, ActionCall{
		Client: dyn,
		Caller: pkgactions.CallerIdentity{User: "alice", Groups: []string{"ops"}},
	}, pkgactions.PreviewRequest{
		Target:     pkgactions.TargetRef{Namespace: obj.GetNamespace(), Name: obj.GetName()},
		Parameters: json.RawMessage(rawParams),
	})
}

func TestContainerResourcesDigestBindsMaterialStateAndIgnoresRV(t *testing.T) {
	baseObj := testSizingDeployment()
	baseParams := `{"container":"api","resource":"memory","limit":"512Mi"}`
	basePrev, err := previewSizing(t, baseObj, baseParams)
	if err != nil {
		t.Fatalf("base preview failed: %v", err)
	}
	if len(basePrev.Changes) != 1 || len(basePrev.Changes[0].Deltas) != 1 {
		t.Fatalf("changes = %+v, want 1 delta", basePrev.Changes)
	}
	delta := basePrev.Changes[0].Deltas[0]
	if delta.Path != "/spec/template/spec/containers/1/resources/limits/memory" || delta.Before != "256Mi" || delta.After != "512Mi" {
		t.Fatalf("delta = %+v", delta)
	}
	const wantGolden = "v1:sha256:ed8d63da332cea8939110427566a4bd87853251bba7554e05852959e0724fc39"
	if basePrev.FromPreview.Digest != wantGolden {
		t.Fatalf("digest = %s, want golden vector %s", basePrev.FromPreview.Digest, wantGolden)
	}

	// Status-only RV churn must NOT change the digest.
	rvOnly := baseObj.DeepCopy()
	rvOnly.SetResourceVersion("99")
	rvPrev, err := previewSizing(t, rvOnly, baseParams)
	if err != nil || rvPrev.FromPreview.Digest != basePrev.FromPreview.Digest {
		t.Fatalf("RV churn changed digest: err=%v got=%s want=%s", err, rvPrev.FromPreview.Digest, basePrev.FromPreview.Digest)
	}

	// Equivalent canonical unit spelling produces the exact same digest.
	equivPrev, err := previewSizing(t, baseObj, `{"container":"api","resource":"memory","limit":"0.5Gi"}`)
	if err != nil || equivPrev.FromPreview.Digest != basePrev.FromPreview.Digest {
		t.Fatalf("equivalent unit changed digest: err=%v got=%s want=%s", err, equivPrev.FromPreview.Digest, basePrev.FromPreview.Digest)
	}

	// Explicitly specifying the unchanged request changes the intended write parameters and digest.
	withReqPrev, err := previewSizing(t, baseObj, `{"container":"api","resource":"memory","request":"128Mi","limit":"512Mi"}`)
	if err != nil || withReqPrev.FromPreview.Digest == basePrev.FromPreview.Digest {
		t.Fatalf("explicit request parameter did not change digest: err=%v digest=%s", err, withReqPrev.FromPreview.Digest)
	}

	// Material rollout state or checked value drift must change the digest.
	for _, tc := range []struct {
		name   string
		mutate func(*unstructured.Unstructured)
	}{
		{"uid", func(o *unstructured.Unstructured) { o.SetUID("uid-deploy-2") }},
		{"replicas", func(o *unstructured.Unstructured) { _ = unstructured.SetNestedField(o.Object, int64(5), "spec", "replicas") }},
		{"strategy", func(o *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(o.Object, "Recreate", "spec", "strategy", "type")
		}},
		{"retained_request_drifted", func(o *unstructured.Unstructured) {
			containers := o.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)
			api := containers[1].(map[string]any)
			_ = unstructured.SetNestedField(api, "256Mi", "resources", "requests", "memory")
		}},
		{"already_applied_limit", func(o *unstructured.Unstructured) {
			containers := o.Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)
			api := containers[1].(map[string]any)
			_ = unstructured.SetNestedField(api, "512Mi", "resources", "limits", "memory")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mut := baseObj.DeepCopy()
			tc.mutate(mut)
			prev, pErr := previewSizing(t, mut, baseParams)
			if pErr != nil {
				t.Fatalf("%s preview failed: %v", tc.name, pErr)
			}
			if prev.FromPreview.Digest == basePrev.FromPreview.Digest {
				t.Fatalf("%s mutation did not change digest %s", tc.name, prev.FromPreview.Digest)
			}
		})
	}
}

func TestContainerResourcesStrategicMergePatchShape(t *testing.T) {
	raw, err := buildContainerResourcesStrategicMergePatch("uid-1", "11", pkgactions.ContainerResourcesParams{
		Container: "api",
		Resource:  "memory",
		Limit:     "512Mi",
	})
	if err != nil {
		t.Fatalf("build patch: %v", err)
	}
	s := string(raw)
	for _, want := range []string{`"uid":"uid-1"`, `"resourceVersion":"11"`, `"name":"api"`, `"limits":{"memory":"512Mi"}`} {
		if !strings.Contains(s, want) {
			t.Errorf("patch missing %s: %s", want, s)
		}
	}
	if strings.Contains(s, `"requests"`) {
		t.Errorf("limit-only patch must omit requests: %s", s)
	}
}
