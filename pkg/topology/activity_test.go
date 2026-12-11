package topology

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
)

func argoRollout(pause map[string]any) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
		"metadata": map[string]any{"name": "web", "namespace": "shop"},
		"spec": map[string]any{
			"replicas": int64(4),
			"strategy": map[string]any{"canary": map[string]any{"steps": []any{
				map[string]any{"setWeight": int64(25)},
				map[string]any{"pause": pause},
			}}},
		},
		"status": map[string]any{
			"phase":            "Paused",
			"currentStepIndex": int64(1),
			"updatedReplicas":  int64(1), "readyReplicas": int64(4), "availableReplicas": int64(4),
			"pauseConditions": []any{map[string]any{"reason": "CanaryPauseStep", "startTime": "2026-11-18T10:00:00Z"}},
		},
	}}
}

func TestAnnotateRolloutAwaitsOnlyAPromotion(t *testing.T) {
	untimed := map[string]any{}
	annotateRollout(untimed, argoRollout(map[string]any{}), nil)
	awaiting, _ := untimed["awaiting"].(map[string]any)
	if awaiting["label"] != "Waiting for promotion" {
		t.Fatalf("untimed pause: awaiting = %v", untimed["awaiting"])
	}
	if awaiting["gate"] != "//1/2026-11-18T10:00:00Z" {
		t.Fatalf("untimed pause: gate = %v, want the pause it waits at", awaiting["gate"])
	}
	if rollout, _ := untimed["rollout"].(map[string]any); rollout["phase"] != "paused" || rollout["manual"] != true {
		t.Fatalf("untimed pause: rollout = %v", untimed["rollout"])
	}

	timed := map[string]any{}
	annotateRollout(timed, argoRollout(map[string]any{"duration": "5m"}), nil)
	if _, ok := timed["awaiting"]; ok {
		t.Fatalf("a timed pause ends by itself, awaiting = %v", timed["awaiting"])
	}
	if rollout, _ := timed["rollout"].(map[string]any); rollout["phase"] != "paused" || rollout["manual"] != false {
		t.Fatalf("timed pause: rollout = %v", timed["rollout"])
	}
}

// OnDelete is manual too, but someone may be deleting Pods right now; Radar
// can't tell anyone is waiting, so it shows the hold without asking.
func TestAnnotateRolloutOnDeleteIsNotAwaiting(t *testing.T) {
	replicas := int32(3)
	sts := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "shop", Generation: 2},
		Spec: appsv1.StatefulSetSpec{
			Replicas:       &replicas,
			UpdateStrategy: appsv1.StatefulSetUpdateStrategy{Type: appsv1.OnDeleteStatefulSetStrategyType},
		},
		Status: appsv1.StatefulSetStatus{
			ObservedGeneration: 2, Replicas: 3, ReadyReplicas: 3, AvailableReplicas: 3, UpdatedReplicas: 1,
			CurrentRevision: "db-1", UpdateRevision: "db-2",
		},
	}
	data := map[string]any{}
	annotateRollout(data, sts, nil)
	if rollout, _ := data["rollout"].(map[string]any); rollout["manual"] != true {
		t.Fatalf("OnDelete rollout = %v, want a manual hold", data["rollout"])
	}
	if _, ok := data["awaiting"]; ok {
		t.Fatalf("OnDelete must not read as awaiting: %v", data["awaiting"])
	}
}

func TestAnnotateRolloutLeavesSettledWorkloadsAlone(t *testing.T) {
	replicas := int32(2)
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", Generation: 1},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
		Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 2, UpdatedReplicas: 2, ReadyReplicas: 2, AvailableReplicas: 2},
	}
	data := map[string]any{}
	annotateRollout(data, deploy, nil)
	if len(data) != 0 {
		t.Fatalf("a settled Deployment carries %v", data)
	}
}

