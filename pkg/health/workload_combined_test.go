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

	"github.com/skyhook-io/radar/pkg/resourceid"
)

func i32(v int32) *int32 { return &v }

func ctrlRef(apiVersion, kind, name, uid string, isCtrl bool) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: apiVersion,
		Kind:       kind,
		Name:       name,
		UID:        types.UID(uid),
		Controller: &isCtrl,
	}
}

func TestPkgHealthLevelRanksUnchanged(t *testing.T) {
	if Rank(LevelHealthy) != 0 || Rank(LevelNeutral) != 0 || Rank(LevelUnknown) != 1 || Rank(LevelDegraded) != 2 || Rank(LevelUnhealthy) != 3 {
		t.Fatalf("pkg/health.Rank values must remain unchanged")
	}
}

func TestGradeWorkloadWithPods_RunningExampleAndAvailabilityRules(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)

	t.Run("running example surge pod degraded", func(t *testing.T) {
		dep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name: "podinfo", Namespace: "edge", UID: "u-dep-pod", Generation: 2,
				Annotations: map[string]string{"deployment.kubernetes.io/revision": "2"},
			},
			Spec: appsv1.DeploymentSpec{Replicas: i32(1)},
			Status: appsv1.DeploymentStatus{
				ObservedGeneration: 2, Replicas: 2, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1,
			},
		}
		surgePod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "podinfo-7f9b8c-x2k9p", Namespace: "edge"},
			Status: corev1.PodStatus{
				Phase: corev1.PodPending,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "podinfo",
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
				}},
			},
		}
		got := GradeWorkloadWithPods(dep, []*corev1.Pod{surgePod}, now)
		if got.Level != FleetDegraded || got.Reason != "ImagePullBackOff" || got.PodName != "podinfo-7f9b8c-x2k9p" || got.RolloutPhase != RolloutProgressing {
			t.Fatalf("got %+v, want degraded/ImagePullBackOff/podinfo-7f9b8c-x2k9p/progressing", got)
		}
	})

	t.Run("daemonset ready-but-unavailable uses zero-available branch", func(t *testing.T) {
		ds := &appsv1.DaemonSet{
			ObjectMeta: metav1.ObjectMeta{Name: "agent", Namespace: "kube-system", Generation: 1},
			Status: appsv1.DaemonSetStatus{
				ObservedGeneration:     1,
				DesiredNumberScheduled: 1,
				UpdatedNumberScheduled: 1,
				NumberReady:            1,
				NumberAvailable:        0, // ready != available
			},
		}
		badPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "agent-bad", Namespace: "kube-system"},
			Status: corev1.PodStatus{
				Phase: corev1.PodPending,
				ContainerStatuses: []corev1.ContainerStatus{{
					Name:  "agent",
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				}},
			},
		}
		got := GradeWorkloadWithPods(ds, []*corev1.Pod{badPod}, now)
		if got.Level != FleetUnhealthy || got.Reason != "CrashLoopBackOff" || got.PodName != "agent-bad" {
			t.Fatalf("ready-but-unavailable DaemonSet got %+v, want unhealthy", got)
		}
	})

	t.Run("terminating pod ignored and stalled/progressing rollouts", func(t *testing.T) {
		delTime := metav1.NewTime(now.Add(-10 * time.Second))
		dep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "default", Generation: 1},
			Spec:       appsv1.DeploymentSpec{Replicas: i32(1)},
			Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: 1, AvailableReplicas: 1},
		}
		termPod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "web-old", Namespace: "default", DeletionTimestamp: &delTime},
			Status:     corev1.PodStatus{Phase: corev1.PodFailed},
		}
		if got := GradeWorkloadWithPods(dep, []*corev1.Pod{termPod}, now); got.Level != FleetHealthy {
			t.Fatalf("terminating pod should be ignored, got %+v", got)
		}

		stalled := dep.DeepCopy()
		stalled.Generation = 2
		stalled.Status.ObservedGeneration = 2
		stalled.Status.Replicas = 2
		stalled.Status.Conditions = []appsv1.DeploymentCondition{{
			Type: appsv1.DeploymentProgressing, Status: corev1.ConditionFalse, Reason: "ProgressDeadlineExceeded",
		}}
		if got := GradeWorkloadWithPods(stalled, nil, now); got.Level != FleetDegraded || got.Reason != "RolloutStalled" {
			t.Fatalf("stalled rollout got %+v", got)
		}

		prog := dep.DeepCopy()
		prog.Generation = 2
		prog.Status.ObservedGeneration = 2
		prog.Status.Replicas = 2
		if got := GradeWorkloadWithPods(prog, nil, now); got.Level != FleetProgressing || got.RolloutPhase != RolloutProgressing {
			t.Fatalf("progressing rollout got %+v", got)
		}
	})

	t.Run("typed CRD dispatch and PVC", func(t *testing.T) {
		cases := []struct {
			name string
			obj  any
			want FleetLevel
		}{
			{
				name: "Argo Rollout progressing",
				obj: &unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "argoproj.io/v1alpha1", "kind": "Rollout",
					"metadata": map[string]any{"name": "app", "namespace": "prod", "generation": int64(2)},
					"spec":     map[string]any{"replicas": int64(2)},
					"status":   map[string]any{"phase": "Progressing", "updatedReplicas": int64(1), "readyReplicas": int64(2), "availableReplicas": int64(2)},
				}},
				want: FleetProgressing,
			},
			{
				name: "Flagger Canary failed",
				obj: &unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "flagger.app/v1beta1", "kind": "Canary",
					"metadata": map[string]any{"name": "app", "namespace": "prod"},
					"status":   map[string]any{"phase": "Failed"},
				}},
				want: FleetUnhealthy,
			},
			{
				name: "OpenTelemetryCollector failed",
				obj: &unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "opentelemetry.io/v1beta1", "kind": "OpenTelemetryCollector",
					"metadata": map[string]any{"name": "col", "namespace": "obs", "generation": int64(1)},
					"status": map[string]any{
						"observedGeneration": int64(1),
						"conditions":         []any{map[string]any{"type": "Ready", "status": "False", "reason": "ReconcileErr"}},
					},
				}},
				want: FleetUnhealthy,
			},
			{
				name: "AgentSandbox ready",
				obj: &unstructured.Unstructured{Object: map[string]any{
					"apiVersion": "agents.x-k8s.io/v1alpha1", "kind": "Sandbox",
					"metadata": map[string]any{"name": "sb1", "namespace": "ai", "generation": int64(1)},
					"status":   map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "True", "observedGeneration": int64(1)}}},
				}},
				want: FleetHealthy,
			},
			{
				name: "Lost PVC",
				obj: &corev1.PersistentVolumeClaim{
					ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "db"},
					Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimLost},
				},
				want: FleetUnhealthy,
			},
		}
		for _, tc := range cases {
			if got := GradeWorkloadWithPods(tc.obj, nil, now); got.Level != tc.want {
				t.Errorf("%s: got %+v, want %q", tc.name, got, tc.want)
			}
		}
	})
}

