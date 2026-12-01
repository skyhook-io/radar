package k8score

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/strategicpatch"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/pkg/rollouts"
	"github.com/skyhook-io/radar/pkg/workloadrestart"
)

var (
	deploymentsGVR         = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	replicaSetsGVR         = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "replicasets"}
	statefulSetsGVR        = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "statefulsets"}
	daemonSetsGVR          = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"}
	controllerRevisionsGVR = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "controllerrevisions"}
)

func appsDiscovery() *ResourceDiscovery {
	rd := &ResourceDiscovery{resourceMap: map[string]APIResource{}, gvrMap: map[string]schema.GroupVersionResource{}}
	for kind, gvr := range map[string]schema.GroupVersionResource{
		"Deployment": deploymentsGVR, "ReplicaSet": replicaSetsGVR, "StatefulSet": statefulSetsGVR,
		"DaemonSet": daemonSetsGVR, "ControllerRevision": controllerRevisionsGVR,
	} {
		res := APIResource{Kind: kind, Name: gvr.Resource, Group: gvr.Group, Version: gvr.Version, Namespaced: true}
		rd.resourceMap[strings.ToLower(kind)] = res
		rd.resourceMap[gvr.Resource] = res
		rd.gvrMap[strings.ToLower(kind)] = gvr
		rd.gvrMap[gvr.Resource] = gvr
	}
	return rd
}

func newAppsClient(objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		deploymentsGVR: "DeploymentList", replicaSetsGVR: "ReplicaSetList", statefulSetsGVR: "StatefulSetList",
		daemonSetsGVR: "DaemonSetList", controllerRevisionsGVR: "ControllerRevisionList",
	}, objs...)
}

// Revision 1 is a bare container; revision 2 adds what a later deploy
// typically adds: a volume and its mount, an env var, a sidecar, and the
// restartedAt annotation kubectl rollout restart writes.
func podTemplateV1() map[string]any {
	return map[string]any{
		"metadata": map[string]any{"labels": map[string]any{"app": "web"}},
		"spec": map[string]any{
			"containers": []any{map[string]any{"name": "app", "image": "web:v1"}},
		},
	}
}

func podTemplateV2() map[string]any {
	return map[string]any{
		"metadata": map[string]any{
			"labels":      map[string]any{"app": "web"},
			"annotations": map[string]any{"kubectl.kubernetes.io/restartedAt": "2026-10-27T10:00:00Z"},
		},
		"spec": map[string]any{
			"containers": []any{
				map[string]any{
					"name":         "app",
					"image":        "web:v2",
					"env":          []any{map[string]any{"name": "FEATURE", "value": "on"}},
					"volumeMounts": []any{map[string]any{"name": "cache", "mountPath": "/cache"}},
				},
				map[string]any{"name": "proxy", "image": "envoy:v1"},
			},
			"volumes": []any{map[string]any{"name": "cache", "emptyDir": map[string]any{}}},
		},
	}
}

func withHash(template map[string]any, hash string) map[string]any {
	t := runtime.DeepCopyJSON(template)
	labels := t["metadata"].(map[string]any)["labels"].(map[string]any)
	labels["pod-template-hash"] = hash
	return t
}

func deploymentObject(template map[string]any, annotations map[string]any, mutate func(map[string]any)) *unstructured.Unstructured {
	d := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"namespace": "prod", "name": "web", "uid": "dep-uid", "resourceVersion": "42",
			"annotations": annotations,
		},
		"spec": map[string]any{
			"replicas": int64(2),
			"selector": map[string]any{"matchLabels": map[string]any{"app": "web"}},
			"template": runtime.DeepCopyJSON(template),
		},
	}}
	if mutate != nil {
		mutate(d.Object)
	}
	return d
}

func deploymentReplicaSet(name, revision, hash string, template map[string]any, annotations map[string]any) *unstructured.Unstructured {
	ann := map[string]any{"deployment.kubernetes.io/revision": revision}
	for k, v := range annotations {
		ann[k] = v
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "ReplicaSet",
		"metadata": map[string]any{
			"namespace": "prod", "name": name, "annotations": ann,
			"labels": map[string]any{"app": "web", "pod-template-hash": hash},
			"ownerReferences": []any{map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment", "name": "web", "uid": "dep-uid", "controller": true,
			}},
		},
		"spec": map[string]any{"replicas": int64(0), "template": withHash(template, hash)},
	}}
}

func getDeployment(t *testing.T, client *dynamicfake.FakeDynamicClient) *unstructured.Unstructured {
	t.Helper()
	d, err := client.Resource(deploymentsGVR).Namespace("prod").Get(context.Background(), "web", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get deployment: %v", err)
	}
	return d
}

func patchActions(client *dynamicfake.FakeDynamicClient) []clienttesting.PatchAction {
	var out []clienttesting.PatchAction
	for _, a := range client.Actions() {
		if pa, ok := a.(clienttesting.PatchAction); ok {
			out = append(out, pa)
		}
	}
	return out
}