func TestAnnotateGitOpsActivity(t *testing.T) {
	hr := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "helm.toolkit.fluxcd.io/v2", "kind": "HelmRelease",
		"metadata": map[string]any{"name": "web", "namespace": "shop", "generation": int64(3)},
		"spec":     map[string]any{"timeout": "10m"},
		"status": map[string]any{"observedGeneration": int64(2), "conditions": []any{
			map[string]any{"type": "Reconciling", "status": "True", "reason": "Progressing", "message": "Running 'upgrade' action with timeout of 10m0s", "lastTransitionTime": "2026-11-18T10:00:00Z", "observedGeneration": int64(3)},
			map[string]any{"type": "Ready", "status": "Unknown", "reason": "Progressing", "message": "Running 'upgrade' action with timeout of 10m0s", "observedGeneration": int64(3)},
		}},
	}}
	data := map[string]any{}
	annotateGitOpsActivity(data, hr)
	inFlight, _ := data["inFlight"].(map[string]any)
	if inFlight["since"] != "2026-11-18T10:00:00Z" || inFlight["timeout"] != "10m" {
		t.Fatalf("upgrading HelmRelease inFlight = %v", data["inFlight"])
	}
	// Topology is read with namespace access alone; the message is the tree's.
	if _, ok := inFlight["message"]; ok {
		t.Fatalf("topology carries the controller's message: %v", inFlight)
	}

	hr.Object["status"] = map[string]any{"observedGeneration": int64(3), "conditions": []any{
		map[string]any{"type": "Ready", "status": "True", "reason": "ReconciliationSucceeded", "observedGeneration": int64(3)},
	}}
	settled := map[string]any{}
	annotateGitOpsActivity(settled, hr)
	if _, ok := settled["inFlight"]; ok {
		t.Fatalf("a settled HelmRelease has inFlight = %v", settled["inFlight"])
	}
}

// The GitOps tree on a destination cluster has no topology: it reads the live
// objects, which arrive unstructured, and replaces whatever came before.
func TestAnnotateWorkloadActivityFromLiveObjects(t *testing.T) {
	data := map[string]any{"awaiting": map[string]any{"label": "stale"}}
	AnnotateWorkloadActivity(data, argoRollout(map[string]any{}))
	if awaiting, _ := data["awaiting"].(map[string]any); awaiting["label"] != "Waiting for promotion" {
		t.Fatalf("live Rollout awaiting = %v", data["awaiting"])
	}

	deploy := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": "web", "namespace": "shop", "generation": int64(2)},
		"spec":     map[string]any{"replicas": int64(3)},
		"status":   map[string]any{"observedGeneration": int64(2), "replicas": int64(4), "updatedReplicas": int64(1), "readyReplicas": int64(3), "availableReplicas": int64(3)},
	}}
	data = map[string]any{"rollout": "stale"}
	AnnotateWorkloadActivity(data, deploy)
	if rollout, _ := data["rollout"].(map[string]any); rollout["phase"] != "progressing" {
		t.Fatalf("live Deployment rollout = %v", data["rollout"])
	}

	deploy.Object["status"] = map[string]any{"observedGeneration": int64(2), "replicas": int64(3), "updatedReplicas": int64(3), "readyReplicas": int64(3), "availableReplicas": int64(3)}
	AnnotateWorkloadActivity(data, deploy)
	if _, ok := data["rollout"]; ok {
		t.Fatalf("a finished rollout keeps %v", data["rollout"])
	}
}

func TestAnnotateFlaggerAwaiting(t *testing.T) {
	canary := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "flagger.app/v1beta1", "kind": "Canary",
		"metadata": map[string]any{"name": "web", "namespace": "shop"},
		"status":   map[string]any{"phase": "WaitingPromotion"},
	}}
	data := map[string]any{}
	annotateFlaggerAwaiting(data, canary)
	if awaiting, _ := data["awaiting"].(map[string]any); awaiting["label"] != "Waiting for promotion" {
		t.Fatalf("awaiting = %v", data["awaiting"])
	}
}

