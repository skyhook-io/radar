package health

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

func i32(v int32) *int32 { return &v }

func TestPkgHealthLevelRanksUnchanged(t *testing.T) {
	if Rank(LevelHealthy) != 0 || Rank(LevelNeutral) != 0 || Rank(LevelUnknown) != 1 || Rank(LevelDegraded) != 2 || Rank(LevelUnhealthy) != 3 {
		t.Fatalf("pkg/health.Rank values must remain unchanged")
	}
}

func TestGradeWorkloadWithPods_RunningExampleSurgePodDegraded(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "podinfo",
			Namespace:   "edge",
			UID:         "u-dep-pod",
			Generation:  2,
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
		},
		Spec: appsv1.DeploymentSpec{Replicas: i32(1)},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 2,
			Replicas:           2,
			UpdatedReplicas:    1,
			ReadyReplicas:      1,
			AvailableReplicas:  1,
		},
	}
	surgePod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "podinfo-7f9b8c-x2k9p", Namespace: "edge"},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "podinfo",
				State: corev1.ContainerState{
					Waiting: &corev1.ContainerStateWaiting{
						Reason:  "ImagePullBackOff",
						Message: "Back-off pulling image",
					},
				},
			}},
		},
	}

	got := GradeWorkloadWithPods(dep, []*corev1.Pod{surgePod}, now)
	if got.Level != FleetDegraded || got.Reason != "ImagePullBackOff" || got.PodName != "podinfo-7f9b8c-x2k9p" || got.RolloutPhase != RolloutProgressing {
		t.Fatalf("got %+v, want degraded/ImagePullBackOff/podinfo-7f9b8c-x2k9p/progressing", got)
	}
}

func TestGradeWorkloadWithPods_FatalPodWithZeroAvailableIsUnhealthy(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: "default", Generation: 2},
		Spec:       appsv1.DeploymentSpec{Replicas: i32(1)},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1, // converging -> controller returns neutral
			Replicas:           1,
			ReadyReplicas:      0,
			AvailableReplicas:  0,
		},
	}
	badPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "api-bad", Namespace: "default"},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name: "api",
				State: corev1.ContainerState{
					Waiting: &corev1.ContainerStateWaiting{Reason: "ErrImagePull"},
				},
			}},
		},
	}

	got := GradeWorkloadWithPods(dep, []*corev1.Pod{badPod}, now)
	if got.Level != FleetUnhealthy || got.Reason != "ErrImagePull" || got.PodName != "api-bad" {
		t.Fatalf("got %+v, want unhealthy/ErrImagePull/api-bad", got)
	}
}

func TestGradeWorkloadWithPods_TerminatingPodIgnored(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	delTime := metav1.NewTime(now.Add(-10 * time.Second))
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", Generation: 1},
		Spec:       appsv1.DeploymentSpec{Replicas: i32(1)},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1,
			Replicas:           1,
			UpdatedReplicas:    1,
			ReadyReplicas:      1,
			AvailableReplicas:  1,
		},
	}
	terminatingPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "web-old", Namespace: "default", DeletionTimestamp: &delTime},
		Status: corev1.PodStatus{
			Phase: corev1.PodFailed,
		},
	}

	got := GradeWorkloadWithPods(dep, []*corev1.Pod{terminatingPod}, now)
	if got.Level != FleetHealthy {
		t.Fatalf("terminating pod should be ignored, got %+v", got)
	}
}

func TestGradeWorkloadWithPods_RolloutStalledAndProgressing(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	stalled := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", Generation: 2},
		Spec:       appsv1.DeploymentSpec{Replicas: i32(1)},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 2,
			Replicas:           2,
			UpdatedReplicas:    1,
			ReadyReplicas:      1,
			AvailableReplicas:  1,
			Conditions: []appsv1.DeploymentCondition{{
				Type:    appsv1.DeploymentProgressing,
				Status:  corev1.ConditionFalse,
				Reason:  "ProgressDeadlineExceeded",
				Message: "ReplicaSet has timed out progressing",
			}},
		},
	}
	gotStalled := GradeWorkloadWithPods(stalled, nil, now)
	if gotStalled.Level != FleetDegraded || gotStalled.Reason != "RolloutStalled" || gotStalled.RolloutPhase != RolloutStalled {
		t.Fatalf("stalled rollout got %+v", gotStalled)
	}

	progressing := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", Generation: 2},
		Spec:       appsv1.DeploymentSpec{Replicas: i32(2)},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 2,
			Replicas:           3,
			UpdatedReplicas:    1,
			ReadyReplicas:      2,
			AvailableReplicas:  2,
		},
	}
	gotProg := GradeWorkloadWithPods(progressing, nil, now)
	if gotProg.Level != FleetProgressing || gotProg.RolloutPhase != RolloutProgressing {
		t.Fatalf("progressing rollout got %+v", gotProg)
	}
}