// Rolling back across a revision that added a volume+mount, env var, sidecar and
// restartedAt must leave exactly the target template: a merge patch would keep
// every one of them, and copying the ReplicaSet template would leak its hash.
func TestRollbackDeploymentRestoresTargetTemplateExactly(t *testing.T) {
	for _, tc := range []struct {
		name             string
		from, to         func() map[string]any
		toRev, fromRev   string
		toHash, fromHash string
	}{
		{name: "back to the revision without the additions", from: podTemplateV2, to: podTemplateV1, fromRev: "2", toRev: "1", fromHash: "h2", toHash: "h1"},
		{name: "forward to the revision with the additions", from: podTemplateV1, to: podTemplateV2, fromRev: "3", toRev: "2", fromHash: "h1", toHash: "h2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newAppsClient(
				deploymentObject(tc.from(), map[string]any{"deployment.kubernetes.io/revision": tc.fromRev}, nil),
				deploymentReplicaSet("web-"+tc.toHash, tc.toRev, tc.toHash, tc.to(), nil),
				deploymentReplicaSet("web-"+tc.fromHash, tc.fromRev, tc.fromHash, tc.from(), nil),
			)
			m := NewWorkloadManager(client, appsDiscovery())
			toRev := map[string]int64{"1": 1, "2": 2}[tc.toRev]
			if err := m.RollbackWorkload(context.Background(), "Deployment", "prod", "web", toRev); err != nil {
				t.Fatalf("RollbackWorkload: %v", err)
			}
			got, _, _ := unstructured.NestedMap(getDeployment(t, client).Object, "spec", "template")
			if !reflect.DeepEqual(got, tc.to()) {
				gotJSON, _ := json.Marshal(got)
				wantJSON, _ := json.Marshal(tc.to())
				t.Fatalf("template after rollback\n got  %s\n want %s", gotJSON, wantJSON)
			}
			pa := patchActions(client)
			if len(pa) != 1 || pa[0].GetPatchType() != "application/json-patch+json" {
				t.Fatalf("want one JSON patch, got %d (%v)", len(pa), pa)
			}
			if strings.Contains(string(pa[0].GetPatch()), "pod-template-hash") {
				t.Errorf("patch leaks pod-template-hash: %s", pa[0].GetPatch())
			}
		})
	}
}

// The patch pins the resourceVersion that was compared, so a write that lands
// between the read and the patch is rejected instead of overwritten.
func TestRollbackDeploymentPatchPinsResourceVersion(t *testing.T) {
	client := newAppsClient(
		deploymentObject(podTemplateV2(), nil, nil),
		deploymentReplicaSet("web-h1", "1", "h1", podTemplateV1(), nil),
	)
	m := NewWorkloadManager(client, appsDiscovery())
	if err := m.RollbackWorkload(context.Background(), "Deployment", "prod", "web", 1); err != nil {
		t.Fatalf("RollbackWorkload: %v", err)
	}
	var ops []map[string]any
	if err := json.Unmarshal(patchActions(client)[0].GetPatch(), &ops); err != nil {
		t.Fatal(err)
	}
	if ops[0]["op"] != "replace" || ops[0]["path"] != "/metadata/resourceVersion" || ops[0]["value"] != "42" {
		t.Fatalf("first op does not pin resourceVersion 42: %v", ops[0])
	}
	if len(ops) != 3 {
		t.Fatalf("legacy rollback patch should omit /metadata/uid when pinUID is empty, got %d ops: %v", len(ops), ops)
	}
}

func TestBuildDeploymentRollbackPatchUsesUIDReplaceAndExactMaps(t *testing.T) {
	ann := map[string]string{"kubernetes.io/change-cause": "deploy v1"}
	body, err := BuildDeploymentRollbackPatch("42", types.UID("dep-uid-1"), podTemplateV1(), ann)
	if err != nil {
		t.Fatalf("BuildDeploymentRollbackPatch: %v", err)
	}
	var ops []map[string]any
	if err := json.Unmarshal(body, &ops); err != nil {
		t.Fatalf("unmarshal patch: %v", err)
	}
	if len(ops) != 4 {
		t.Fatalf("ops count = %d, want 4: %v", len(ops), ops)
	}
	if ops[0]["op"] != "replace" || ops[0]["path"] != "/metadata/resourceVersion" || ops[0]["value"] != "42" {
		t.Fatalf("op[0] = %v", ops[0])
	}
	if ops[1]["op"] != "replace" || ops[1]["path"] != "/metadata/uid" || ops[1]["value"] != "dep-uid-1" {
		t.Fatalf("op[1] = %v, want replace /metadata/uid (never test)", ops[1])
	}
	if ops[2]["op"] != "replace" || ops[2]["path"] != "/spec/template" {
		t.Fatalf("op[2] = %v, want exact replace /spec/template", ops[2])
	}
	if ops[3]["op"] != "add" || ops[3]["path"] != "/metadata/annotations" {
		t.Fatalf("op[3] = %v, want exact add /metadata/annotations", ops[3])
	}
	if !reflect.DeepEqual(ops[2]["value"], podTemplateV1()) {
		t.Fatalf("template value = %#v, want %#v", ops[2]["value"], podTemplateV1())
	}
}

func TestRollbackDeploymentConflictSaysTheWorkloadChanged(t *testing.T) {
	client := newAppsClient(
		deploymentObject(podTemplateV2(), nil, nil),
		deploymentReplicaSet("web-h1", "1", "h1", podTemplateV1(), nil),
	)
	client.PrependReactor("patch", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "deployments"}, "web", errors.New("the object has been modified"))
	})
	err := NewWorkloadManager(client, appsDiscovery()).RollbackWorkload(context.Background(), "Deployment", "prod", "web", 1)
	if !apierrors.IsConflict(err) || !strings.Contains(err.Error(), "changed while rolling back") {
		t.Fatalf("want a wrapped conflict naming the change, got %v", err)
	}
}