func TestActiveChildSelection_ControllerHashAndTemplateMatching(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)

	t.Run("deployment template/hash match without revision annotation and non-controller excluded", func(t *testing.T) {
		tmpl := corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "web"}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: "web:v2"}}},
		}
		dep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "web", UID: "dep-uid"},
			Spec:       appsv1.DeploymentSpec{Template: tmpl},
		}
		// Matching template (with pod-template-hash added by controller) selected even without revision annotation.
		matchRS := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:            "web-match",
				Labels:          map[string]string{appsv1.DefaultDeploymentUniqueLabelKey: "h2"},
				OwnerReferences: []metav1.OwnerReference{ctrlRef("apps/v1", "Deployment", "web", "dep-uid", true)},
			},
			Spec: appsv1.ReplicaSetSpec{
				Replicas: i32(0),
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "web", appsv1.DefaultDeploymentUniqueLabelKey: "h2"}},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: "web:v2"}}},
				},
			},
		}
		// Historical scaled-to-zero RS with old image excluded.
		oldRS := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:            "web-old",
				Labels:          map[string]string{appsv1.DefaultDeploymentUniqueLabelKey: "h1"},
				OwnerReferences: []metav1.OwnerReference{ctrlRef("apps/v1", "Deployment", "web", "dep-uid", true)},
			},
			Spec: appsv1.ReplicaSetSpec{
				Replicas: i32(0),
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "web", appsv1.DefaultDeploymentUniqueLabelKey: "h1"}},
					Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: "web:v1"}}},
				},
			},
		}
		// Non-controller ownerReference excluded even with positive replicas.
		nonCtrlRS := &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{
				Name:            "web-nonctrl",
				OwnerReferences: []metav1.OwnerReference{ctrlRef("apps/v1", "Deployment", "web", "dep-uid", false)},
			},
			Spec: appsv1.ReplicaSetSpec{Replicas: i32(2)},
		}

		got := ActiveReplicaSetsForDeployment(dep, []*appsv1.ReplicaSet{oldRS, nonCtrlRS, matchRS})
		if len(got) != 1 || got[0].Name != "web-match" {
			t.Fatalf("ActiveReplicaSetsForDeployment got %v, want [web-match]", got)
		}
	})

	t.Run("cronjob excludes non-controller jobs and selects active or latest", func(t *testing.T) {
		cj := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: "nightly", UID: "cj-uid"}}
		older := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name: "nightly-1", UID: "j1", CreationTimestamp: metav1.NewTime(now.Add(-2 * time.Hour)),
				OwnerReferences: []metav1.OwnerReference{ctrlRef("batch/v1", "CronJob", "nightly", "cj-uid", true)},
			},
			Status: batchv1.JobStatus{Failed: 1},
		}
		latest := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name: "nightly-2", UID: "j2", CreationTimestamp: metav1.NewTime(now.Add(-1 * time.Hour)),
				OwnerReferences: []metav1.OwnerReference{ctrlRef("batch/v1", "CronJob", "nightly", "cj-uid", true)},
			},
			Status: batchv1.JobStatus{Succeeded: 1},
		}
		nonCtrl := &batchv1.Job{
			ObjectMeta: metav1.ObjectMeta{
				Name: "nightly-9", UID: "j9", CreationTimestamp: metav1.NewTime(now),
				OwnerReferences: []metav1.OwnerReference{ctrlRef("batch/v1", "CronJob", "nightly", "cj-uid", false)},
			},
			Status: batchv1.JobStatus{Active: 1},
		}
		jobs := ActiveOrLatestJobsForCronJob(cj, []*batchv1.Job{older, latest, nonCtrl})
		if len(jobs) != 1 || jobs[0].Name != "nightly-2" {
			t.Fatalf("no active got %v, want [nightly-2]", jobs)
		}
		older.Status.Active = 1
		jobs = ActiveOrLatestJobsForCronJob(cj, []*batchv1.Job{older, latest, nonCtrl})
		if len(jobs) != 1 || jobs[0].Name != "nightly-1" {
			t.Fatalf("active got %v, want [nightly-1]", jobs)
		}
	})
}

