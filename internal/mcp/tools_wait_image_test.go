package mcp

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clienttesting "k8s.io/client-go/testing"
)

const (
	waitImageV1 = "acme/checkout:v1"
	waitImageV2 = "acme/checkout:v2"
)

func withTemplateImages(obj *unstructured.Unstructured, field string, images ...string) *unstructured.Unstructured {
	list := make([]any, 0, len(images))
	for i, image := range images {
		list = append(list, map[string]any{"name": string(rune('a' + i)), "image": image})
	}
	if err := unstructured.SetNestedSlice(obj.Object, list, "spec", "template", "spec", field); err != nil {
		panic(err)
	}
	return obj
}

func pausedDeployment(replicas, updated, available int64) *unstructured.Unstructured {
	obj := deploymentObj("web", 1, 1, 3, replicas, updated, available)
	_ = unstructured.SetNestedField(obj.Object, true, "spec", "paused")
	return obj
}

func waitImageGVR(group, resource string) schema.GroupVersionResource {
	version := "v1"
	if group == "argoproj.io" {
		version = "v1alpha1"
	}
	return schema.GroupVersionResource{Group: group, Version: version, Resource: resource}
}

func TestWaitImageHoldsUntilTheTemplateNamesIt(t *testing.T) {
	roomForPolls(t)
	dyn := waitDynamic()
	gets := 0
	dyn.PrependReactor("get", "deployments", func(clienttesting.Action) (bool, runtime.Object, error) {
		gets++
		switch gets {
		case 1:
			return true, withTemplateImages(deploymentObj("web", 1, 1, 3, 3, 3, 3), "containers", waitImageV1), nil
		case 2:
			return true, withTemplateImages(deploymentObj("web", 2, 1, 3, 3, 3, 3), "containers", waitImageV2), nil
		case 3:
			return true, withTemplateImages(deploymentObj("web", 2, 2, 3, 4, 1, 3), "containers", waitImageV2), nil
		}
		return true, withTemplateImages(deploymentObj("web", 2, 2, 3, 3, 3, 3), "containers", waitImageV2), nil
	})
	res, _, err := waitFor(t.Context(), dyn, waitForInput{Kind: "deployment", Namespace: "shop", Name: "web", Image: waitImageV2})
	if err != nil {
		t.Fatal(err)
	}
	got := decodeToolResult(t, res)
	if got["state"] != "met" || got["image"] != waitImageV2 || gets != 4 {
		t.Fatalf("after %d gets: %+v", gets, got)
	}
}

func TestWaitImageOldRevisionNeverBlocks(t *testing.T) {
	stalled := map[string]any{"type": "Progressing", "status": "False", "reason": "ProgressDeadlineExceeded", "message": "v1 stalled"}
	for _, tc := range []struct {
		name, template, want string
		paused               bool
		conditions           []map[string]any
	}{
		{"old image crashing", waitImageV1, "waiting", false, nil},
		{"old image past its deadline", waitImageV1, "waiting", false, []map[string]any{stalled}},
		{"new image crashing", waitImageV2, "blocked", false, nil},
		{"new image held by a pause", waitImageV2, "blocked", true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fastWaitPolling(t)
			obj := withTemplateImages(deploymentObj("web", 2, 2, 1, 1, 0, 0, tc.conditions...), "containers", tc.template)
			obj.SetAnnotations(map[string]string{"deployment.kubernetes.io/revision": "7"})
			if tc.paused {
				_ = unstructured.SetNestedField(obj.Object, true, "spec", "paused")
			}
			rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "web-rs", Namespace: "shop", UID: "web-rs", OwnerReferences: []metav1.OwnerReference{waitOwner("Deployment", "web", obj.GetUID())}, Annotations: map[string]string{"deployment.kubernetes.io/revision": "7"}, Labels: map[string]string{"pod-template-hash": "h"}}}
			pod := waitFatalPod("web-pod", waitOwner("ReplicaSet", "web-rs", "web-rs"))
			pod.Labels = map[string]string{"pod-template-hash": "h"}
			waitInstallPodCache(t, rs, pod)
			now := time.Now()
			previousNow := waitNow
			waitNow = func() time.Time { now = now.Add(waitBlockerGrace); return now }
			t.Cleanup(func() { waitNow = previousNow })
			res, _, err := waitFor(t.Context(), waitDynamic(obj), waitForInput{Kind: "deployment", Namespace: "shop", Name: "web", Image: waitImageV2})
			if err != nil {
				t.Fatal(err)
			}
			got := decodeToolResult(t, res)
			if got["state"] != tc.want {
				t.Fatal(got)
			}
			_, hasBlockers := got["blockers"]
			_, unavailable := got["blockersUnavailable"]
			wantBlockers := tc.template == waitImageV2 && !tc.paused
			if hasBlockers != wantBlockers || unavailable {
				t.Fatalf("blockers: %+v", got)
			}
			observed := waitFirstObject(t, got)["observed"].(string)
			if tc.template == waitImageV1 && !strings.Contains(observed, waitImageV1) {
				t.Fatalf("current image not named: %q", observed)
			}
			if tc.paused && (!strings.Contains(observed, "paused") || !strings.Contains(got["next"].(string), "resume")) {
				t.Fatalf("pause not named: %+v", got)
			}
		})
	}
}