func TestGradeWorkloadWithPods_TypedCRDDispatch(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)

	rollout := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "argoproj.io/v1alpha1",
		"kind":       "Rollout",
		"metadata":   map[string]any{"name": "app", "namespace": "prod", "generation": int64(2)},
		"spec":       map[string]any{"replicas": int64(2)},
		"status":     map[string]any{"phase": "Progressing", "updatedReplicas": int64(1), "readyReplicas": int64(2), "availableReplicas": int64(2)},
	}}
	if got := GradeWorkloadWithPods(rollout, nil, now); got.Level != FleetProgressing {
		t.Fatalf("Argo Rollout progressing got %+v", got)
	}

	canary := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "flagger.app/v1beta1",
		"kind":       "Canary",
		"metadata":   map[string]any{"name": "app", "namespace": "prod"},
		"status":     map[string]any{"phase": "Failed"},
	}}
	if got := GradeWorkloadWithPods(canary, nil, now); got.Level != FleetUnhealthy {
		t.Fatalf("Flagger Canary failed got %+v", got)
	}

	otel := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "opentelemetry.io/v1beta1",
		"kind":       "OpenTelemetryCollector",
		"metadata":   map[string]any{"name": "collector", "namespace": "obs", "generation": int64(1)},
		"status": map[string]any{
			"observedGeneration": int64(1),
			"conditions": []any{
				map[string]any{"type": "Ready", "status": "False", "reason": "ReconcileErr"},
			},
		},
	}}
	if got := GradeWorkloadWithPods(otel, nil, now); got.Level != FleetUnhealthy {
		t.Fatalf("OpenTelemetryCollector failed got %+v", got)
	}

	sandbox := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "agents.x-k8s.io/v1alpha1",
		"kind":       "Sandbox",
		"metadata":   map[string]any{"name": "sb1", "namespace": "ai", "generation": int64(1)},
		"status": map[string]any{
			"conditions": []any{
				map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)},
			},
		},
	}}
	if got := GradeWorkloadWithPods(sandbox, nil, now); got.Level != FleetHealthy {
		t.Fatalf("AgentSandbox ready got %+v", got)
	}

	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "db"},
		Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimLost},
	}
	if got := GradeWorkloadWithPods(pvc, nil, now); got.Level != FleetUnhealthy || got.Reason != "Lost" {
		t.Fatalf("Lost PVC got %+v", got)
	}
}

func TestActiveReplicaSetsAndCronJobSelection(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)

	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "web",
			Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
		},
	}
	oldRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Name: "web-rev1", Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"}},
		Spec:       appsv1.ReplicaSetSpec{Replicas: i32(0)},
	}
	activeRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Name: "web-rev2", Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"}},
		Spec:       appsv1.ReplicaSetSpec{Replicas: i32(1)},
	}
	surgeRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Name: "web-rev3", Annotations: map[string]string{"deployment.kubernetes.io/revision": "3"}},
		Spec:       appsv1.ReplicaSetSpec{Replicas: i32(1)},
	}
	selectedRS := ActiveReplicaSetsForDeployment(dep, []*appsv1.ReplicaSet{oldRS, activeRS, surgeRS})
	if len(selectedRS) != 2 || selectedRS[0].Name != "web-rev2" || selectedRS[1].Name != "web-rev3" {
		t.Fatalf("ActiveReplicaSetsForDeployment got %v, want [web-rev2 web-rev3]", selectedRS)
	}

	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly"},
	}
	olderJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly-1", UID: types.UID("j1"), CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Hour))},
		Status:     batchv1.JobStatus{Failed: 1},
	}
	latestJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly-2", UID: types.UID("j2"), CreationTimestamp: metav1.NewTime(now.Add(-1 * time.Hour))},
		Status:     batchv1.JobStatus{Succeeded: 1},
	}
	jobs := ActiveOrLatestJobsForCronJob(cj, []*batchv1.Job{olderJob, latestJob})
	if len(jobs) != 1 || jobs[0].Name != "nightly-2" {
		t.Fatalf("ActiveOrLatestJobsForCronJob(no active) got %v, want [nightly-2]", jobs)
	}
	olderJob.Status.Active = 1
	jobs = ActiveOrLatestJobsForCronJob(cj, []*batchv1.Job{olderJob, latestJob})
	if len(jobs) != 1 || jobs[0].Name != "nightly-1" {
		t.Fatalf("ActiveOrLatestJobsForCronJob(active) got %v, want [nightly-1]", jobs)
	}
}

