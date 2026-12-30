package resourceactions

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
)

func TestRoutingReview(t *testing.T) {
	engine := NewDefaultEngine()
	id := pkgactions.ActionServiceRouteToDeployment
	def, ok := engine.Lookup(id)
	if !ok {
		t.Fatal(id)
	}
	for _, tc := range []struct{ name, problem string }{
		{"selector", ""}, {"no change", "noop"}, {"numeric", ""}, {"empty value", ""},
		{"new generation", "drift"}, {"new unready Pod", "drift"}, {"capacity drop", ""}, {"same source owner", ""}, {"sidecar", ""},
		{"wrong address", "no Ready Pods"}, {"secondary address", ""},
		{"new Pod UID", "drift"}, {"new current match", "drift"}, {"changed spec", "drift"},
		{"no ready pods", "no Ready Pods"}, {"missing named port", "lacks a declared target"},
		{"numeric mismatch", "lacks a declared target"}, {"wrong protocol", "lacks a declared target"},
		{"unready stranger", "no verifiable"}, {"other deployment", "does not belong"},
		{"recreated RS", "replaced ReplicaSet"}, {"template mismatch", "Pod template"},
		{"headless", "ClusterIP"}, {"external", "ClusterIP"}, {"local", "ClusterIP"}, {"dual stack", "ClusterIP"},
		{"publish unready", "ClusterIP"}, {"missing key", "existing Service selector"},
		{"revision pin", "revision-pinned"}, {"deleting", "terminating"}, {"controlled", "controller-owned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			label := "test.io/color"
			value := "green"
			if tc.name == "empty value" {
				value = ""
			}
			selector := map[string]any{"app": "web", label: "blue"}
			port := map[string]any{"port": int64(80), "targetPort": "http"}
			spec := map[string]any{"type": "ClusterIP", "clusterIP": "10.0.0.5", "selector": selector, "ports": []any{port}}
			svc := setImagesWorkload("Service", "shop", "web", "svc", "7", spec)
			svc.SetAPIVersion("v1")
			templateLabels := map[string]any{"app": "web", label: value}
			podSpec := map[string]any{"containers": []any{map[string]any{"name": "web", "ports": []any{map[string]any{"name": "http", "containerPort": int64(8080)}}}}}
			dep := setImagesWorkload("Deployment", "shop", "web", "dep", "9", map[string]any{"template": map[string]any{"metadata": map[string]any{"labels": templateLabels}, "spec": podSpec}})
			rs := setImagesWorkload("ReplicaSet", "shop", "web-v2", "rs", "8", map[string]any{})
			rs.SetOwnerReferences([]metav1.OwnerReference{*metav1.NewControllerRef(dep, dep.GroupVersionKind())})
			pod := setImagesWorkload("Pod", "shop", "green", "pod", "3", podSpec)
			pod.SetOwnerReferences([]metav1.OwnerReference{*metav1.NewControllerRef(rs, rs.GroupVersionKind())})
			pod.SetAPIVersion("v1")
			pod.SetLabels(map[string]string{"app": "web", label: value})
			pod.Object["status"] = map[string]any{"phase": "Running", "podIP": "10.0.0.1", "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}
			objects := []runtime.Object{dep, rs, svc, pod}
			switch tc.name {
			case "sidecar":
				podSpec["initContainers"] = []any{map[string]any{"name": "proxy", "restartPolicy": "Always", "ports": []any{map[string]any{"name": "http", "containerPort": int64(8080)}}}}
				podSpec["containers"] = []any{map[string]any{"name": "web"}}
			case "wrong address", "secondary address":
				spec["clusterIP"] = "fd00::1"
				if tc.name == "secondary address" {
					pod.Object["status"].(map[string]any)["podIPs"] = []any{map[string]any{"ip": "10.0.0.1"}, map[string]any{"ip": "fd00::2"}}
				}
			case "same source owner":
				old := pod.DeepCopy()
				old.SetLabels(map[string]string{"app": "web", label: "blue"})
				old.SetName("old")
				old.SetUID("old")
				old.SetOwnerReferences([]metav1.OwnerReference{*metav1.NewControllerRef(rs, rs.GroupVersionKind())})
				objects = append(objects, old)
			case "capacity drop":
				for _, name := range []string{"old-a", "old-b", "pending"} {
					other := pod.DeepCopy()
					other.SetName(name)
					other.SetUID(types.UID(name))
					if name == "pending" {
						delete(other.Object, "status")
					} else {
						other.SetOwnerReferences(nil)
						other.SetLabels(map[string]string{"app": "web", label: "blue"})
					}
					objects = append(objects, other)
				}
			case "no ready pods", "no change":
				delete(pod.Object, "status")
			case "missing named port":
				delete(pod.Object, "spec")
			case "numeric":
				port["targetPort"] = int64(8080)
			case "numeric mismatch":
				port["targetPort"] = int64(9090)
			case "wrong protocol":
				port["protocol"] = "UDP"
			case "template mismatch":
				templateLabels[label] = "other"
			case "recreated RS":
				rs.SetUID("replacement")
			case "other deployment":
				dep.SetUID("other")
			case "unready stranger":
				other := pod.DeepCopy()
				other.SetName("other")
				other.SetUID("other")
				other.SetOwnerReferences(nil)
				delete(other.Object, "status")
				objects = append(objects, other)
			case "headless":
				spec["clusterIP"] = "None"
			case "external":
				spec["type"] = "LoadBalancer"
			case "local":
				spec["internalTrafficPolicy"] = "Local"
			case "dual stack":
				spec["ipFamilies"] = []any{"IPv4", "IPv6"}
			case "publish unready":
				spec["publishNotReadyAddresses"] = true
			case "missing key":
				delete(selector, label)
			case "revision pin":
				selector["pod-template-hash"] = "v2"
			case "deleting":
				now := metav1.Now()
				svc.SetDeletionTimestamp(&now)
			case "controlled":
				svc.SetOwnerReferences(rs.GetOwnerReferences())
			}
			cli := dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), objects...)
			call := ActionCall{Client: cli, Caller: pkgactions.CallerIdentity{User: "alice"}}
			if tc.problem == "noop" {
				value = "blue"
			}
			params, _ := json.Marshal(pkgactions.ServiceSelectorParams{Key: label, Value: value, Deployment: "web"})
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
			expected := "from 0 to 1"
			if tc.name == "same source owner" {
				expected = "from 1 to 1"
				if !strings.Contains(preview.Summary, "ReplicaSet/web-v2") {
					t.Fatal(preview.Summary)
				}
			}
			if tc.name == "capacity drop" {
				expected = "from 2 to 1"
				if len(preview.Warnings) == 0 || !strings.Contains(preview.Warnings[0].Message, "Fewer Ready Pods") || !strings.Contains(preview.Summary, "old-a") || !strings.Contains(preview.Summary, "without a Ready address: 1") {
					t.Fatalf("incomplete risk summary %+v", preview)
				}
			}
			for _, action := range cli.Actions() {
				if act, ok := action.(clienttesting.ListAction); ok && act.GetResource().Resource == "pods" {
					sel := act.GetListRestrictions().Labels
					if !sel.Matches(labels.Set{"app": "web", label: "blue"}) || !sel.Matches(labels.Set{"app": "web", label: value}) || sel.Matches(labels.Set{"app": "other", label: value}) || sel.Matches(labels.Set{"app": "web", label: "red"}) || sel.Matches(labels.Set{"app": "web"}) {
						t.Fatalf("incorrect combined selector %s", sel)
					}
				}
			}
			if len(preview.Changes) != 1 || !strings.HasSuffix(preview.Changes[0].Deltas[0].Path, "/test.io~1color") || len(preview.Warnings) != 1 || preview.Warnings[0].Code != "routing_change" || !strings.Contains(preview.Summary, "Deployment web") || !strings.Contains(preview.Summary, expected) {
				t.Fatalf("bad preview %+v", preview)
			}
			pods := cli.Resource(schema.GroupVersionResource{Version: "v1", Resource: "pods"}).Namespace("shop")
			switch tc.name {
			case "same source owner":
				old, err := pods.Get(ctx, "old", metav1.GetOptions{})
				if err != nil {
					t.Fatal(err)
				}
				old.SetUID("new-source-id")
				if _, err := pods.Update(ctx, old, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			case "new generation":
				dep.SetGeneration(2)
				if _, err := cli.Resource(schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}).Namespace("shop").Update(ctx, dep, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			case "new unready Pod":
				other := pod.DeepCopy()
				other.SetName("pending")
				other.SetUID("pending")
				delete(other.Object, "status")
				if _, err := pods.Create(ctx, other, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			case "new Pod UID":
				pod.SetUID("replacement")
				if _, err := pods.Update(ctx, pod, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			case "new current match":
				other := pod.DeepCopy()
				other.SetName("other")
				other.SetUID("other")
				other.SetOwnerReferences(nil)
				other.SetLabels(map[string]string{"app": "web", label: "blue"})
				if _, err := pods.Create(ctx, other, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			case "changed spec":
				spec["sessionAffinity"] = "ClientIP"
				if _, err := cli.Resource(schema.GroupVersionResource{Version: "v1", Resource: "services"}).Namespace("shop").Update(ctx, svc, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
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
				fields, _, _ := unstructured.NestedStringMap(patch.Object, "spec", "selector")
				if !maps.Equal(fields, map[string]string{label: value}) || patch.GetResourceVersion() == "" || patch.GetUID() == "" {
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