func TestWaitImageStates(t *testing.T) {
	sts := func(generation, replicas, statusReplicas, updated, partition int64) *unstructured.Unstructured {
		obj := waitTestObject("StatefulSet", "apps/v1", "web", map[string]any{"observedGeneration": int64(1), "replicas": statusReplicas, "readyReplicas": statusReplicas, "updatedReplicas": updated, "currentRevision": "a", "updateRevision": "b"})
		obj.SetGeneration(generation)
		obj.Object["spec"] = map[string]any{"replicas": replicas, "updateStrategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"partition": partition}}}
		return obj
	}
	ds := func(desired, misscheduled int64) *unstructured.Unstructured {
		return waitTestObject("DaemonSet", "apps/v1", "web", map[string]any{"observedGeneration": int64(1), "desiredNumberScheduled": desired, "updatedNumberScheduled": desired, "numberAvailable": desired, "numberMisscheduled": misscheduled})
	}
	argo := func(status map[string]any) *unstructured.Unstructured {
		return waitTestObject("Rollout", "argoproj.io/v1alpha1", "web", status)
	}
	refused := func(phase string) *unstructured.Unstructured {
		return argo(map[string]any{"observedGeneration": "1", "phase": phase, "conditions": []any{
			map[string]any{"type": "Progressing", "status": "False", "reason": "ReplicaSetCreateError", "message": "exceeded quota"},
		}})
	}
	stsGVR, dsGVR, argoGVR := waitImageGVR("apps", "statefulsets"), waitImageGVR("apps", "daemonsets"), waitImageGVR("argoproj.io", "rollouts")
	for _, tc := range []struct {
		name     string
		gvr      schema.GroupVersionResource
		obj      *unstructured.Unstructured
		met      bool
		state    string
		observed string
		err      string
	}{
		{"deployment rolled out", deploymentsGVR, deploymentObj("web", 1, 1, 3, 3, 3, 3), true, "", "rolled out", ""},
		{"deployment at zero", deploymentsGVR, deploymentObj("web", 1, 1, 0, 0, 0, 0), true, "", "zero pods are desired", ""},
		{"deployment at zero, stale", deploymentsGVR, deploymentObj("web", 2, 1, 0, 0, 0, 0), false, "", "observe", ""},
		{"paused after every new pod was created", deploymentsGVR, pausedDeployment(3, 3, 1), false, "", "1 of 3 updated replicas available", ""},
		{"paused midway", deploymentsGVR, pausedDeployment(4, 1, 4), false, "blocked", "paused", ""},
		{"paused with old pods left", deploymentsGVR, pausedDeployment(4, 3, 4), false, "blocked", "paused", ""},
		{"partition zero", stsGVR, sts(1, 3, 3, 3, 0), true, "", "", ""},
		{"partition, all updated", stsGVR, sts(1, 3, 3, 3, 2), true, "", "", ""},
		{"partition holds old pods", stsGVR, sts(1, 3, 3, 1, 2), false, "blocked", "partition 2 keeps 2", ""},
		{"partition, stale", stsGVR, sts(2, 3, 3, 1, 2), false, "", "observe", ""},
		{"statefulset at zero, pods remain", stsGVR, sts(1, 0, 2, 2, 0), false, "", "2 pod", ""},
		{"statefulset at zero", stsGVR, sts(1, 0, 0, 0, 0), true, "", "zero pods are desired", ""},
		{"daemonset rolled out", dsGVR, ds(2, 0), true, "", "rolled out", ""},
		{"daemonset on no nodes", dsGVR, ds(0, 0), true, "", "zero pods are desired", ""},
		{"daemonset leaving nodes", dsGVR, ds(0, 1), false, "", "no node should run it, but 1 pod", ""},
		{"rollout healthy", argoGVR, argo(map[string]any{"observedGeneration": "1", "phase": "Healthy"}), true, "", "Healthy", ""},
		{"rollout stale", argoGVR, argo(map[string]any{"observedGeneration": "0", "phase": "Healthy"}), false, "", "observe", ""},
		{"rollout degraded", argoGVR, argo(map[string]any{"observedGeneration": "1", "phase": "Degraded"}), false, "blocked", "Degraded", ""},
		{"rollout healthy but the new version was refused", argoGVR, refused("Healthy"), false, "blocked", "exceeded quota", ""},
		{"rollout progressing but the new version was refused", argoGVR, refused("Progressing"), false, "blocked", "exceeded quota", ""},
		{"rollout not reconciled yet", argoGVR, argo(map[string]any{}), false, "", "observe", ""},
		{"rollout healthy without a counter", argoGVR, argo(map[string]any{"phase": "Healthy"}), false, "", "observe", ""},
		{"rollout with a hash counter", argoGVR, argo(map[string]any{"observedGeneration": "6f7b9", "phase": "Healthy"}), false, "", "", "generation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := withTemplateImages(tc.obj, "containers", waitImageV2)
			s, err := evaluateWaitImage(t.Context(), waitDynamic(), tc.gvr, obj, waitImageV2, waitObjectState{})
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			if err != nil || s.Met != tc.met || s.state != tc.state || !strings.Contains(s.Observed, tc.observed) {
				t.Fatalf("%+v %v", s, err)
			}
		})
	}
}