func TestAnnotateRolloutNamesANewRevisionThatCannotStart(t *testing.T) {
	replicas := int32(3)
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", UID: "deploy-uid", Generation: 2},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas, Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}},
		Status:     appsv1.DeploymentStatus{ObservedGeneration: 2, Replicas: 4, UpdatedReplicas: 1, ReadyReplicas: 3, AvailableReplicas: 3},
	}
	owner := []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "Deployment", Name: "web", UID: "deploy-uid", Controller: ptrTrue()}}
	rs := func(name, hash, revision string) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "shop", UID: types.UID(name), OwnerReferences: owner,
			Labels:      map[string]string{appsv1.DefaultDeploymentUniqueLabelKey: hash},
			Annotations: map[string]string{"deployment.kubernetes.io/revision": revision},
		}}
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "web-new-1", Namespace: "shop", Labels: map[string]string{"app": "web", appsv1.DefaultDeploymentUniqueLabelKey: "new"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-new", UID: "web-new", Controller: ptrTrue()}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "web", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
		}}},
	}
	provider := &mockProvider{pods: []*corev1.Pod{pod}, replicaSets: []*appsv1.ReplicaSet{rs("web-old", "old", "1"), rs("web-new", "new", "2")}}

	data := map[string]any{}
	annotateRollout(data, deploy, newRevisionIndex(provider))
	rollout, _ := data["rollout"].(map[string]any)
	if rollout["label"] != "New revision cannot start" || rollout["phase"] != "stalled" || rollout["detail"] != "ImagePullBackOff in the new revision" || rollout["failureGeneration"] != int64(2) {
		t.Fatalf("rollout = %v", rollout)
	}

	// A Pod another controller owns isn't the rollout's, whatever labels it
	// copied.
	stray := pod.DeepCopy()
	stray.Name = "debug-copy"
	stray.OwnerReferences = []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: "debug", UID: "job-uid", Controller: ptrTrue()}}
	strayOnly := map[string]any{}
	annotateRollout(strayOnly, deploy, newRevisionIndex(&mockProvider{pods: []*corev1.Pod{stray}, replicaSets: provider.replicaSets}))
	if rollout, _ := strayOnly["rollout"].(map[string]any); rollout["label"] != "Rolling out" {
		t.Fatalf("a stray Pod stalled the rollout: %v", strayOnly["rollout"])
	}

	// Before the Deployment reports updated replicas, the newest ReplicaSet
	// may not be the desired revision; nothing is attributed.
	unobserved := deploy.DeepCopy()
	unobserved.Status.UpdatedReplicas = 0
	early := map[string]any{}
	annotateRollout(early, unobserved, newRevisionIndex(provider))
	if rollout, _ := early["rollout"].(map[string]any); rollout["phase"] == "stalled" {
		t.Fatalf("attributed before any replica was updated: %v", early["rollout"])
	}

	// The tree reads the live object without Pods: topology's reading stands
	// while the rollout is still under way.
	live, err := runtime.DefaultUnstructuredConverter.ToUnstructured(deploy)
	if err != nil {
		t.Fatal(err)
	}
	obj := &unstructured.Unstructured{Object: live}
	obj.SetAPIVersion("apps/v1")
	obj.SetKind("Deployment")
	AnnotateWorkloadActivity(data, obj)
	if rollout, _ := data["rollout"].(map[string]any); rollout["label"] != "New revision cannot start" {
		t.Fatalf("tree replaced topology's reading: %v", data["rollout"])
	}
}

func ptrTrue() *bool { v := true; return &v }