func memberRef(cluster, group, kind, ns, name, uid string) RollupMemberRef {
	return RollupMemberRef{Ref: resourceid.NewRef(group, kind, ns, name), ClusterID: cluster, UID: uid}
}

func TestRollupFleetHealth_InvariantsAndCrossChunkCompetition(t *testing.T) {
	// 1. Running example: 3 healthy Deployments + 1 neutral Completed Job + 2 ungraded CRs.
	cmMembers := []RollupMember{
		{Ref: memberRef("cl_prod_eks", "apps", "Deployment", "cert-manager", "cm-1", "u1"), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetHealthy, Claims: []RollupMemberClaim{{ClaimID: "h1", Source: "helm", Attribution: ClaimBound, ManagerID: "mgmt-us/cp-cm"}}},
		{Ref: memberRef("cl_prod_eks", "apps", "Deployment", "cert-manager", "cm-2", "u2"), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetHealthy, Claims: []RollupMemberClaim{{ClaimID: "h1", Source: "helm", Attribution: ClaimBound, ManagerID: "mgmt-us/cp-cm"}}},
		{Ref: memberRef("cl_prod_eks", "apps", "Deployment", "cert-manager", "cm-3", "u3"), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetHealthy, Claims: []RollupMemberClaim{{ClaimID: "h1", Source: "helm", Attribution: ClaimBound, ManagerID: "mgmt-us/cp-cm"}}},
		{Ref: memberRef("cl_prod_eks", "batch", "Job", "cert-manager", "cm-job", "u4"), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetNeutral, Reason: "Completed", Claims: []RollupMemberClaim{{ClaimID: "h1", Source: "helm", Attribution: ClaimBound, ManagerID: "mgmt-us/cp-cm"}}},
		{Ref: memberRef("cl_prod_eks", "monitoring.coreos.com", "ServiceMonitor", "cert-manager", "cm-sm", "u5"), KindClass: KindClassUngraded, CollectionState: CollectionSynced, Exists: BoolPtr(true), Claims: []RollupMemberClaim{{ClaimID: "h1", Source: "helm", Attribution: ClaimBound, ManagerID: "mgmt-us/cp-cm"}}},
		{Ref: memberRef("cl_prod_eks", "cert-manager.io", "Certificate", "cert-manager", "cm-cert", "u6"), KindClass: KindClassUngraded, CollectionState: CollectionSynced, Exists: BoolPtr(true), Claims: []RollupMemberClaim{{ClaimID: "h1", Source: "helm", Attribution: ClaimUnverified, ManagerID: "mgmt-us/cp-cm"}}},
	}
	cm := RollupFleetHealth(cmMembers, "")
	if cm.Level != FleetHealthy || cm.Checked != 4 || cm.Neutral != 1 || cm.NotGraded != 2 || len(cm.NotGradedKinds) != 2 {
		t.Fatalf("cert-manager rollup (including unverified ungraded CR) got %+v", cm)
	}

	// 2. Bound + contradictory claim on the SAME member preserves BOTH confirmed health AND conflict.
	both := RollupFleetHealth([]RollupMember{
		{
			Ref: memberRef("c1", "apps", "Deployment", "ns", "app", "u1"), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetHealthy,
			Claims: []RollupMemberClaim{
				{ClaimID: "c-bound", Source: "direct", Attribution: ClaimBound},
				{ClaimID: "c-conflict", Source: "direct", Attribution: ClaimContradictory},
			},
		},
	}, "")
	if both.Level != FleetHealthy || both.Checked != 1 || both.AttributionConflicts != 1 {
		t.Fatalf("bound+conflict member lost conflict: %+v", both)
	}

	// 3. Unverified absent ref does NOT count as current-object health; unchecked (Exists==nil) does NOT count as Missing.
	absentUnverified := RollupFleetHealth([]RollupMember{
		{Ref: memberRef("c1", "apps", "Deployment", "ns", "missing-unv", ""), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(false), Level: FleetUnhealthy, Reason: "Missing", Claims: []RollupMemberClaim{{ClaimID: "u1", Source: "direct", Attribution: ClaimUnverified}}},
		{Ref: memberRef("c1", "apps", "Deployment", "ns", "unchecked-bound", ""), KindClass: KindClassWorkload, CollectionState: CollectionAbsentCRD, Exists: nil, Claims: []RollupMemberClaim{{ClaimID: "b1", Source: "direct", Attribution: ClaimBound}}},
	}, "")
	if absentUnverified.Checked != 0 || absentUnverified.UnverifiedHealth != nil {
		t.Fatalf("absent unverified or unchecked member must not count as checked/observed: %+v", absentUnverified)
	}

	// 4. Batch of ONLY ungraded members (even unverified) is Unknown with not_graded.
	onlyUngraded := RollupFleetHealth([]RollupMember{cmMembers[5]}, "")
	if onlyUngraded.Level != FleetUnknown || onlyUngraded.UnknownReason != "not_graded" || onlyUngraded.NotGraded != 1 {
		t.Fatalf("only-ungraded unverified rollup got %+v", onlyUngraded)
	}

	// 5. Cross-chunk multi-manager competition downgrades both bound claims to unverified,
	// while same-manager direct+helm claims stay bound and duplicate identical claims deduplicate.
	competing := RollupFleetHealth([]RollupMember{
		{Ref: memberRef("c1", "apps", "Deployment", "ns", "shared", "u1"), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetHealthy, Claims: []RollupMemberClaim{{ClaimID: "m1/w1", Source: "direct", Attribution: ClaimBound, ManagerID: "mgmt-us/cp-a"}}},
		{Ref: memberRef("c1", "apps", "Deployment", "ns", "shared", "u1"), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetHealthy, Claims: []RollupMemberClaim{{ClaimID: "m2/w1", Source: "direct", Attribution: ClaimBound, ManagerID: "mgmt-eu/cp-a"}}},
	}, "")
	if competing.Checked != 0 || competing.UnverifiedHealth == nil || competing.UnverifiedHealth.Checked != 1 || competing.UnknownReason != "unverified_attribution" {
		t.Fatalf("cross-chunk multi-manager competition must downgrade to unverified, got %+v", competing)
	}

	sameManager := RollupFleetHealth([]RollupMember{
		{Ref: memberRef("c1", "apps", "Deployment", "ns", "owned", "u1"), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetHealthy, Claims: []RollupMemberClaim{{ClaimID: "m1/w1", Source: "direct", Attribution: ClaimBound, ManagerID: "mgmt-us/cp-a"}}},
		{Ref: memberRef("c1", "apps", "Deployment", "ns", "owned", "u1"), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetHealthy, Claims: []RollupMemberClaim{{ClaimID: "m1/h1", Source: "helm", Attribution: ClaimBound, ManagerID: "mgmt-us/cp-a"}}},
		{Ref: memberRef("c1", "apps", "Deployment", "ns", "owned", "u1"), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetHealthy, Claims: []RollupMemberClaim{{ClaimID: "m1/w1", Source: "direct", Attribution: ClaimBound, ManagerID: "mgmt-us/cp-a"}}},
	}, "")
	if sameManager.Level != FleetHealthy || sameManager.Checked != 1 || sameManager.UnverifiedHealth != nil {
		t.Fatalf("same-manager direct+helm + duplicate claim must stay bound and dedup to 1, got %+v", sameManager)
	}

	// 6. Bound proven miss counts as checked + unhealthy/Missing.
	miss := RollupFleetHealth([]RollupMember{
		{Ref: memberRef("c1", "apps", "Deployment", "ns", "gone", ""), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(false), Claims: []RollupMemberClaim{{ClaimID: "b1", Source: "direct", Attribution: ClaimBound}}},
	}, "")
	if miss.Level != FleetUnhealthy || miss.Checked != 1 || miss.NotHealthy != 1 || miss.Worst == nil || miss.Worst.Reason != "Missing" {
		t.Fatalf("bound proven miss got %+v", miss)
	}

	// 7. Bound healthy observation in chunk 1 + unverified unhealthy observation in chunk 2
	// must stay confirmed healthy in either order.
	boundHealthy := RollupMember{
		Ref: memberRef("c1", "apps", "Deployment", "ns", "web", "u-web"), KindClass: KindClassWorkload,
		CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetHealthy,
		Claims: []RollupMemberClaim{{ClaimID: "c-direct", Source: "direct", Attribution: ClaimBound}},
	}
	unverifiedUnhealthy := RollupMember{
		Ref: memberRef("c1", "apps", "Deployment", "ns", "web", "u-web"), KindClass: KindClassWorkload,
		CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetUnhealthy, Reason: "CrashLoopBackOff",
		Claims: []RollupMemberClaim{{ClaimID: "c-helm", Source: "helm", Attribution: ClaimUnverified}},
	}
	for name, seq := range map[string][]RollupMember{
		"bound-first":      {boundHealthy, unverifiedUnhealthy},
		"unverified-first": {unverifiedUnhealthy, boundHealthy},
	} {
		got := RollupFleetHealth(seq, "")
		if got.Checked != 1 || got.Level != FleetHealthy || got.NotHealthy != 0 {
			t.Fatalf("%s: expected confirmed healthy (checked=1), got %+v", name, got)
		}
	}
	// Two claims from ONE observation share that observation's grade.
	singleObs := RollupFleetHealth([]RollupMember{{
		Ref: memberRef("c1", "apps", "Deployment", "ns", "web", "u-web"), KindClass: KindClassWorkload,
		CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetUnhealthy, Reason: "CrashLoopBackOff",
		Claims: []RollupMemberClaim{
			{ClaimID: "c-direct", Source: "direct", Attribution: ClaimBound},
			{ClaimID: "c-helm", Source: "helm", Attribution: ClaimUnverified},
		},
	}}, "")
	if singleObs.Checked != 1 || singleObs.Level != FleetUnhealthy {
		t.Fatalf("single observation with bound+unverified claims got %+v, want confirmed unhealthy", singleObs)
	}

	// 8. Single proven miss from direct ref (with requested UID) + Helm (without UID)
	// folds into one checked unhealthy workload keyed by spoke/GK/namespace/name.
	dupMiss := RollupFleetHealth([]RollupMember{
		{Ref: memberRef("c1", "apps", "Deployment", "ns", "absent", "old-uid"), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(false), Level: FleetUnhealthy, Reason: "Missing", Claims: []RollupMemberClaim{{ClaimID: "c-direct", Source: "direct", Attribution: ClaimBound, RequestedUID: "old-uid"}}},
		{Ref: memberRef("c1", "apps", "Deployment", "ns", "absent", ""), KindClass: KindClassWorkload, CollectionState: CollectionSynced, Exists: BoolPtr(false), Level: FleetUnhealthy, Reason: "Missing", Claims: []RollupMemberClaim{{ClaimID: "c-helm", Source: "helm", Attribution: ClaimBound}}},
	}, "")
	if dupMiss.Checked != 1 || dupMiss.NotHealthy != 1 || dupMiss.Worst == nil || dupMiss.Worst.UID != "" {
		t.Fatalf("duplicate proven miss got %+v, want checked=1 notHealthy=1 worst.UID=''", dupMiss)
	}
}