// A controller status write between the read and the patch bumps the
// resourceVersion; the rollback re-reads and succeeds instead of failing.
func TestRollbackRetriesAfterTransientConflict(t *testing.T) {
	cases := []struct {
		kind, name string
		objects    []runtime.Object
	}{
		{"Deployment", "web", []runtime.Object{
			deploymentObject(podTemplateV2(), nil, nil),
			deploymentReplicaSet("web-h1", "1", "h1", podTemplateV1(), nil),
		}},
		{"StatefulSet", "db", []runtime.Object{
			controllerWorkload("StatefulSet", "db", podTemplateV2()),
			controllerRevisionObject("db", "StatefulSet", "db-1", 1, podTemplateV1()),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			client := newAppsClient(tc.objects...)
			attempts := 0
			client.PrependReactor("patch", "*", func(clienttesting.Action) (bool, runtime.Object, error) {
				attempts++
				if attempts == 1 {
					return true, nil, apierrors.NewConflict(schema.GroupResource{Group: "apps", Resource: "x"}, tc.name, errors.New("the object has been modified"))
				}
				return true, nil, nil
			})
			if err := NewWorkloadManager(client, appsDiscovery()).RollbackWorkload(context.Background(), tc.kind, "prod", tc.name, 1); err != nil {
				t.Fatalf("RollbackWorkload: %v", err)
			}
			if attempts != 2 {
				t.Fatalf("patch attempts = %d, want 2", attempts)
			}
		})
	}
}

// Annotations follow kubectl rollout undo: the controller's bookkeeping stays
// from the live Deployment; everything else (change-cause included) comes back
// from the target revision, and annotations added since are dropped.
func TestRollbackDeploymentRestoresAnnotationsLikeKubectl(t *testing.T) {
	client := newAppsClient(
		deploymentObject(podTemplateV2(), map[string]any{
			"deployment.kubernetes.io/revision":                "2",
			"kubectl.kubernetes.io/last-applied-configuration": "{}",
			"kubernetes.io/change-cause":                       "deploy v2",
			"added-after-v1":                                   "x",
		}, nil),
		deploymentReplicaSet("web-h1", "1", "h1", podTemplateV1(), map[string]any{
			"kubernetes.io/change-cause":            "deploy v1",
			"deployment.kubernetes.io/max-replicas": "3",
		}),
	)
	if err := NewWorkloadManager(client, appsDiscovery()).RollbackWorkload(context.Background(), "Deployment", "prod", "web", 1); err != nil {
		t.Fatalf("RollbackWorkload: %v", err)
	}
	got := getDeployment(t, client).GetAnnotations()
	want := map[string]string{
		"deployment.kubernetes.io/revision":                "2",
		"kubectl.kubernetes.io/last-applied-configuration": "{}",
		"kubernetes.io/change-cause":                       "deploy v1",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("annotations\n got  %v\n want %v", got, want)
	}
}

func TestRollbackDeploymentToCurrentTemplateIsRefused(t *testing.T) {
	// A pod-template-hash label in the live template does not make it a
	// different template.
	client := newAppsClient(
		deploymentObject(withHash(podTemplateV1(), "h1"), nil, nil),
		deploymentReplicaSet("web-h1", "1", "h1", podTemplateV1(), nil),
	)
	err := NewWorkloadManager(client, appsDiscovery()).RollbackWorkload(context.Background(), "Deployment", "prod", "web", 1)
	if !errors.Is(err, rollouts.ErrTemplateUnchanged) {
		t.Fatalf("want ErrTemplateUnchanged, got %v", err)
	}
	if n := len(patchActions(client)); n != 0 {
		t.Fatalf("issued %d patches for a no-op rollback", n)
	}
}

func TestRollbackPausedDeploymentIsRefused(t *testing.T) {
	client := newAppsClient(
		deploymentObject(podTemplateV2(), nil, func(o map[string]any) { o["spec"].(map[string]any)["paused"] = true }),
		deploymentReplicaSet("web-h1", "1", "h1", podTemplateV1(), nil),
	)
	err := NewWorkloadManager(client, appsDiscovery()).RollbackWorkload(context.Background(), "Deployment", "prod", "web", 1)
	if !errors.Is(err, ErrWorkloadPaused) {
		t.Fatalf("want ErrWorkloadPaused, got %v", err)
	}
	if n := len(patchActions(client)); n != 0 {
		t.Fatalf("issued %d patches for a paused Deployment", n)
	}
}

func TestRestartPausedDeploymentIsRefused(t *testing.T) {
	client := newAppsClient(
		deploymentObject(podTemplateV2(), nil, func(o map[string]any) { o["spec"].(map[string]any)["paused"] = true }),
	)
	err := NewWorkloadManager(client, appsDiscovery()).RestartWorkload(context.Background(), "Deployment", "prod", "web")
	if !errors.Is(err, ErrRestartPaused) {
		t.Fatalf("want ErrRestartPaused, got %v", err)
	}
	if n := len(patchActions(client)); n != 0 {
		t.Fatalf("issued %d patches for a paused Deployment", n)
	}
}

func TestRestartRunningDeploymentPatchesTemplate(t *testing.T) {
	client := newAppsClient(deploymentObject(podTemplateV2(), nil, nil))
	if err := NewWorkloadManager(client, appsDiscovery()).RestartWorkload(context.Background(), "Deployment", "prod", "web"); err != nil {
		t.Fatalf("restart: %v", err)
	}
	if n := len(patchActions(client)); n != 1 {
		t.Fatalf("issued %d patches, want 1", n)
	}
}