// A Rollout's Pods are found through the ReplicaSets it controls, also when
// it takes its template from a Deployment (workloadRef) and serializes no
// selector.
func TestAnnotateRolloutFindsRolloutPodsThroughReplicaSets(t *testing.T) {
	rollout := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
		"metadata": map[string]any{"name": "web", "namespace": "shop", "uid": "rollout-uid"},
		"spec": map[string]any{
			"replicas":    int64(3),
			"workloadRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "web-template"},
			"strategy":    map[string]any{"canary": map[string]any{"steps": []any{map[string]any{"setWeight": int64(20)}}}},
		},
		"status": map[string]any{"phase": "Progressing", "currentPodHash": "abc", "updatedReplicas": int64(1), "readyReplicas": int64(3), "availableReplicas": int64(3)},
	}}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
		Name: "web-abc", Namespace: "shop", UID: "rs-uid",
		OwnerReferences: []metav1.OwnerReference{{APIVersion: "argoproj.io/v1alpha1", Kind: "Rollout", Name: "web", UID: "rollout-uid", Controller: ptrTrue()}},
	}}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "web-abc-1", Namespace: "shop", Labels: map[string]string{"rollouts-pod-template-hash": "abc"},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-abc", UID: "rs-uid", Controller: ptrTrue()}},
		},
		Status: corev1.PodStatus{Phase: corev1.PodPending, ContainerStatuses: []corev1.ContainerStatus{{
			Name: "web", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ErrImagePull"}},
		}}},
	}
	data := map[string]any{}
	annotateRollout(data, rollout, newRevisionIndex(&mockProvider{pods: []*corev1.Pod{pod}, replicaSets: []*appsv1.ReplicaSet{rs}}))
	if r, _ := data["rollout"].(map[string]any); r["label"] != "New revision cannot start" {
		t.Fatalf("rollout = %v", data["rollout"])
	}
}

func TestAnnotateRolloutSkipsAWorkloadBeingDeleted(t *testing.T) {
	replicas := int32(3)
	now := metav1.Now()
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "shop", Generation: 2, DeletionTimestamp: &now, Finalizers: []string{"example.com/hold"}},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
		Status:     appsv1.DeploymentStatus{ObservedGeneration: 2, Replicas: 4, UpdatedReplicas: 1, ReadyReplicas: 3, AvailableReplicas: 3},
	}
	data := map[string]any{}
	annotateRollout(data, deploy, nil)
	if len(data) != 0 {
		t.Fatalf("a Deployment being deleted reads as %v", data)
	}
}

// Topology's Pod-derived failure stands in the tree for the spec it was
// found for, a pause notwithstanding, and goes once the spec changes.
func TestAnnotateWorkloadActivityKeepsAFailureForItsGeneration(t *testing.T) {
	paused := argoRollout(map[string]any{})
	paused.SetGeneration(3)
	failed := func(generation int64) map[string]any {
		return map[string]any{"rollout": map[string]any{"phase": "stalled", "active": false, "label": "New revision cannot start", "failureGeneration": generation}}
	}
	same := failed(3)
	AnnotateWorkloadActivity(same, paused)
	if r, _ := same["rollout"].(map[string]any); r["label"] != "New revision cannot start" {
		t.Fatalf("same generation lost the failure: %v", same)
	}
	newer := failed(2)
	AnnotateWorkloadActivity(newer, paused)
	if awaiting, _ := newer["awaiting"].(map[string]any); awaiting["label"] != "Waiting for promotion" {
		t.Fatalf("a new spec kept the old failure: %v", newer)
	}
}

func TestAnnotateWorkloadActivityDropsAFailureOnceDeleted(t *testing.T) {
	deleting := argoRollout(map[string]any{})
	deleting.SetGeneration(3)
	now := metav1.Now()
	deleting.SetDeletionTimestamp(&now)
	data := map[string]any{"rollout": map[string]any{"phase": "stalled", "active": false, "label": "New revision cannot start", "failureGeneration": int64(3)}}
	AnnotateWorkloadActivity(data, deleting)
	if len(data) != 0 {
		t.Fatalf("a Rollout being deleted reads as %v", data)
	}
}