func TestGradeWorkloadWithPods_RetriedCompletedJobAndCronJob(t *testing.T) {
	now := time.Date(2026, 12, 8, 18, 0, 0, 0, time.UTC)
	failedPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "job-1-attempt1", Namespace: "ns"},
		Status:     corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Error"},
	}
	succeededPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "job-1-attempt2", Namespace: "ns"},
		Status:     corev1.PodStatus{Phase: corev1.PodSucceeded},
	}

	completedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "job-1", Namespace: "ns", UID: "j-1"},
		Status: batchv1.JobStatus{
			Succeeded: 1,
			Failed:    1,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobComplete, Status: corev1.ConditionTrue},
			},
		},
	}
	got := GradeWorkloadWithPods(completedJob, []*corev1.Pod{failedPod, succeededPod}, now)
	if got.Level != FleetNeutral || got.Reason != "Completed" {
		t.Fatalf("completed job with retained failed retry pod = %+v, want neutral/Completed", got)
	}

	runningPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "job-1-attempt2", Namespace: "ns"},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	retryingJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "job-1", Namespace: "ns", UID: "j-1"},
		Status:     batchv1.JobStatus{Active: 1, Failed: 1},
	}
	gotRetry := GradeWorkloadWithPods(retryingJob, []*corev1.Pod{failedPod, runningPod}, now)
	if gotRetry.Level != FleetNeutral || gotRetry.Reason != "Running" {
		t.Fatalf("running retry job with retained failed attempt = %+v, want neutral/Running", gotRetry)
	}

	lastSched := metav1.NewTime(now.Add(-5 * time.Minute))
	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Name: "nightly", Namespace: "ns", UID: "cj-1"},
		Spec:       batchv1.CronJobSpec{Schedule: "0 * * * *"},
		Status:     batchv1.CronJobStatus{LastScheduleTime: &lastSched},
	}
	gotCJ := GradeCronJobWithJobs(cj, []*batchv1.Job{completedJob}, map[types.UID][]*corev1.Pod{"j-1": {failedPod, succeededPod}}, now)
	if gotCJ.Level != FleetNeutral {
		t.Fatalf("CronJob with completed retried Job = %+v, want neutral", gotCJ)
	}

	failedJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "job-2", Namespace: "ns", UID: "j-2"},
		Status: batchv1.JobStatus{
			Failed: 2,
			Conditions: []batchv1.JobCondition{
				{Type: batchv1.JobFailed, Status: corev1.ConditionTrue},
			},
		},
	}
	gotCJFail := GradeCronJobWithJobs(cj, []*batchv1.Job{failedJob}, map[types.UID][]*corev1.Pod{"j-2": {failedPod}}, now)
	if gotCJFail.Level != FleetUnhealthy || gotCJFail.PodName != "job-1-attempt1" {
		t.Fatalf("CronJob with terminally failed Job = %+v, want unhealthy with podName", gotCJFail)
	}
}