func TestWaitImageContainerMatching(t *testing.T) {
	digest := "@sha256:" + strings.Repeat("a", 64)
	for _, tc := range []struct {
		name, field, expected string
		images                []string
		met                   bool
		next                  string
	}{
		{"any regular container", "containers", waitImageV2, []string{"envoy:v1", waitImageV2}, true, ""},
		{"init container only", "initContainers", waitImageV2, []string{waitImageV2}, false, ""},
		{"digest against a tag", "containers", "acme/checkout" + digest, []string{waitImageV2}, false, "pass the tag"},
		{"tag against a digest", "containers", waitImageV2, []string{"acme/checkout" + digest}, false, "pass the digest"},
		{"tag against another tag and digest", "containers", waitImageV2, []string{waitImageV1 + digest}, false, "hasn't reached"},
		{"tag against another repository's digest", "containers", waitImageV2, []string{"localhost:5000/checkout" + digest}, false, "hasn't reached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := withTemplateImages(deploymentObj("web", 1, 1, 1, 1, 1, 1), tc.field, tc.images...)
			s, err := evaluateWaitImage(t.Context(), waitDynamic(), deploymentsGVR, obj, tc.expected, waitObjectState{})
			if err != nil || s.Met != tc.met || !strings.Contains(s.next, tc.next) {
				t.Fatalf("%+v %v", s, err)
			}
		})
	}
}

func TestWaitImageKeepsStrategyAndTerminationFirst(t *testing.T) {
	for kind, resource := range map[string]string{"StatefulSet": "statefulsets", "DaemonSet": "daemonsets"} {
		obj := waitTestObject(kind, "apps/v1", "web", map[string]any{"observedGeneration": int64(1)})
		obj.Object["spec"] = map[string]any{"updateStrategy": map[string]any{"type": "OnDelete"}}
		withTemplateImages(obj, "containers", waitImageV1)
		if _, err := evaluateWaitImage(t.Context(), waitDynamic(), waitImageGVR("apps", resource), obj, waitImageV2, waitObjectState{}); err == nil || !strings.Contains(err.Error(), "RollingUpdate strategy") {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	obj := withTemplateImages(deploymentObj("web", 1, 1, 1, 1, 1, 1), "containers", waitImageV1)
	now := metav1.Now()
	obj.SetDeletionTimestamp(&now)
	if s, err := evaluateWaitImage(t.Context(), waitDynamic(), deploymentsGVR, obj, waitImageV2, waitObjectState{}); err != nil || s.Observed != "terminating" {
		t.Fatalf("%+v %v", s, err)
	}
	ref := waitTestObject("Rollout", "argoproj.io/v1alpha1", "web", map[string]any{"observedGeneration": "1", "workloadObservedGeneration": "100", "phase": "Healthy"})
	ref.Object["spec"] = map[string]any{"workloadRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "source"}}
	source := withTemplateImages(deploymentObj("source", 1, 1, 1, 1, 1, 1), "containers", waitImageV2)
	if _, err := evaluateWaitImage(t.Context(), waitDynamic(source), waitImageGVR("argoproj.io", "rollouts"), ref, waitImageV2, waitObjectState{}); err == nil || !strings.Contains(err.Error(), "workloadRef") {
		t.Fatalf("workloadRef: %v", err)
	}
}

func TestWaitImageRefusesBadInput(t *testing.T) {
	fastWaitPolling(t)
	for name, tc := range map[string]struct {
		input waitForInput
		want  string
	}{
		"blank":    {waitForInput{Kind: "deployment", Name: "web", Image: "  "}, "blank"},
		"selector": {waitForInput{Kind: "deployment", LabelSelector: "app=web", Image: waitImageV2}, "needs name"},
		"all":      {waitForInput{Kind: "deployment", All: true, Image: waitImageV2}, "needs name"},
		"job":      {waitForInput{Kind: "job", Name: "web", Image: waitImageV2}, "condition=rollout"},
		"deleted":  {waitForInput{Kind: "deployment", Name: "web", Condition: "deleted", Image: waitImageV2}, "condition=rollout"},
		"jsonpath": {waitForInput{Kind: "deployment", Name: "web", Condition: "jsonpath={.status.replicas}=1", Image: waitImageV2}, "condition=rollout"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.input.Namespace = "shop"
			if _, _, err := waitFor(t.Context(), waitDynamic(), tc.input); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