func TestReviewedRestartBindsTheBuiltInWorkloadUIDAndVersion(t *testing.T) {
	deployment := deploymentObject(podTemplateV2(), nil, nil)
	deployment.SetUID("current-uid")
	deployment.SetResourceVersion("72")
	client := newAppsClient(deployment)
	manager := NewWorkloadManager(client, nil)
	ctx := context.Background()
	if _, err := manager.RestartReviewedWorkload(ctx, "deployments", "prod", "web", workloadrestart.Preconditions{UID: "old-uid", ResourceVersion: "72"}); !errors.Is(err, workloadrestart.ErrChanged) {
		t.Fatalf("replacement UID should conflict, got %v", err)
	}
	if _, err := manager.RestartReviewedWorkload(ctx, "deployments", "prod", "web", workloadrestart.Preconditions{UID: "current-uid", ResourceVersion: "71"}); !errors.Is(err, workloadrestart.ErrChanged) {
		t.Fatalf("stale revision should conflict, got %v", err)
	}
	if _, err := manager.RestartReviewedWorkload(ctx, "deployments", "prod", "web", workloadrestart.Preconditions{UID: "current-uid", ResourceVersion: "72"}); err != nil {
		t.Fatalf("restart reviewed deployment: %v", err)
	}
	actions := patchActions(client)
	if len(actions) != 1 || actions[0].GetResource() != deploymentsGVR || actions[0].GetPatchType() != types.MergePatchType {
		t.Fatalf("wanted one built-in Deployment merge patch, got %v", actions)
	}
	var patch struct {
		Metadata metav1.ObjectMeta `json:"metadata"`
	}
	if err := json.Unmarshal(actions[0].GetPatch(), &patch); err != nil || patch.Metadata.UID != "current-uid" || patch.Metadata.ResourceVersion != "72" {
		t.Fatalf("patch must send reviewed preconditions to the API server: %s, %v", actions[0].GetPatch(), err)
	}
}

func controllerRevisionObject(owner, ownerKind, name string, revision int64, template map[string]any) *unstructured.Unstructured {
	data := runtime.DeepCopyJSON(template)
	data["$patch"] = "replace"
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "ControllerRevision",
		"metadata": map[string]any{
			"namespace": "prod", "name": name,
			"ownerReferences": []any{map[string]any{"apiVersion": "apps/v1", "kind": ownerKind, "name": owner, "uid": owner + "-uid", "controller": true}},
		},
		"revision": revision,
		"data":     map[string]any{"spec": map[string]any{"template": data}},
	}}
}

func controllerWorkload(kind, name string, template map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       kind,
		"metadata":   map[string]any{"namespace": "prod", "name": name, "uid": name + "-uid", "resourceVersion": "7"},
		"spec":       map[string]any{"template": runtime.DeepCopyJSON(template)},
	}}
}

// StatefulSet and DaemonSet revisions replay the controller's own patch, whose
// template carries $patch: replace, so the template is replaced, not merged.
func TestRollbackControllerRevisionReplacesTemplate(t *testing.T) {
	for _, kind := range []string{"StatefulSet", "DaemonSet"} {
		t.Run(kind, func(t *testing.T) {
			client := newAppsClient(
				controllerWorkload(kind, "db", podTemplateV2()),
				controllerRevisionObject("db", kind, "db-1", 1, podTemplateV1()),
				controllerRevisionObject("db", kind, "db-2", 2, podTemplateV2()),
			)
			var patch []byte
			client.PrependReactor("patch", "*", func(a clienttesting.Action) (bool, runtime.Object, error) {
				pa := a.(clienttesting.PatchAction)
				if pa.GetPatchType() != types.StrategicMergePatchType {
					t.Errorf("patch type %s, want strategic merge", pa.GetPatchType())
				}
				patch = pa.GetPatch()
				return true, nil, nil
			})
			if err := NewWorkloadManager(client, appsDiscovery()).RollbackWorkload(context.Background(), kind, "prod", "db", 1); err != nil {
				t.Fatalf("RollbackWorkload: %v", err)
			}
			var body map[string]any
			if err := json.Unmarshal(patch, &body); err != nil {
				t.Fatalf("patch not JSON: %v", err)
			}
			if rv, _, _ := unstructured.NestedString(body, "metadata", "resourceVersion"); rv != "7" {
				t.Errorf("patch does not pin resourceVersion 7: %s", patch)
			}

			// Apply it the way the API server does, to the typed object, and
			// check every revision-2 addition is gone.
			live, _ := json.Marshal(controllerWorkload(kind, "db", podTemplateV2()).Object)
			var typed any = &appsv1.StatefulSet{}
			if kind == "DaemonSet" {
				typed = &appsv1.DaemonSet{}
			}
			merged, err := strategicpatch.StrategicMergePatch(live, patch, typed)
			if err != nil {
				t.Fatalf("apply strategic merge patch: %v", err)
			}
			var result map[string]any
			if err := json.Unmarshal(merged, &result); err != nil {
				t.Fatal(err)
			}
			got, _, _ := unstructured.NestedMap(result, "spec", "template")
			if !reflect.DeepEqual(got, podTemplateV1()) {
				gotJSON, _ := json.Marshal(got)
				t.Errorf("template after rollback is not revision 1: %s", gotJSON)
			}
		})
	}
}