func TestRollupFleetHealth_StampedMultiManagerAndUnknownBoundPreservesUnverified(t *testing.T) {
	// Two distinct managers whose direct claims both match the same cluster stamp
	// cannot distinguish ownership because Sveltos stamps carry no management ID.
	stampedCompeting := RollupFleetHealth([]RollupMember{
		{
			Ref: memberRef("c1", "apps", "Deployment", "ns", "shared", "u1"), KindClass: KindClassWorkload,
			CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetHealthy,
			Claims: []RollupMemberClaim{
				{ClaimID: "m1/w1", Source: "direct", Attribution: ClaimBound, ClusterStamped: true, StampKey: "ClusterProfile/platform@sveltos/fleet/prod", ManagerID: "mgmt-us"},
				{ClaimID: "m2/w1", Source: "direct", Attribution: ClaimBound, ClusterStamped: true, StampKey: "ClusterProfile/platform@sveltos/fleet/prod", ManagerID: "mgmt-eu"},
			},
		},
	}, "")
	if stampedCompeting.Level != FleetUnknown || stampedCompeting.Checked != 0 ||
		stampedCompeting.UnknownReason != "unverified_attribution" ||
		stampedCompeting.UnverifiedHealth == nil || stampedCompeting.UnverifiedHealth.Checked != 1 || stampedCompeting.UnverifiedHealth.Level != FleetHealthy {
		t.Fatalf("stamped multi-manager competition = %+v, want unknown confirmed + healthy unverified", stampedCompeting)
	}

	// A bound observation with no grade (Unknown) must not suppress an authorized
	// unverified observation for the same UID.
	boundUnknownPlusUnverified := RollupFleetHealth([]RollupMember{
		{
			Ref: memberRef("c1", "flagger.app", "Canary", "ns", "web", "u-canary"), KindClass: KindClassWorkload,
			CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetUnknown,
			Claims: []RollupMemberClaim{{ClaimID: "c-bound", Source: "direct", Attribution: ClaimBound}},
		},
		{
			Ref: memberRef("c1", "flagger.app", "Canary", "ns", "web", "u-canary"), KindClass: KindClassWorkload,
			CollectionState: CollectionSynced, Exists: BoolPtr(true), Level: FleetHealthy,
			Claims: []RollupMemberClaim{{ClaimID: "c-unv", Source: "helm", Attribution: ClaimUnverified}},
		},
	}, "")
	if boundUnknownPlusUnverified.Level != FleetUnknown || boundUnknownPlusUnverified.Checked != 0 ||
		boundUnknownPlusUnverified.UnknownReason != "unverified_attribution" ||
		boundUnknownPlusUnverified.UnverifiedHealth == nil || boundUnknownPlusUnverified.UnverifiedHealth.Checked != 1 ||
		boundUnknownPlusUnverified.UnverifiedHealth.Level != FleetHealthy {
		t.Fatalf("bound unknown + unverified healthy = %+v, want unknown confirmed (checked=0) + unverified healthy (checked=1)", boundUnknownPlusUnverified)
	}
}
