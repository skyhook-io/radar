package resourceactions

import (
	"encoding/json"
	"strings"
	"testing"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
)

func TestRoutingReview(t *testing.T) {
	engine := NewDefaultEngine()
	for _, tc := range []struct {
		name    string
		service bool
		problem string
	}{
		{"selector", true, ""}, {"no-op with no Ready Pods", true, "noop"}, {"template", false, ""}, {"new pod UID", true, "drift"}, {"new service", false, "drift"},
		{"no ready pods", true, "no Ready Pods"}, {"unready published", true, "unready Pods"},
		{"missing named port", true, "named target port"}, {"lost service", false, "remove its Pods"},
		{"selector mismatch", false, "Deployment selector"}, {"paused", false, "resume"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			label := "test.io/color"
			selector := map[string]any{"app": "web", label: "blue"}
			svc := setImagesWorkload("Service", "shop", "web", "svc", "7", map[string]any{"selector": selector, "ports": []any{map[string]any{"port": int64(80), "targetPort": "http"}}})
			svc.SetAPIVersion("v1")
			dep := setImagesWorkload("Deployment", "shop", "web", "dep", "9", map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "web"}}, "template": map[string]any{"metadata": map[string]any{"labels": map[string]any{"app": "web", label: "blue"}}}})
			pod := setImagesWorkload("Pod", "shop", "green", "pod", "3", map[string]any{"containers": []any{map[string]any{"name": "web", "ports": []any{map[string]any{"name": "http", "containerPort": int64(8080)}}}}})
			pod.SetAPIVersion("v1")
			pod.SetLabels(map[string]string{"app": "web", label: "green"})
			pod.Object["status"] = map[string]any{"phase": "Running", "podIP": "10.0.0.1", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
			if !tc.service && tc.problem != "remove its Pods" {
				selector[label] = "green"
			}
			switch tc.problem {
			case "no Ready Pods", "noop":
				delete(pod.Object, "status")
			case "unready Pods":
				svc.Object["spec"].(map[string]any)["publishNotReadyAddresses"] = true
			case "named target port":
				delete(pod.Object, "spec")
			case "Deployment selector":
				dep.Object["spec"].(map[string]any)["selector"] = map[string]any{"matchLabels": map[string]any{label: "blue"}}
			case "resume":
				dep.Object["spec"].(map[string]any)["paused"] = true
			}
			cli := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
				{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices"}: "EndpointSliceList",
				{Version: "v1", Resource: "services"}:                                  "ServiceList", {Version: "v1", Resource: "pods"}: "PodList",
			}, dep, svc, pod)
			id := pkgactions.ActionDeploymentSetPodTemplateLabel
			path := []string{"spec", "template", "metadata", "labels"}
			if tc.service {
				id = pkgactions.ActionServiceSetSelectorLabel
				path = []string{"spec", "selector"}
			}
			def, ok := engine.Lookup(id)
			if !ok {
				t.Fatal(id)
			}
			call := ActionCall{Client: cli, Caller: pkgactions.CallerIdentity{User: "alice"}}
			params := json.RawMessage(`{"key":"test.io/color","value":"green"}`)
			if tc.problem == "noop" {
				params = json.RawMessage(`{"key":"test.io/color","value":"blue"}`)
			}
			target := pkgactions.TargetRef{Namespace: "shop", Name: "web"}
			preview, err := engine.Preview(ctx, def, call, pkgactions.PreviewRequest{Target: target, Parameters: params})
			if tc.problem == "noop" {
				if err != nil || len(preview.Changes) != 0 || len(preview.Warnings) != 0 {
					t.Fatalf("unexpected no-op %+v %v", preview, err)
				}
				return
			}
			if tc.problem != "" && tc.problem != "drift" {
				if err == nil || !strings.Contains(err.Error(), tc.problem) {
					t.Fatalf("expected %q, got %v", tc.problem, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(preview.Changes) != 1 || !strings.HasSuffix(preview.Changes[0].Deltas[0].Path, "/test.io~1color") || len(preview.Warnings) == 0 || (!tc.service && preview.Warnings[0].Code != "new_service_matches") {
				t.Fatalf("bad preview %+v", preview)
			}
			if tc.problem == "drift" {
				if tc.service {
					pod.SetUID("replacement")
					if _, err := cli.Resource(schema.GroupVersionResource{Version: "v1", Resource: "pods"}).Namespace("shop").Update(ctx, pod, metav1.UpdateOptions{}); err != nil {
						t.Fatal(err)
					}
				} else {
					extra := svc.DeepCopy()
					extra.SetName("extra")
					extra.SetUID("extra")
					if _, err := cli.Resource(schema.GroupVersionResource{Version: "v1", Resource: "services"}).Namespace("shop").Create(ctx, extra, metav1.CreateOptions{}); err != nil {
						t.Fatal(err)
					}
				}
			}
			result, status, _, err := engine.Execute(ctx, def, call, pkgactions.ExecuteRequest{Target: target, Parameters: params, ExecutionID: "routing-1", FromPreview: &preview.FromPreview})
			writes := 0
			for _, a := range cli.Actions() {
				if a.GetNamespace() != "shop" {
					t.Fatalf("unexpected namespace %s", a.GetNamespace())
				}
				if a.GetVerb() != "patch" {
					continue
				}
				writes++
				patch := &unstructured.Unstructured{}
				if err := json.Unmarshal(a.(clienttesting.PatchAction).GetPatch(), &patch.Object); err != nil {
					t.Fatal(err)
				}
				fields, _, _ := unstructured.NestedStringMap(patch.Object, path...)
				if len(fields) != 1 || fields[label] != "green" || patch.GetResourceVersion() == "" || patch.GetUID() == "" {
					t.Fatalf("bad patch %v", patch)
				}
			}
			if tc.problem == "drift" {
				if err == nil || err.Status != 409 || writes != 0 {
					t.Fatalf("stale approval %v %v %d", err, status, writes)
				}
				return
			}
			if err != nil || result.Outcome != pkgactions.OutcomeApplied || writes != 1 {
				t.Fatalf("unexpected %v %v %d", result, err, writes)
			}
		})
	}
}