func TestRollbackControllerRevisionToCurrentTemplateIsRefused(t *testing.T) {
	client := newAppsClient(
		controllerWorkload("StatefulSet", "db", podTemplateV1()),
		controllerRevisionObject("db", "StatefulSet", "db-1", 1, podTemplateV1()),
	)
	err := NewWorkloadManager(client, appsDiscovery()).RollbackWorkload(context.Background(), "StatefulSet", "prod", "db", 1)
	if !errors.Is(err, rollouts.ErrTemplateUnchanged) {
		t.Fatalf("want ErrTemplateUnchanged, got %v", err)
	}
	if n := len(patchActions(client)); n != 0 {
		t.Fatalf("issued %d patches for a no-op rollback", n)
	}
}

func TestLegacyRollbackDeploymentMissingRevisionRestoresFrozenMessage(t *testing.T) {
	client := newAppsClient(
		deploymentObject(podTemplateV2(), nil, nil),
		deploymentReplicaSet("web-h1", "1", "h1", podTemplateV1(), nil),
	)
	m := NewWorkloadManager(client, appsDiscovery())
	err := m.RollbackWorkload(context.Background(), "Deployment", "prod", "web", 42)
	if err == nil || err.Error() != "revision 42 not found" {
		t.Fatalf("legacy RollbackWorkload missing revision = %v, want exact %q", err, "revision 42 not found")
	}

	// Shared plan builder still returns sentinel ErrRollbackRevisionNotFound for generic callers.
	_, planErr := m.PrepareDeploymentRollbackPlan(context.Background(), deploymentObject(podTemplateV2(), nil, nil), 42)
	if !errors.Is(planErr, ErrRollbackRevisionNotFound) {
		t.Fatalf("PrepareDeploymentRollbackPlan missing revision = %v, want ErrRollbackRevisionNotFound", planErr)
	}
}

func TestConfirmDeploymentRollbackStoredChecksKnownAndUnknownFields(t *testing.T) {
	baseTemplate := func(image, cpu, unknownSpec, unknownContainer string) map[string]any {
		container := map[string]any{
			"name":  "app",
			"image": image,
			"resources": map[string]any{
				"requests": map[string]any{"cpu": cpu},
			},
		}
		if unknownContainer != "" {
			container["xFutureContainerField"] = unknownContainer
		}
		spec := map[string]any{"containers": []any{container}}
		if unknownSpec != "" {
			spec["xUnknownField"] = unknownSpec
		}
		return map[string]any{
			"metadata": map[string]any{"labels": map[string]any{"app": "web"}},
			"spec":     spec,
		}
	}
	ann := map[string]string{
		"deployment.kubernetes.io/revision": "3",
		"kubernetes.io/change-cause":        "deploy v1",
	}
	expectedTpl := baseTemplate("web:v1", "500m", "preserved", "beta-1")
	makeUpdated := func(uid types.UID, tpl map[string]any, updatedAnn map[string]any) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"namespace": "prod", "name": "web", "uid": string(uid), "annotations": updatedAnn},
			"spec":     map[string]any{"template": tpl},
		}}
	}
	okAnn := map[string]any{
		"deployment.kubernetes.io/revision": "4",
		"kubernetes.io/change-cause":        "deploy v1",
	}

	// Known-only templates preserve typed semantic equality ("0.5" == "500m") and ignore pod-template-hash.
	knownOnlyExpected := baseTemplate("web:v1", "500m", "", "")
	if !ConfirmDeploymentRollbackStored(makeUpdated("dep-uid", withHash(baseTemplate("web:v1", "0.5", "", ""), "h9"), okAnn), "dep-uid", knownOnlyExpected, ann) {
		t.Fatal("ConfirmDeploymentRollbackStored rejected semantically equivalent known-only template")
	}
	// Templates with unknown fields succeed when raw content matches after ignoring pod-template-hash.
	if !ConfirmDeploymentRollbackStored(makeUpdated("dep-uid", withHash(baseTemplate("web:v1", "500m", "preserved", "beta-1"), "h9"), okAnn), "dep-uid", expectedTpl, ann) {
		t.Fatal("ConfirmDeploymentRollbackStored rejected exact matching template with unknown fields")
	}
	// Conservative fallback: when unknown fields are present and known formatting also differs, report uncertainty.
	if ConfirmDeploymentRollbackStored(makeUpdated("dep-uid", baseTemplate("web:v1", "0.5", "preserved", "beta-1"), okAnn), "dep-uid", expectedTpl, ann) {
		t.Fatal("ConfirmDeploymentRollbackStored should conservatively reject mixed unknown fields and reformatted quantity")
	}
	// Altered known field fails.
	if ConfirmDeploymentRollbackStored(makeUpdated("dep-uid", baseTemplate("web:mutated", "500m", "preserved", "beta-1"), okAnn), "dep-uid", expectedTpl, ann) {
		t.Fatal("ConfirmDeploymentRollbackStored accepted altered known image field")
	}
	// Stripped or altered unknown top-level spec field (which typed normalization drops) fails.
	if ConfirmDeploymentRollbackStored(makeUpdated("dep-uid", baseTemplate("web:v1", "500m", "", "beta-1"), okAnn), "dep-uid", expectedTpl, ann) {
		t.Fatal("ConfirmDeploymentRollbackStored accepted stripped unknown spec field")
	}
	if ConfirmDeploymentRollbackStored(makeUpdated("dep-uid", baseTemplate("web:v1", "500m", "mutated", "beta-1"), okAnn), "dep-uid", expectedTpl, ann) {
		t.Fatal("ConfirmDeploymentRollbackStored accepted altered unknown spec field")
	}
	// Stripped unknown field nested inside containers slice fails.
	if ConfirmDeploymentRollbackStored(makeUpdated("dep-uid", baseTemplate("web:v1", "500m", "preserved", ""), okAnn), "dep-uid", expectedTpl, ann) {
		t.Fatal("ConfirmDeploymentRollbackStored accepted stripped unknown container field")
	}
	// Wrong UID or altered non-kept annotation fails.
	if ConfirmDeploymentRollbackStored(makeUpdated("other-uid", expectedTpl, okAnn), "dep-uid", expectedTpl, ann) {
		t.Fatal("ConfirmDeploymentRollbackStored accepted wrong UID")
	}
	if ConfirmDeploymentRollbackStored(makeUpdated("dep-uid", expectedTpl, map[string]any{"kubernetes.io/change-cause": "other"}), "dep-uid", expectedTpl, ann) {
		t.Fatal("ConfirmDeploymentRollbackStored accepted altered non-kept annotation")
	}
}