func TestRollupFleetHealth_AlgebraAndRunningExample(t *testing.T) {
	// Cert-manager running example: 3 healthy Deployments + 1 neutral Completed Job + 2 ungraded CRs.
	cmMembers := []RollupMember{
		{Ref: RollupMemberRef{ClusterID: "cl_prod_eks", Group: "apps", Kind: "Deployment", Namespace: "cert-manager", Name: "cert-manager", UID: "u-cm-1"}, KindClass: KindClassWorkload, CollectionState: "synced", Exists: true, Level: FleetHealthy, Claims: []RollupMemberClaim{{ClaimID: "cp-cm-1/h1", Source: "helm", Attribution: ClaimBound}}},
		{Ref: RollupMemberRef{ClusterID: "cl_prod_eks", Group: "apps", Kind: "Deployment", Namespace: "cert-manager", Name: "cert-manager-cainjector", UID: "u-cm-2"}, KindClass: KindClassWorkload, CollectionState: "synced", Exists: true, Level: FleetHealthy, Claims: []RollupMemberClaim{{ClaimID: "cp-cm-1/h1", Source: "helm", Attribution: ClaimBound}}},
		{Ref: RollupMemberRef{ClusterID: "cl_prod_eks", Group: "apps", Kind: "Deployment", Namespace: "cert-manager", Name: "cert-manager-webhook", UID: "u-cm-3"}, KindClass: KindClassWorkload, CollectionState: "synced", Exists: true, Level: FleetHealthy, Claims: []RollupMemberClaim{{ClaimID: "cp-cm-1/h1", Source: "helm", Attribution: ClaimBound}}},
		{Ref: RollupMemberRef{ClusterID: "cl_prod_eks", Group: "batch", Kind: "Job", Namespace: "cert-manager", Name: "cert-manager-startupapicheck", UID: "u-cm-4"}, KindClass: KindClassWorkload, CollectionState: "synced", Exists: true, Level: FleetNeutral, Reason: "Completed", Claims: []RollupMemberClaim{{ClaimID: "cp-cm-1/h1", Source: "helm", Attribution: ClaimBound}}},
		{Ref: RollupMemberRef{ClusterID: "cl_prod_eks", Group: "monitoring.coreos.com", Kind: "ServiceMonitor", Namespace: "cert-manager", Name: "cert-manager", UID: "u-cm-5"}, KindClass: KindClassUngraded, CollectionState: "synced", Exists: true, Claims: []RollupMemberClaim{{ClaimID: "cp-cm-1/h1", Source: "helm", Attribution: ClaimBound}}},
		{Ref: RollupMemberRef{ClusterID: "cl_prod_eks", Group: "cert-manager.io", Kind: "Certificate", Namespace: "cert-manager", Name: "cert-manager-webhook-ca", UID: "u-cm-6"}, KindClass: KindClassUngraded, CollectionState: "synced", Exists: true, Claims: []RollupMemberClaim{{ClaimID: "cp-cm-1/h1", Source: "helm", Attribution: ClaimBound}}},
	}
	cm := RollupFleetHealth(cmMembers, "")
	if cm.Level != FleetHealthy || cm.Checked != 4 || cm.Neutral != 1 || cm.NotGraded != 2 || cm.Worst != nil {
		t.Fatalf("cert-manager rollup got %+v", cm)
	}
	if len(cm.NotGradedKinds) != 2 || cm.NotGradedKinds[0] != "cert-manager.io/Certificate" || cm.NotGradedKinds[1] != "monitoring.coreos.com/ServiceMonitor" {
		t.Fatalf("cert-manager notGradedKinds got %v", cm.NotGradedKinds)
	}

	// All-neutral stays neutral.
	allNeutral := RollupFleetHealth([]RollupMember{cmMembers[3]}, "")
	if allNeutral.Level != FleetNeutral || allNeutral.Checked != 1 || allNeutral.Neutral != 1 {
		t.Fatalf("all-neutral rollup got %+v", allNeutral)
	}

	// Deduplication across direct + helm claims for same workload UID, plus unverified and contradictory separation.
	mixed := RollupFleetHealth([]RollupMember{
		{Ref: RollupMemberRef{ClusterID: "c1", Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "app", UID: "u1"}, KindClass: KindClassWorkload, CollectionState: "synced", Exists: true, Level: FleetHealthy, Claims: []RollupMemberClaim{{ClaimID: "direct-1", Source: "direct", Attribution: ClaimBound}, {ClaimID: "helm-1", Source: "helm", Attribution: ClaimBound}}},
		{Ref: RollupMemberRef{ClusterID: "c1", Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "app", UID: "u1"}, KindClass: KindClassWorkload, CollectionState: "synced", Exists: true, Level: FleetHealthy, Claims: []RollupMemberClaim{{ClaimID: "helm-1", Source: "helm", Attribution: ClaimBound}}},
		{Ref: RollupMemberRef{ClusterID: "c1", Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "unverified-app", UID: "u2"}, KindClass: KindClassWorkload, CollectionState: "synced", Exists: true, Level: FleetUnhealthy, Reason: "NoneReady", Claims: []RollupMemberClaim{{ClaimID: "helm-2", Source: "helm", Attribution: ClaimUnverified}}},
		{Ref: RollupMemberRef{ClusterID: "c1", Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "conflict-app", UID: "u3"}, KindClass: KindClassWorkload, CollectionState: "synced", Exists: true, Level: FleetUnhealthy, Reason: "NoneReady", Claims: []RollupMemberClaim{{ClaimID: "direct-3", Source: "direct", Attribution: ClaimContradictory}}},
	}, "")
	if mixed.Level != FleetHealthy || mixed.Checked != 1 || mixed.NotHealthy != 0 || mixed.AttributionConflicts != 1 {
		t.Fatalf("mixed rollup confirmed part got %+v", mixed)
	}
	if mixed.UnverifiedHealth == nil || mixed.UnverifiedHealth.Level != FleetUnhealthy || mixed.UnverifiedHealth.Checked != 1 {
		t.Fatalf("mixed rollup unverified part got %+v", mixed.UnverifiedHealth)
	}

	// Conclusively missing bound workload counts as checked + unhealthy/Missing; unsynced does NOT.
	missingRollup := RollupFleetHealth([]RollupMember{
		{Ref: RollupMemberRef{ClusterID: "c1", Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "gone"}, KindClass: KindClassWorkload, CollectionState: "synced", Exists: false, Claims: []RollupMemberClaim{{ClaimID: "d1", Source: "direct", Attribution: ClaimBound}}},
		{Ref: RollupMemberRef{ClusterID: "c1", Group: "apps", Kind: "Deployment", Namespace: "ns", Name: "uncollected"}, KindClass: KindClassWorkload, CollectionState: "unsynced", Exists: false, Claims: []RollupMemberClaim{{ClaimID: "d2", Source: "direct", Attribution: ClaimBound}}},
	}, "")
	if missingRollup.Level != FleetUnhealthy || missingRollup.Checked != 1 || missingRollup.NotHealthy != 1 || missingRollup.Worst == nil || missingRollup.Worst.Reason != "Missing" {
		t.Fatalf("missing rollup got %+v", missingRollup)
	}

	// Zero checked -> unknown with mandatory reason.
	onlyUngraded := RollupFleetHealth([]RollupMember{cmMembers[4]}, "")
	if onlyUngraded.Level != FleetUnknown || onlyUngraded.Checked != 0 || onlyUngraded.UnknownReason != "not_graded" || onlyUngraded.NotGraded != 1 {
		t.Fatalf("only-ungraded rollup got %+v", onlyUngraded)
	}
}
