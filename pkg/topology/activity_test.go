package topology

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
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
	annotateRollout(untimed, argoRollout(map[string]any{}))
	awaiting, _ := untimed["awaiting"].(map[string]any)
	if awaiting["label"] != "Waiting for promotion" {
		t.Fatalf("untimed pause: awaiting = %v", untimed["awaiting"])
	}
	if rollout, _ := untimed["rollout"].(map[string]any); rollout["phase"] != "paused" || rollout["manual"] != true {
		t.Fatalf("untimed pause: rollout = %v", untimed["rollout"])
	}

	timed := map[string]any{}
	annotateRollout(timed, argoRollout(map[string]any{"duration": "5m"}))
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
	annotateRollout(data, sts)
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
	annotateRollout(data, deploy)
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