func TestRollbackUnknownFieldDiffersGenericNoopWhilePreservingLegacyComparison(t *testing.T) {
	liveTpl := podTemplateV1()
	liveTpl["spec"].(map[string]any)["xUnknownField"] = "live-val"
	targetTpl := podTemplateV1()
	targetTpl["spec"].(map[string]any)["xUnknownField"] = "target-val"

	dep := deploymentObject(liveTpl, nil, nil)
	rs := deploymentReplicaSet("web-h1", "1", "h1", targetTpl, nil)
	client := newAppsClient(dep, rs)
	m := NewWorkloadManager(client, appsDiscovery())

	plan, err := m.PrepareDeploymentRollbackPlan(context.Background(), dep, 1)
	if err != nil {
		t.Fatalf("PrepareDeploymentRollbackPlan: %v", err)
	}
	if !plan.SameTemplate {
		t.Fatal("plan.SameTemplate = false, want true (preserve legacy typed comparison)")
	}
	if plan.SameTemplateExact {
		t.Fatal("plan.SameTemplateExact = true, want false when unknown unstructured field differs")
	}

	// Legacy rollback preserves typed comparison and refuses as unchanged with zero writes.
	if err := m.RollbackWorkload(context.Background(), "Deployment", "prod", "web", 1); !errors.Is(err, rollouts.ErrTemplateUnchanged) {
		t.Fatalf("legacy RollbackWorkload = %v, want ErrTemplateUnchanged", err)
	}
	if n := len(patchActions(client)); n != 0 {
		t.Fatalf("legacy rollback issued %d patches, want 0", n)
	}
}

func TestPrepareDeploymentRollbackPlanReportsPodSpecAlongsideAnnotations(t *testing.T) {
	templateWithSecretEnv := func(image string, mutateSpec func(map[string]any)) map[string]any {
		spec := map[string]any{
			"containers": []any{map[string]any{
				"name":  "app",
				"image": image,
				"env":   []any{map[string]any{"name": "API_SECRET", "value": "SECRET_ENV_VALUE"}},
			}},
		}
		if mutateSpec != nil {
			mutateSpec(spec)
		}
		return map[string]any{
			"metadata": map[string]any{"labels": map[string]any{"app": "web"}},
			"spec":     spec,
		}
	}

	cases := []struct {
		name              string
		liveTpl           map[string]any
		targetTpl         map[string]any
		wantSame          bool
		wantSameExact     bool
		wantSections      []string
		wantAnnKeys       []string
		forbiddenInOutput []string
	}{
		{
			name: "known_unsummarized_template_field_with_annotation_change",
			liveTpl: templateWithSecretEnv("web:v1", func(spec map[string]any) {
				spec["hostNetwork"] = true
			}),
			targetTpl:         templateWithSecretEnv("web:v1", nil),
			wantSame:          false,
			wantSameExact:     false,
			wantSections:      []string{"annotations", "podSpec"},
			wantAnnKeys:       []string{"kubernetes.io/change-cause"},
			forbiddenInOutput: []string{"SECRET_ENV_VALUE", "SECRET_LIVE_CAUSE", "SECRET_TARGET_CAUSE", "hostNetwork"},
		},
		{
			name: "unknown_template_field_with_annotation_change",
			liveTpl: templateWithSecretEnv("web:v1", func(spec map[string]any) {
				spec["xUnknownField"] = "SECRET_LIVE_UNKNOWN"
			}),
			targetTpl: templateWithSecretEnv("web:v1", func(spec map[string]any) {
				spec["xUnknownField"] = "SECRET_TARGET_UNKNOWN"
			}),
			wantSame:          true,
			wantSameExact:     false,
			wantSections:      []string{"annotations", "podSpec"},
			wantAnnKeys:       []string{"kubernetes.io/change-cause"},
			forbiddenInOutput: []string{"SECRET_ENV_VALUE", "SECRET_LIVE_CAUSE", "SECRET_TARGET_CAUSE", "SECRET_LIVE_UNKNOWN", "SECRET_TARGET_UNKNOWN", "xUnknownField"},
		},
		{
			name: "specific_template_section_with_other_podspec_and_annotation_change_includes_podspec",
			liveTpl: templateWithSecretEnv("web:v2", func(spec map[string]any) {
				spec["hostNetwork"] = true
				spec["xUnknownField"] = "SECRET_LIVE_UNKNOWN"
			}),
			targetTpl: templateWithSecretEnv("web:v1", func(spec map[string]any) {
				spec["xUnknownField"] = "SECRET_TARGET_UNKNOWN"
			}),
			wantSame:          false,
			wantSameExact:     false,
			wantSections:      []string{"annotations", "containers", "podSpec"},
			wantAnnKeys:       []string{"kubernetes.io/change-cause"},
			forbiddenInOutput: []string{"SECRET_ENV_VALUE", "SECRET_LIVE_CAUSE", "SECRET_TARGET_CAUSE", "SECRET_LIVE_UNKNOWN", "SECRET_TARGET_UNKNOWN", "xUnknownField", "hostNetwork"},
		},
		{
			name: "specific_template_section_with_unknown_field_only_includes_podspec",
			liveTpl: templateWithSecretEnv("web:v2", func(spec map[string]any) {
				spec["xUnknownField"] = "SECRET_LIVE_UNKNOWN"
			}),
			targetTpl: templateWithSecretEnv("web:v1", func(spec map[string]any) {
				spec["xUnknownField"] = "SECRET_TARGET_UNKNOWN"
			}),
			wantSame:          false,
			wantSameExact:     false,
			wantSections:      []string{"annotations", "containers", "podSpec"},
			wantAnnKeys:       []string{"kubernetes.io/change-cause"},
			forbiddenInOutput: []string{"SECRET_ENV_VALUE", "SECRET_LIVE_CAUSE", "SECRET_TARGET_CAUSE", "SECRET_LIVE_UNKNOWN", "SECRET_TARGET_UNKNOWN", "xUnknownField"},
		},
		{
			name: "specific_template_section_only_with_normalized_other_field_omits_podspec",
			liveTpl: templateWithSecretEnv("web:v2", func(spec map[string]any) {
				spec["terminationGracePeriodSeconds"] = int64(30)
			}),
			targetTpl: templateWithSecretEnv("web:v1", func(spec map[string]any) {
				spec["terminationGracePeriodSeconds"] = float64(30)
			}),
			wantSame:          false,
			wantSameExact:     false,
			wantSections:      []string{"annotations", "containers"},
			wantAnnKeys:       []string{"kubernetes.io/change-cause"},
			forbiddenInOutput: []string{"SECRET_ENV_VALUE", "SECRET_LIVE_CAUSE", "SECRET_TARGET_CAUSE"},
		},
		{
			name:              "annotation_only_change_omits_podspec",
			liveTpl:           withHash(templateWithSecretEnv("web:v1", nil), "h-live"),
			targetTpl:         templateWithSecretEnv("web:v1", nil),
			wantSame:          true,
			wantSameExact:     true,
			wantSections:      []string{"annotations"},
			wantAnnKeys:       []string{"kubernetes.io/change-cause"},
			forbiddenInOutput: []string{"SECRET_ENV_VALUE", "SECRET_LIVE_CAUSE", "SECRET_TARGET_CAUSE"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dep := deploymentObject(tc.liveTpl, map[string]any{
				"deployment.kubernetes.io/revision": "2",
				"kubernetes.io/change-cause":        "SECRET_LIVE_CAUSE",
			}, nil)
			rs := deploymentReplicaSet("web-h1", "1", "h1", tc.targetTpl, map[string]any{
				"kubernetes.io/change-cause": "SECRET_TARGET_CAUSE",
			})
			client := newAppsClient(dep, rs)
			m := NewWorkloadManager(client, appsDiscovery())

			plan, err := m.PrepareDeploymentRollbackPlan(context.Background(), dep, 1)
			if err != nil {
				t.Fatalf("PrepareDeploymentRollbackPlan: %v", err)
			}
			if plan.SameTemplate != tc.wantSame || plan.SameTemplateExact != tc.wantSameExact {
				t.Fatalf("same=(%v,%v), want (%v,%v)", plan.SameTemplate, plan.SameTemplateExact, tc.wantSame, tc.wantSameExact)
			}
			if !reflect.DeepEqual(plan.Diff.ChangedSections, tc.wantSections) {
				t.Fatalf("ChangedSections = %v, want %v", plan.Diff.ChangedSections, tc.wantSections)
			}
			if !reflect.DeepEqual(plan.Diff.ChangedAnnotationKeys, tc.wantAnnKeys) {
				t.Fatalf("ChangedAnnotationKeys = %v, want %v", plan.Diff.ChangedAnnotationKeys, tc.wantAnnKeys)
			}
			rawDiff, err := json.Marshal(plan.Diff)
			if err != nil {
				t.Fatalf("marshal diff: %v", err)
			}
			for _, forbidden := range tc.forbiddenInOutput {
				if strings.Contains(string(rawDiff), forbidden) {
					t.Fatalf("diff leaked %q: %s", forbidden, rawDiff)
				}
			}
		})
	}
}

func TestControllerRevisionRollbackPlanPatchAndConfirm(t *testing.T) {
	t.Run("normalizes missing $patch to replace and deletes stale fields on SMP", func(t *testing.T) {
		cr := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "apps/v1", "kind": "ControllerRevision",
			"metadata": map[string]any{
				"namespace": "prod", "name": "db-1", "uid": "cr-uid-1",
				"ownerReferences": []any{map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet", "name": "db", "uid": "db-uid", "controller": true}},
			},
			"revision": int64(1),
			"data":     map[string]any{"spec": map[string]any{"template": podTemplateV1()}},
		}}
		sts := controllerWorkload("StatefulSet", "db", podTemplateV2())
		m := NewWorkloadManager(newAppsClient(sts, cr), appsDiscovery())

		plan, err := m.PrepareControllerRevisionRollbackPlan(context.Background(), sts, 1)
		if err != nil {
			t.Fatalf("PrepareControllerRevisionRollbackPlan: %v", err)
		}
		if plan.ControllerRevisionName != "db-1" || plan.ControllerRevisionUID != "cr-uid-1" || plan.SameTemplateExact {
			t.Fatalf("unexpected plan metadata/noop: %+v", plan)
		}
		patchBytes, err := BuildControllerRevisionRollbackPatch(plan.TargetTemplate, "7", "db-uid")
		if err != nil {
			t.Fatalf("BuildControllerRevisionRollbackPatch: %v", err)
		}
		if _, mutated := plan.TargetTemplate["$patch"]; mutated {
			t.Fatalf("BuildControllerRevisionRollbackPatch mutated caller TargetTemplate: %#v", plan.TargetTemplate)
		}
		var body map[string]any
		if err := json.Unmarshal(patchBytes, &body); err != nil {
			t.Fatalf("unmarshal patch: %v", err)
		}
		if uid, _, _ := unstructured.NestedString(body, "metadata", "uid"); uid != "db-uid" {
			t.Fatalf("patch missing pinned metadata.uid: %s", patchBytes)
		}
		if rv, _, _ := unstructured.NestedString(body, "metadata", "resourceVersion"); rv != "7" {
			t.Fatalf("patch missing pinned metadata.resourceVersion: %s", patchBytes)
		}
		if directive, _, _ := unstructured.NestedString(body, "spec", "template", "$patch"); directive != "replace" {
			t.Fatalf("patch missing $patch=replace: %s", patchBytes)
		}
		// Legacy caller marshals raw historical ControllerRevision data with RV only (no metadata.uid, no injected $patch).
		rawData := map[string]any{"spec": map[string]any{"template": podTemplateV1()}, "xRaw": "preserved"}
		legacyPatch, err := marshalControllerRevisionRollbackPatch(rawData, "7", "")
		if err != nil {
			t.Fatalf("marshalControllerRevisionRollbackPatch(legacy): %v", err)
		}
		if _, mutated := rawData["metadata"]; mutated {
			t.Fatalf("marshalControllerRevisionRollbackPatch mutated caller rawData: %#v", rawData)
		}
		var legacyBody map[string]any
		if err := json.Unmarshal(legacyPatch, &legacyBody); err != nil {
			t.Fatalf("unmarshal legacy patch: %v", err)
		}
		wantLegacy := map[string]any{
			"metadata": map[string]any{"resourceVersion": "7"},
			"spec":     map[string]any{"template": podTemplateV1()},
			"xRaw":     "preserved",
		}
		if !reflect.DeepEqual(legacyBody, wantLegacy) {
			t.Fatalf("legacy patch = %#v, want %#v", legacyBody, wantLegacy)
		}

		liveJSON, _ := json.Marshal(sts.Object)
		merged, err := strategicpatch.StrategicMergePatch(liveJSON, patchBytes, &appsv1.StatefulSet{})
		if err != nil {
			t.Fatalf("StrategicMergePatch: %v", err)
		}
		var updated unstructured.Unstructured
		if err := json.Unmarshal(merged, &updated.Object); err != nil {
			t.Fatal(err)
		}
		if !ConfirmRollbackTemplateStored(&updated, "db-uid", plan.TargetTemplate) {
			t.Fatalf("ConfirmRollbackTemplateStored rejected merged template: %s", merged)
		}
		if ConfirmRollbackTemplateStored(&updated, "other-uid", plan.TargetTemplate) {
			t.Fatal("ConfirmRollbackTemplateStored accepted wrong UID")
		}
	})

	t.Run("rejects malformed ControllerRevision data shapes", func(t *testing.T) {
		cases := []struct {
			name string
			data any
		}{
			{"missing_data", nil},
			{"extra_top_level_key", map[string]any{"metadata": map[string]any{"labels": map[string]any{"a": "b"}}, "spec": map[string]any{"template": podTemplateV1()}}},
			{"extra_spec_key", map[string]any{"spec": map[string]any{"replicas": int64(5), "template": podTemplateV1()}}},
			{"missing_template", map[string]any{"spec": map[string]any{}}},
			{"empty_template_only_patch", map[string]any{"spec": map[string]any{"template": map[string]any{"$patch": "replace"}}}},
			{"non_replace_patch", map[string]any{"spec": map[string]any{"template": map[string]any{"$patch": "delete", "spec": map[string]any{"containers": []any{map[string]any{"name": "app", "image": "web:v1"}}}}}}},
			{"nested_patch_directive", map[string]any{"spec": map[string]any{"template": map[string]any{"$patch": "replace", "spec": map[string]any{"containers": []any{map[string]any{"$patch": "delete"}}}}}}},
		}
		sts := controllerWorkload("StatefulSet", "db", podTemplateV2())
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				crObj := map[string]any{
					"apiVersion": "apps/v1", "kind": "ControllerRevision",
					"metadata": map[string]any{
						"namespace": "prod", "name": "db-1", "uid": "cr-uid-1",
						"ownerReferences": []any{map[string]any{"apiVersion": "apps/v1", "kind": "StatefulSet", "name": "db", "uid": "db-uid", "controller": true}},
					},
					"revision": int64(1),
				}
				if tc.data != nil {
					crObj["data"] = tc.data
				}
				m := NewWorkloadManager(newAppsClient(sts, &unstructured.Unstructured{Object: crObj}), appsDiscovery())
				_, err := m.PrepareControllerRevisionRollbackPlan(context.Background(), sts, 1)
				if !errors.Is(err, ErrMalformedControllerRevisionData) {
					t.Fatalf("PrepareControllerRevisionRollbackPlan(%s) err = %v, want ErrMalformedControllerRevisionData", tc.name, err)
				}
			})
		}
	})
}
