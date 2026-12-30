package k8s

import (
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/k8score"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

func ptr32(i int32) *int32 { return &i }

func boolPtr(v bool) *bool { return &v }

// Exercises the bind-time detector end-to-end: a Pending pod the scheduler
// rejected on arch, with the node-fit resolver naming the offending label.
func TestDetectSchedulingProblems_BindTime(t *testing.T) {
	defer ResetTestState()
	node := func(name string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"kubernetes.io/arch": "amd64"}}}
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod"},
		Spec:       corev1.PodSpec{NodeSelector: map[string]string{"kubernetes.io/arch": "arm64"}},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{{
				Type:    corev1.PodScheduled,
				Status:  corev1.ConditionFalse,
				Reason:  "Unschedulable",
				Message: "0/2 nodes are available: 2 node(s) didn't match Pod's node affinity/selector.",
			}},
		},
	}
	if err := InitTestResourceCache(fake.NewClientset(node("n1"), node("n2"), pod)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectSchedulingProblems(GetResourceCache(), "prod")

	if !findProblem(problems, "Pod", "prod", "web", "Unschedulable") {
		t.Fatalf("expected Unschedulable Pod problem, got %+v", problems)
	}
	for _, p := range problems {
		if p.Name == "web" {
			for _, want := range []string{"kubernetes.io/arch", "arm64", "amd64"} {
				if !strings.Contains(p.Message, want) {
					t.Errorf("message %q should name the offending label %q", p.Message, want)
				}
			}
		}
	}
}

// Exercises the admission FailedCreate path: dedup to one row per object, the
// recovered-workload cross-check (created-but-not-ready is skipped), and that
// the LATEST event wins when the active blocker changed (quota → webhook).
func TestDetectAdmissionProblems_FailedCreateCrossCheck(t *testing.T) {
	defer ResetTestState()
	createdAt := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	// replicas = pods actually CREATED. "blocked" = couldn't create (replicas<2);
	// created-but-not-ready (replicas==2, ready==0, e.g. now unschedulable) is
	// NOT admission-blocked and must be skipped.
	rs := func(name string, replicas int32) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", CreationTimestamp: metav1.NewTime(createdAt)},
			Spec:       appsv1.ReplicaSetSpec{Replicas: ptr32(2)},
			Status:     appsv1.ReplicaSetStatus{Replicas: replicas, ReadyReplicas: 0},
		}
	}
	evt := func(name, rsName, msg string, last metav1.Time) *corev1.Event {
		return &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: name, Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: "ReplicaSet", Namespace: "prod", Name: rsName},
			Reason:         "FailedCreate",
			Type:           corev1.EventTypeWarning,
			Message:        msg,
			LastTimestamp:  last,
		}
	}
	quotaMsg := `Error creating: pods "x" is forbidden: exceeded quota: mem-quota, used: requests.memory=2Gi, limited: requests.memory=2Gi`
	webhookMsg := `Error creating: admission webhook "vpod.example.com" denied the request: blocked`
	nowT := metav1.Now()
	oldT := metav1.NewTime(nowT.Add(-10 * time.Minute))

	// rs-blocked has two events: an OLDER quota rejection and a NEWER webhook
	// rejection (the active blocker changed). Expect exactly one row, carrying
	// the LATEST reason (webhook) — not whichever the informer iterates first.
	if err := InitTestResourceCache(fake.NewClientset(
		rs("rs-blocked", 0), rs("rs-ok", 2),
		evt("e1", "rs-blocked", quotaMsg, oldT), evt("e1b", "rs-blocked", webhookMsg, nowT),
		evt("e2", "rs-ok", quotaMsg, nowT),
		evt("e3", "rs-deleted", quotaMsg, nowT),
	)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectAdmissionProblems(GetResourceCache(), "prod")

	if !findProblem(problems, "ReplicaSet", "prod", "rs-blocked", "WebhookDenied") {
		t.Errorf("rs-blocked should surface the LATEST blocker (WebhookDenied), got %+v", problems)
	}
	blockedRows := 0
	for _, p := range problems {
		if p.Name == "rs-blocked" {
			blockedRows++
			if !p.OnsetUnknown || !p.OnsetAt.IsZero() || !p.ResourceCreatedAt.Equal(createdAt) || p.AgeSeconds < 3599 || p.AgeSeconds > 3601 {
				t.Errorf("timestamp-less FailedCreate provenance = onset:%v unknown:%v created:%v age:%d", p.OnsetAt, p.OnsetUnknown, p.ResourceCreatedAt, p.AgeSeconds)
			}
			if p.Reason == "QuotaExceeded" {
				t.Errorf("stale (older) quota event must not win over the newer webhook one: %+v", p)
			}
		}
		if p.Name == "rs-ok" {
			t.Errorf("ReplicaSet with pods created (replicas met) but not ready — e.g. now unschedulable — is not admission-blocked and must be skipped: %+v", p)
		}
		if p.Name == "rs-deleted" {
			t.Errorf("deleted/replaced ReplicaSet must not surface a ghost admission issue from a lingering event: %+v", p)
		}
	}
	if blockedRows != 1 {
		t.Errorf("expected exactly 1 row for rs-blocked (deduped by object), got %d: %+v", blockedRows, problems)
	}
}

func TestDetectAdmissionProblems_FailedCreateDeploymentBlockedRollout(t *testing.T) {
	defer ResetTestState()
	nowT := metav1.Now()
	quotaMsg := `Error creating: pods "x" is forbidden: exceeded quota: mem-quota, used: requests.memory=2Gi, limited: requests.memory=2Gi`
	deploy := func(name string, updatedReplicas int32) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr32(3)},
			Status: appsv1.DeploymentStatus{
				Replicas:        3, // old ReplicaSet still satisfies total replicas
				UpdatedReplicas: updatedReplicas,
			},
		}
	}
	evt := func(name, deployName string) *corev1.Event {
		return &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: name, Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: "Deployment", Namespace: "prod", Name: deployName},
			Reason:         "FailedCreate",
			Type:           corev1.EventTypeWarning,
			Message:        quotaMsg,
			LastTimestamp:  nowT,
		}
	}
	if err := InitTestResourceCache(fake.NewClientset(
		deploy("rollout-blocked", 1),
		deploy("rollout-complete", 3),
		evt("e-rollout-blocked", "rollout-blocked"),
		evt("e-rollout-complete", "rollout-complete"),
	)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectAdmissionProblems(GetResourceCache(), "prod")
	if !findProblem(problems, "Deployment", "prod", "rollout-blocked", "QuotaExceeded") {
		t.Fatalf("blocked rolling update should surface Deployment admission issue, got %+v", problems)
	}
	for _, p := range problems {
		if p.Name == "rollout-complete" {
			t.Fatalf("completed rollout with lingering event must not surface admission issue: %+v", p)
		}
	}
}

func TestAdmissionTargetIdentityIncludesAPIGroup(t *testing.T) {
	defer ResetTestState()
	createdAt := metav1.NewTime(time.Now().UTC().Add(-time.Hour))
	replicas := int32(1)
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "checkout", Namespace: "prod", CreationTimestamp: createdAt},
		Spec:       appsv1.DeploymentSpec{Replicas: &replicas},
		Status:     appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1},
	}
	if err := InitTestResourceCache(fake.NewClientset(deployment)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}

	appsRef := corev1.ObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "prod", Name: "checkout"}
	customRef := corev1.ObjectReference{APIVersion: "delivery.example.io/v1", Kind: "Deployment", Namespace: "prod", Name: "checkout"}

	if admissionProblemKey(admissionObjectGroup(appsRef), appsRef.Kind, appsRef.Namespace, appsRef.Name) ==
		admissionProblemKey(admissionObjectGroup(customRef), customRef.Kind, customRef.Namespace, customRef.Name) {
		t.Fatal("same-named resources in different API groups must not share admission identity")
	}
	if admissionTargetStillBlocked(GetResourceCache(), appsRef) {
		t.Fatal("healthy apps Deployment should retire its lingering FailedCreate event")
	}
	if !admissionTargetStillBlocked(GetResourceCache(), customRef) {
		t.Fatal("custom Deployment must not be cross-checked against the same-named apps Deployment")
	}
	if got := admissionTargetCreatedAt(GetResourceCache(), customRef); !got.IsZero() {
		t.Fatalf("custom Deployment inherited apps Deployment creation time: %v", got)
	}
}

func TestDetectAdmissionProblems_ReplicaFailureConditionFallback(t *testing.T) {
	defer ResetTestState()
	nowT := metav1.Now()
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "search", Namespace: "prod"},
		Spec:       appsv1.DeploymentSpec{Replicas: ptr32(3)},
		Status: appsv1.DeploymentStatus{
			Replicas: 1,
			Conditions: []appsv1.DeploymentCondition{{
				Type:               appsv1.DeploymentReplicaFailure,
				Status:             corev1.ConditionTrue,
				Reason:             "FailedCreate",
				Message:            `pods "search-x" is forbidden: exceeded quota: memory-limit-quota, requested: limits.memory=1Gi, used: limits.memory=1Gi, limited: limits.memory=1Gi`,
				LastTransitionTime: nowT,
			}},
		},
	}
	if err := InitTestResourceCache(fake.NewClientset(deploy)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectAdmissionProblems(GetResourceCache(), "prod")
	if !findProblem(problems, "Deployment", "prod", "search", "QuotaExceeded") {
		t.Fatalf("expected Deployment quota condition fallback, got %+v", problems)
	}
}

func TestDetectAdmissionProblems_ReplicaFailureConditionFallbackWithoutEvents(t *testing.T) {
	nowT := metav1.Now()
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "search", Namespace: "prod"},
		Spec:       appsv1.DeploymentSpec{Replicas: ptr32(3)},
		Status: appsv1.DeploymentStatus{
			Replicas: 1,
			Conditions: []appsv1.DeploymentCondition{{
				Type:               appsv1.DeploymentReplicaFailure,
				Status:             corev1.ConditionTrue,
				Reason:             "FailedCreate",
				Message:            `pods "search-x" is forbidden: exceeded quota: memory-limit-quota, requested: limits.memory=1Gi, used: limits.memory=1Gi, limited: limits.memory=1Gi`,
				LastTransitionTime: nowT,
			}},
		},
	}
	core, err := k8score.NewResourceCache(k8score.CacheConfig{
		Client: fake.NewClientset(deploy),
		ResourceTypes: map[string]bool{
			"deployments": true,
		},
		DeferredTypes: map[string]bool{},
	})
	if err != nil {
		t.Fatalf("NewResourceCache: %v", err)
	}
	t.Cleanup(core.Stop)
	cache := &ResourceCache{ResourceCache: core}
	if cache.Events() != nil {
		t.Fatal("test setup expected Events lister to be unavailable")
	}
	problems := DetectAdmissionProblems(cache, "prod")
	if !findProblem(problems, "Deployment", "prod", "search", "QuotaExceeded") {
		t.Fatalf("expected condition fallback without Events lister, got %+v", problems)
	}
}

func TestDetectAdmissionProblems_ReplicaFailureConditionFallbackForBlockedRollout(t *testing.T) {
	defer ResetTestState()
	nowT := metav1.Now()
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "search", Namespace: "prod"},
		Spec:       appsv1.DeploymentSpec{Replicas: ptr32(3)},
		Status: appsv1.DeploymentStatus{
			Replicas:        3,
			UpdatedReplicas: 1,
			Conditions: []appsv1.DeploymentCondition{{
				Type:               appsv1.DeploymentReplicaFailure,
				Status:             corev1.ConditionTrue,
				Reason:             "FailedCreate",
				Message:            `pods "search-x" is forbidden: exceeded quota: memory-limit-quota, requested: limits.memory=1Gi, used: limits.memory=1Gi, limited: limits.memory=1Gi`,
				LastTransitionTime: nowT,
			}},
		},
	}
	if err := InitTestResourceCache(fake.NewClientset(deploy)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectAdmissionProblems(GetResourceCache(), "prod")
	if !findProblem(problems, "Deployment", "prod", "search", "QuotaExceeded") {
		t.Fatalf("expected Deployment quota condition fallback for blocked rollout, got %+v", problems)
	}
}

func TestDetectAdmissionProblems_DeploymentEventSuppressesReplicaSetCondition(t *testing.T) {
	defer ResetTestState()
	nowT := metav1.Now()
	message := `pods "search-x" is forbidden: exceeded quota: memory-limit-quota, requested: limits.memory=1Gi, used: limits.memory=1Gi, limited: limits.memory=1Gi`
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "search", Namespace: "prod"},
		Spec:       appsv1.DeploymentSpec{Replicas: ptr32(3)},
		Status:     appsv1.DeploymentStatus{Replicas: 1, UpdatedReplicas: 1},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "search-abc123",
			Namespace: "prod",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "search",
				Controller: boolPtr(true),
			}},
		},
		Spec: appsv1.ReplicaSetSpec{Replicas: ptr32(3)},
		Status: appsv1.ReplicaSetStatus{
			Replicas: 1,
			Conditions: []appsv1.ReplicaSetCondition{{
				Type:               appsv1.ReplicaSetReplicaFailure,
				Status:             corev1.ConditionTrue,
				Reason:             "FailedCreate",
				Message:            message,
				LastTransitionTime: nowT,
			}},
		},
	}
	evt := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "quota-event", Namespace: "prod"},
		InvolvedObject: corev1.ObjectReference{Kind: "Deployment", Namespace: "prod", Name: "search"},
		Reason:         "FailedCreate",
		Type:           corev1.EventTypeWarning,
		Message:        `Error creating: ` + message,
		LastTimestamp:  nowT,
	}
	if err := InitTestResourceCache(fake.NewClientset(deploy, rs, evt)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectAdmissionProblems(GetResourceCache(), "prod")
	if !findProblem(problems, "Deployment", "prod", "search", "QuotaExceeded") {
		t.Fatalf("expected Deployment event problem, got %+v", problems)
	}
	for _, p := range problems {
		if p.Kind == "ReplicaSet" && p.Name == "search-abc123" {
			t.Fatalf("ReplicaSet condition duplicated Deployment event problem: %+v", problems)
		}
	}
}

func TestDetectAdmissionProblems_ConditionFallbackDoesNotDuplicateReplicaSetEvent(t *testing.T) {
	defer ResetTestState()
	nowT := metav1.Now()
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "search", Namespace: "prod"},
		Spec:       appsv1.DeploymentSpec{Replicas: ptr32(3)},
		Status: appsv1.DeploymentStatus{
			Replicas: 1,
			Conditions: []appsv1.DeploymentCondition{{
				Type:               appsv1.DeploymentReplicaFailure,
				Status:             corev1.ConditionTrue,
				Reason:             "FailedCreate",
				Message:            `pods "search-x" is forbidden: exceeded quota: memory-limit-quota, requested: limits.memory=1Gi, used: limits.memory=1Gi, limited: limits.memory=1Gi`,
				LastTransitionTime: nowT,
			}},
		},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "search-abc123",
			Namespace: "prod",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "search",
				Controller: boolPtr(true),
			}},
		},
		Spec:   appsv1.ReplicaSetSpec{Replicas: ptr32(3)},
		Status: appsv1.ReplicaSetStatus{Replicas: 1},
	}
	evt := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "quota-event", Namespace: "prod"},
		InvolvedObject: corev1.ObjectReference{Kind: "ReplicaSet", Namespace: "prod", Name: "search-abc123"},
		Reason:         "FailedCreate",
		Type:           corev1.EventTypeWarning,
		Message:        `Error creating: pods "search-x" is forbidden: exceeded quota: memory-limit-quota, requested: limits.memory=1Gi, used: limits.memory=1Gi, limited: limits.memory=1Gi`,
		LastTimestamp:  nowT,
	}
	if err := InitTestResourceCache(fake.NewClientset(deploy, rs, evt)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectAdmissionProblems(GetResourceCache(), "prod")
	if !findProblem(problems, "ReplicaSet", "prod", "search-abc123", "QuotaExceeded") {
		t.Fatalf("expected ReplicaSet event problem, got %+v", problems)
	}
	for _, p := range problems {
		if p.Kind == "Deployment" && p.Name == "search" {
			t.Fatalf("Deployment condition duplicated ReplicaSet event: %+v", problems)
		}
	}
}

func TestDetectAdmissionProblems_UnrelatedReplicaSetDoesNotSuppressDeploymentCondition(t *testing.T) {
	defer ResetTestState()
	nowT := metav1.Now()
	message := `pods "search-x" is forbidden: exceeded quota: memory-limit-quota, requested: limits.memory=1Gi, used: limits.memory=1Gi, limited: limits.memory=1Gi`
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "prod"},
		Spec:       appsv1.DeploymentSpec{Replicas: ptr32(3)},
		Status: appsv1.DeploymentStatus{
			Replicas: 1,
			Conditions: []appsv1.DeploymentCondition{{
				Type:               appsv1.DeploymentReplicaFailure,
				Status:             corev1.ConditionTrue,
				Reason:             "FailedCreate",
				Message:            message,
				LastTransitionTime: nowT,
			}},
		},
	}
	unrelatedRS := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{Name: "app-backend", Namespace: "prod"},
		Spec:       appsv1.ReplicaSetSpec{Replicas: ptr32(1)},
		Status:     appsv1.ReplicaSetStatus{Replicas: 0},
	}
	evt := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "quota-event", Namespace: "prod"},
		InvolvedObject: corev1.ObjectReference{Kind: "ReplicaSet", Namespace: "prod", Name: "app-backend"},
		Reason:         "FailedCreate",
		Type:           corev1.EventTypeWarning,
		Message:        `Error creating: ` + message,
		LastTimestamp:  nowT,
	}
	if err := InitTestResourceCache(fake.NewClientset(deploy, unrelatedRS, evt)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectAdmissionProblems(GetResourceCache(), "prod")
	if !findProblem(problems, "ReplicaSet", "prod", "app-backend", "QuotaExceeded") {
		t.Fatalf("expected unrelated ReplicaSet event problem, got %+v", problems)
	}
	if !findProblem(problems, "Deployment", "prod", "app", "QuotaExceeded") {
		t.Fatalf("unrelated ReplicaSet must not suppress Deployment condition fallback, got %+v", problems)
	}
}

func TestDetectAdmissionProblems_ReplicaSetConditionFallbackDedupe(t *testing.T) {
	defer ResetTestState()
	nowT := metav1.Now()
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "search-abc123",
			Namespace: "prod",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "search",
				Controller: boolPtr(true),
			}},
		},
		Spec: appsv1.ReplicaSetSpec{Replicas: ptr32(3)},
		Status: appsv1.ReplicaSetStatus{
			Replicas: 1,
			Conditions: []appsv1.ReplicaSetCondition{
				{
					Type:               appsv1.ReplicaSetReplicaFailure,
					Status:             corev1.ConditionTrue,
					Reason:             "FailedCreate",
					Message:            `pods "search-x" is forbidden: exceeded quota: memory-limit-quota, requested: limits.memory=1Gi, used: limits.memory=1Gi, limited: limits.memory=1Gi`,
					LastTransitionTime: nowT,
				},
				{
					Type:               appsv1.ReplicaSetReplicaFailure,
					Status:             corev1.ConditionTrue,
					Reason:             "FailedCreate",
					Message:            `pods "search-y" is forbidden: exceeded quota: memory-limit-quota, requested: limits.memory=1Gi, used: limits.memory=1Gi, limited: limits.memory=1Gi`,
					LastTransitionTime: nowT,
				},
			},
		},
	}
	if err := InitTestResourceCache(fake.NewClientset(rs)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectAdmissionProblems(GetResourceCache(), "prod")
	rows := 0
	for _, p := range problems {
		if p.Kind == "ReplicaSet" && p.Name == "search-abc123" {
			rows++
		}
	}
	if rows != 1 {
		t.Fatalf("expected one ReplicaSet condition problem, got %d: %+v", rows, problems)
	}
}

func TestDetectAdmissionProblems_ConditionFallbackPrefersReplicaSet(t *testing.T) {
	defer ResetTestState()
	nowT := metav1.Now()
	message := `pods "search-x" is forbidden: exceeded quota: memory-limit-quota, requested: limits.memory=1Gi, used: limits.memory=1Gi, limited: limits.memory=1Gi`
	deploy := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "search", Namespace: "prod"},
		Spec:       appsv1.DeploymentSpec{Replicas: ptr32(3)},
		Status: appsv1.DeploymentStatus{
			Replicas: 1,
			Conditions: []appsv1.DeploymentCondition{{
				Type:               appsv1.DeploymentReplicaFailure,
				Status:             corev1.ConditionTrue,
				Reason:             "FailedCreate",
				Message:            message,
				LastTransitionTime: nowT,
			}},
		},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "search-abc123",
			Namespace: "prod",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "Deployment",
				Name:       "search",
				Controller: boolPtr(true),
			}},
		},
		Spec: appsv1.ReplicaSetSpec{Replicas: ptr32(3)},
		Status: appsv1.ReplicaSetStatus{
			Replicas: 1,
			Conditions: []appsv1.ReplicaSetCondition{{
				Type:               appsv1.ReplicaSetReplicaFailure,
				Status:             corev1.ConditionTrue,
				Reason:             "FailedCreate",
				Message:            message,
				LastTransitionTime: nowT,
			}},
		},
	}
	if err := InitTestResourceCache(fake.NewClientset(deploy, rs)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectAdmissionProblems(GetResourceCache(), "prod")
	if !findProblem(problems, "ReplicaSet", "prod", "search-abc123", "QuotaExceeded") {
		t.Fatalf("expected ReplicaSet condition problem, got %+v", problems)
	}
	for _, p := range problems {
		if p.Kind == "Deployment" && p.Name == "search" {
			t.Fatalf("Deployment condition duplicated ReplicaSet condition: %+v", problems)
		}
	}
}

// A SchedulingGated pod has PodScheduled=False but reason=SchedulingGated —
// the scheduler hasn't tried yet because the pod carries scheduling gates.
// That's an intentional not-yet-scheduled state, not a placement failure, so
// it must NOT surface as Unschedulable (matching the frontend's reason gate).
func TestDetectSchedulingProblems_SchedulingGatedIsNotUnschedulable(t *testing.T) {
	defer ResetTestState()
	gated := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "gated", Namespace: "prod"},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{{
				Type:    corev1.PodScheduled,
				Status:  corev1.ConditionFalse,
				Reason:  corev1.PodReasonSchedulingGated,
				Message: "Scheduling is blocked due to non-empty scheduling gates",
			}},
		},
	}
	if err := InitTestResourceCache(fake.NewClientset(gated)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	if health.IsPodUnschedulable(gated) {
		t.Errorf("SchedulingGated pod must not be reported unschedulable")
	}
	for _, p := range DetectSchedulingProblems(GetResourceCache(), "prod") {
		if p.Name == "gated" {
			t.Errorf("SchedulingGated pod must not surface a scheduling problem: %+v", p)
		}
	}
}

// Exercises the post-bind detector's latest-event-wins dedup: a pod stuck
// scheduled (Pending, PodScheduled!=False) with two kubelet events — an older
// NetworkNotReady and a newer FailedMount — yields one row carrying the LATEST
// blocker, not whichever the informer iterated first.
func TestDetectPostBindProblems_LatestEventWins(t *testing.T) {
	defer ResetTestState()
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: "prod", CreationTimestamp: metav1.NewTime(time.Now().Add(-8 * time.Minute))},
		Status:     corev1.PodStatus{Phase: corev1.PodPending}, // scheduled (no PodScheduled=False condition)
	}
	nowT := metav1.Now()
	oldT := metav1.NewTime(nowT.Add(-5 * time.Minute))
	ev := func(name, reason, msg string, last metav1.Time) *corev1.Event {
		return &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: name, Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "prod", Name: "web"},
			Reason:         reason,
			Type:           corev1.EventTypeWarning,
			Message:        msg,
			LastTimestamp:  last,
		}
	}
	if err := InitTestResourceCache(fake.NewClientset(
		pod,
		ev("e1", "FailedCreatePodSandBox", "failed to create pod sandbox: network is not ready", oldT),
		ev("e2", "FailedMount", "Unable to attach or mount volumes: timed out waiting for the condition", nowT),
	)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectPostBindProblems(GetResourceCache(), "prod")

	if !findProblem(problems, "Pod", "prod", "web", "VolumeMount") {
		t.Fatalf("expected the LATEST blocker (VolumeMount) to win, got %+v", problems)
	}
	rows := 0
	for _, p := range problems {
		if p.Name == "web" {
			rows++
			if p.Reason == "SandboxCreationFailed" {
				t.Errorf("stale (older) sandbox event must not win over the newer mount one: %+v", p)
			}
		}
	}
	if rows != 1 {
		t.Errorf("expected exactly 1 post-bind row for web (deduped by pod), got %d: %+v", rows, problems)
	}
}

func TestDetectPostBindProblems_EventlessCNIStartupStall(t *testing.T) {
	defer ResetTestState()
	old := time.Now().Add(-45 * time.Minute)
	stuck := postBindContainerCreatingPod("prod", "valkey", "worker-2", old)
	sameNode := postBindContainerCreatingPod("kube-system", "calico-token-refresh", "worker-2", old)
	stuck.OwnerReferences = []metav1.OwnerReference{correlationOwner("apps/v1", "StatefulSet", "valkey", "valkey-uid")}
	sameNode.OwnerReferences = []metav1.OwnerReference{correlationOwner("apps/v1", "DaemonSet", "calico", "calico-uid")}
	slowImagePull := postBindContainerCreatingPod("prod", "image-pull", "worker-2", old)
	slowImagePull.Status.PodIP = "10.1.2.3"
	fresh := postBindContainerCreatingPod("prod", "fresh", "worker-2", time.Now().Add(-5*time.Minute))
	unscheduled := postBindContainerCreatingPod("prod", "unscheduled", "worker-2", old)
	unscheduled.Status.Conditions = append(unscheduled.Status.Conditions, corev1.PodCondition{
		Type:   corev1.PodScheduled,
		Status: corev1.ConditionFalse,
		Reason: corev1.PodReasonUnschedulable,
	})
	initializing := postBindContainerCreatingPod("prod", "initializing", "worker-2", old)
	initializing.Status.ContainerStatuses[0].State.Waiting.Reason = "PodInitializing"

	if err := InitTestResourceCache(fake.NewClientset(stuck, sameNode, slowImagePull, fresh, unscheduled, initializing)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	scoped := DetectPostBindProblems(GetResourceCache(), "prod")
	if len(scoped) != 1 || scoped[0].NodeStartupCorroboration != nil {
		t.Fatalf("single-namespace detector should not count kube-system pods, got %+v", scoped)
	}
	problems := DetectPostBindProblemsForNamespaces(GetResourceCache(), []string{"prod", "kube-system"})

	var got *Detection
	for i := range problems {
		p := &problems[i]
		switch p.Name {
		case "valkey":
			got = p
		case "image-pull", "fresh", "unscheduled", "initializing":
			t.Fatalf("pod %s should not be reported as eventless CNI startup stall: %+v", p.Name, problems)
		}
	}
	if got == nil {
		t.Fatalf("expected PostBindStartupStall for valkey, got %+v", problems)
	}
	if got.Reason != "PostBindStartupStall" || got.Severity != "critical" {
		t.Fatalf("got reason/severity %s/%s, want PostBindStartupStall/critical: %+v", got.Reason, got.Severity, got)
	}
	if got.NodeStartupCorroboration == nil || got.NodeStartupCorroboration.OwnerCount != 2 {
		t.Fatalf("missing independent-owner evidence: %+v", got)
	}
	for _, want := range []string{"worker-2", "no matching recent kubelet event"} {
		if !strings.Contains(got.Message, want) {
			t.Errorf("message %q missing %q", got.Message, want)
		}
	}
}

func TestDetectPostBindProblems_ExpiredVolumeEventSuppressesFallback(t *testing.T) {
	defer ResetTestState()
	old := time.Now().Add(-45 * time.Minute)
	networkPod := postBindContainerCreatingPod("prod", "network", "worker-1", old)
	volumePod := postBindContainerCreatingPod("prod", "web", "worker-1", old)
	event := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "mount", Namespace: "prod"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "prod", Name: "web"},
		Reason:         "FailedMount",
		Type:           corev1.EventTypeWarning,
		Message:        "Unable to attach or mount volumes: timed out waiting for the condition",
		LastTimestamp:  metav1.NewTime(time.Now().Add(-30 * time.Minute)),
	}
	if err := InitTestResourceCache(fake.NewClientset(networkPod, volumePod, event)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectPostBindProblems(GetResourceCache(), "prod")

	for _, p := range problems {
		if p.Name == "web" {
			t.Fatalf("expired storage event must not be relabeled as an eventless CNI/runtime stall: %+v", problems)
		}
		if p.Name == "network" && p.NodeStartupCorroboration != nil {
			t.Fatalf("expired storage event must not inflate same-node CNI/runtime correlation: %+v", problems)
		}
	}
}

func TestDetectPostBindProblems_RecentSandboxEventSuppressesFallback(t *testing.T) {
	defer ResetTestState()
	pod := postBindContainerCreatingPod("prod", "web", "worker-1", time.Now().Add(-45*time.Minute))
	event := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: "sandbox", Namespace: "prod"},
		InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "prod", Name: "web"},
		Reason:         "FailedCreatePodSandBox",
		Type:           corev1.EventTypeWarning,
		Message:        "failed to create pod sandbox: network is not ready",
		LastTimestamp:  metav1.Now(),
	}
	if err := InitTestResourceCache(fake.NewClientset(pod, event)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectPostBindProblems(GetResourceCache(), "prod")

	if len(problems) != 1 {
		t.Fatalf("expected one event-backed post-bind row, got %+v", problems)
	}
	if problems[0].Reason != "SandboxCreationFailed" || problems[0].Severity != "critical" {
		t.Fatalf("got reason/severity %s/%s, want SandboxCreationFailed/critical: %+v", problems[0].Reason, problems[0].Severity, problems[0])
	}
}

func postBindContainerCreatingPod(namespace, name, node string, created time.Time) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace, CreationTimestamp: metav1.NewTime(created)},
		Spec:       corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "main", Image: "example/app:latest"}}},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{{
				Type:   podReadyToStartContainers,
				Status: corev1.ConditionFalse,
			}},
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:  "main",
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}},
			}},
		},
	}
}

// Exercises the cross-check for Job + DaemonSet, whose created-count signals
// differ from the replica kinds: a Job that created no pod and a partially
// scheduled DaemonSet are still blocked; a terminally-failed Job (Failed>0) and
// a fully-scheduled DaemonSet are not, so stale quota events must not surface.
func TestDetectAdmissionProblems_JobAndDaemonSetCrossCheck(t *testing.T) {
	defer ResetTestState()
	evt := func(name, kind, objName string) *corev1.Event {
		return &corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: name, Namespace: "prod"},
			InvolvedObject: corev1.ObjectReference{Kind: kind, Namespace: "prod", Name: objName},
			Reason:         "FailedCreate",
			Type:           corev1.EventTypeWarning,
			Message:        `Error creating: pods "x" is forbidden: exceeded quota: q, used: pods=1, limited: pods=1`,
			LastTimestamp:  metav1.Now(),
		}
	}
	jobBlocked := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "job-blocked", Namespace: "prod"}} // all counters 0 → created nothing → blocked
	jobFailed := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "job-failed", Namespace: "prod"}, Status: batchv1.JobStatus{Failed: 3}}
	dsBlocked := &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "ds-blocked", Namespace: "prod"}, Status: appsv1.DaemonSetStatus{CurrentNumberScheduled: 1, DesiredNumberScheduled: 3}}
	dsOk := &appsv1.DaemonSet{ObjectMeta: metav1.ObjectMeta{Name: "ds-ok", Namespace: "prod"}, Status: appsv1.DaemonSetStatus{CurrentNumberScheduled: 3, DesiredNumberScheduled: 3}}

	if err := InitTestResourceCache(fake.NewClientset(
		jobBlocked, jobFailed, dsBlocked, dsOk,
		evt("je1", "Job", "job-blocked"), evt("je2", "Job", "job-failed"),
		evt("de1", "DaemonSet", "ds-blocked"), evt("de2", "DaemonSet", "ds-ok"),
	)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectAdmissionProblems(GetResourceCache(), "prod")

	if !findProblem(problems, "Job", "prod", "job-blocked", "QuotaExceeded") {
		t.Errorf("Job that created no pod should surface QuotaExceeded, got %+v", problems)
	}
	if !findProblem(problems, "DaemonSet", "prod", "ds-blocked", "QuotaExceeded") {
		t.Errorf("partially-scheduled DaemonSet should surface QuotaExceeded, got %+v", problems)
	}
	for _, p := range problems {
		if p.Name == "job-failed" {
			t.Errorf("terminally-failed Job (Failed>0) created a pod, so it's not admission-blocked and must be skipped: %+v", p)
		}
		if p.Name == "ds-ok" {
			t.Errorf("fully-scheduled DaemonSet must be skipped: %+v", p)
		}
	}
}

func TestDetectAdmissionProblems_WebhookCallFailures(t *testing.T) {
	defer ResetTestState()
	now := metav1.Now()
	message := `Error creating: Internal error occurred: failed calling webhook "external.example.com": failed to call webhook: Post "https://external.example.com/validate": context deadline exceeded`
	metadata := func(name string) metav1.ObjectMeta { return metav1.ObjectMeta{Name: name, Namespace: "test"} }
	objects := []runtime.Object{
		&appsv1.ReplicaSet{ObjectMeta: metadata("rs"), Spec: appsv1.ReplicaSetSpec{Replicas: ptr32(1)}},
		&appsv1.StatefulSet{ObjectMeta: metadata("sts"), Spec: appsv1.StatefulSetSpec{Replicas: ptr32(1)}},
		&appsv1.DaemonSet{ObjectMeta: metadata("ds"), Status: appsv1.DaemonSetStatus{DesiredNumberScheduled: 1}},
		&batchv1.Job{ObjectMeta: metadata("job")},
		&appsv1.Deployment{ObjectMeta: metadata("deployment"), Spec: appsv1.DeploymentSpec{Replicas: ptr32(1)}, Status: appsv1.DeploymentStatus{Conditions: []appsv1.DeploymentCondition{{Type: appsv1.DeploymentReplicaFailure, Status: corev1.ConditionTrue, Reason: "FailedCreate", Message: message, LastTransitionTime: now}}}},
		&appsv1.ReplicaSet{ObjectMeta: metadata("recovered"), Spec: appsv1.ReplicaSetSpec{Replicas: ptr32(1)}, Status: appsv1.ReplicaSetStatus{Replicas: 1}},
		&appsv1.ReplicaSet{ObjectMeta: metadata("stale"), Spec: appsv1.ReplicaSetSpec{Replicas: ptr32(1)}},
	}
	for _, subject := range []struct{ kind, name string }{{"ReplicaSet", "rs"}, {"StatefulSet", "sts"}, {"DaemonSet", "ds"}, {"Job", "job"}, {"ReplicaSet", "recovered"}, {"ReplicaSet", "stale"}} {
		last := now
		if subject.name == "stale" {
			last = metav1.NewTime(now.Add(-time.Hour))
		}
		objects = append(objects, &corev1.Event{ObjectMeta: metadata(subject.name + "-event"), InvolvedObject: corev1.ObjectReference{APIVersion: "apps/v1", Kind: subject.kind, Namespace: "test", Name: subject.name}, Reason: "FailedCreate", Type: corev1.EventTypeWarning, Message: message, LastTimestamp: last})
		if subject.kind == "StatefulSet" {
			objects[len(objects)-1].(*corev1.Event).Message = strings.Replace(message, "Error creating:", "Create Pod sts-0 in StatefulSet sts failed error:", 1)
		}
		if subject.kind == "Job" {
			objects[len(objects)-1].(*corev1.Event).InvolvedObject.APIVersion = "batch/v1"
		}
	}
	if err := InitTestResourceCache(fake.NewClientset(objects...)); err != nil {
		t.Fatal(err)
	}
	problems := DetectAdmissionProblems(GetResourceCache(), "test")
	for _, subject := range []struct{ kind, name string }{{"ReplicaSet", "rs"}, {"StatefulSet", "sts"}, {"DaemonSet", "ds"}, {"Job", "job"}, {"Deployment", "deployment"}} {
		if !findProblem(problems, subject.kind, "test", subject.name, "WebhookUnavailable") {
			t.Errorf("missing %s call-failure issue: %+v", subject.kind, problems)
		}
	}
	for _, problem := range problems {
		if problem.Name == "recovered" || problem.Name == "stale" {
			t.Errorf("inactive call failure surfaced: %+v", problem)
		}
		if !strings.Contains(problem.Message, `failed calling webhook "external.example.com"`) {
			t.Errorf("raw error lost: %+v", problem)
		}
	}
}

// The duplicate_pvc rollout deadlock: a single-replica Deployment with a zonal
// ReadWriteOnce volume rolls out under RollingUpdate. The old ReplicaSet's pod
// holds the volume and the only node in its zone, so the new pod can't be placed.
func TestDetectSchedulingProblems_PersistentVolumeRolloutDeadlock(t *testing.T) {
	const zoneKey = "topology.kubernetes.io/zone"
	verdict := "0/3 nodes are available: 1 node(s) didn't satisfy existing pods anti-affinity rules, 2 node(s) didn't match PersistentVolume's node affinity. " +
		"preemption: 0/3 nodes are available: 1 No preemption victims found for incoming pod, 2 Preemption is not helpful for scheduling."
	node := func(name, zone string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{zoneKey: zone}}}
	}
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "pvc-1234"},
		Spec: corev1.PersistentVolumeSpec{NodeAffinity: &corev1.VolumeNodeAffinity{Required: &corev1.NodeSelector{
			NodeSelectorTerms: []corev1.NodeSelectorTerm{{MatchExpressions: []corev1.NodeSelectorRequirement{{
				Key: zoneKey, Operator: corev1.NodeSelectorOpIn, Values: []string{"us-east-1a"},
			}}}},
		}}},
	}
	pvc := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "data", Namespace: "prod"},
		Spec:       corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, VolumeName: "pvc-1234"},
		Status:     corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound, AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}},
	}
	controller := true
	deployment := func(strategy appsv1.DeploymentStrategyType) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "prod", UID: "dep-uid"},
			Spec:       appsv1.DeploymentSpec{Replicas: ptr32(1), Strategy: appsv1.DeploymentStrategy{Type: strategy}},
		}
	}
	rs := func(name, revision string) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: "prod",
			Labels:      map[string]string{appsv1.DefaultDeploymentUniqueLabelKey: name},
			Annotations: map[string]string{"deployment.kubernetes.io/revision": revision},
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1", Kind: "Deployment", Name: "db", UID: "dep-uid", Controller: &controller,
			}},
		}}
	}
	pod := func(name, rsName string) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "prod", UID: types.UID(name),
				Labels: map[string]string{appsv1.DefaultDeploymentUniqueLabelKey: rsName, "app": "db"},
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: "apps/v1", Kind: "ReplicaSet", Name: rsName, Controller: &controller,
				}}},
			Spec: corev1.PodSpec{
				Affinity: antiAffinityTo("db"),
				Volumes: []corev1.Volume{{
					Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data"}},
				}},
			},
		}
	}
	oldPod := pod("db-old-x1", "db-old")
	oldPod.Spec.Affinity = nil // the new pod's own term is enough
	oldPod.Spec.NodeName = "node-a"
	oldPod.Status.Phase = corev1.PodRunning
	newPod := pod("db-new-y2", "db-new")
	newPod.Status = corev1.PodStatus{Phase: corev1.PodPending, Conditions: []corev1.PodCondition{{
		Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable", Message: verdict,
	}}}

	run := func(t *testing.T, strategy appsv1.DeploymentStrategyType, newRevision string, mutate ...func(*corev1.Pod)) Detection {
		t.Helper()
		defer ResetTestState()
		pending := newPod.DeepCopy()
		for _, m := range mutate {
			m(pending)
		}
		if err := InitTestResourceCache(fake.NewClientset(
			node("node-a", "us-east-1a"), node("node-b", "us-east-1b"), node("node-c", "us-east-1c"),
			pv, pvc, deployment(strategy), rs("db-old", "1"), rs("db-new", newRevision), oldPod, pending,
		)); err != nil {
			t.Fatalf("InitTestResourceCache: %v", err)
		}
		for _, p := range DetectSchedulingProblems(GetResourceCache(), "prod") {
			if p.Name == "db-new-y2" {
				return p
			}
		}
		t.Fatal("no Unschedulable row for the new pod")
		return Detection{}
	}

	t.Run("RollingUpdate names the deadlock", func(t *testing.T) {
		p := run(t, appsv1.RollingUpdateDeploymentStrategyType, "2")
		for _, want := range []string{
			`Rollout deadlock: pod db-old-x1 from the previous ReplicaSet db-old still holds ReadWriteOnce PVC "data"`,
			"; its PersistentVolume pvc-1234 only attaches on nodes with topology.kubernetes.io/zone=us-east-1a; ",
			"2 node(s) volume node-affinity conflict, 1 node(s) pod anti-affinity conflict (0/3 nodes available)",
		} {
			if !strings.Contains(p.Message, want) {
				t.Errorf("message %q missing %q", p.Message, want)
			}
		}
		for _, want := range []string{"strategy: Recreate", "scale ReplicaSet db-old to 0", "Deleting the old pod doesn't help"} {
			if !strings.Contains(p.Action, want) {
				t.Errorf("action %q missing %q", p.Action, want)
			}
		}
		if strings.Contains(p.Message, "selector") || strings.Contains(p.Action, "nodeSelector") {
			t.Errorf("volume pin read as a node selector mismatch: %+v", p)
		}
		const withoutVolume = `Rollout deadlock: pod db-old-x1 from the previous ReplicaSet db-old still holds ReadWriteOnce PVC "data"; ` +
			"2 node(s) volume node-affinity conflict, 1 node(s) pod anti-affinity conflict (0/3 nodes available)"
		if got := told(p, "nodes"); got == nil || got.Message != withoutVolume || got.Action != p.Action {
			t.Errorf("without PersistentVolumes: %+v, want the deadlock without where the volume attaches", got)
		}
	})

	// Recreate never runs old and new pods together, so the same verdict is a
	// plain volume-placement problem: name the PV, no deadlock claim.
	t.Run("Recreate names only the volume", func(t *testing.T) {
		p := run(t, appsv1.RecreateDeploymentStrategyType, "2")
		if strings.Contains(p.Message, "deadlock") || strings.Contains(p.Action, "Recreate") {
			t.Errorf("deadlock claimed without RollingUpdate: %+v", p)
		}
		if !strings.HasPrefix(p.Message, `PVC "data": PersistentVolume pvc-1234 only attaches on nodes with topology.kubernetes.io/zone=us-east-1a`) {
			t.Errorf("message %q should lead with the PV's zone", p.Message)
		}
		if !strings.Contains(p.Action, "PV's nodeAffinity") {
			t.Errorf("action %q should point at the PV's nodeAffinity", p.Action)
		}
	})

	// The pending pod is from the OLDER revision (its ReplicaSet re-created it
	// mid-rollout) and the running holder is the current one: don't tell the
	// user to scale the current ReplicaSet down.
	// The new pod's anti-affinity targets another app on the volume's node:
	// removing the old db pod wouldn't clear it.
	t.Run("anti-affinity against an unrelated pod", func(t *testing.T) {
		p := run(t, appsv1.RollingUpdateDeploymentStrategyType, "2", func(p *corev1.Pod) { p.Spec.Affinity = antiAffinityTo("cache") })
		if strings.Contains(p.Message, "deadlock") || strings.Contains(p.Action, "Recreate") {
			t.Errorf("deadlock claimed for an anti-affinity the old pod doesn't cause: %+v", p)
		}
	})

	t.Run("pending pod from an older revision", func(t *testing.T) {
		p := run(t, appsv1.RollingUpdateDeploymentStrategyType, "0")
		if strings.Contains(p.Message, "deadlock") {
			t.Errorf("deadlock claimed for a pod outside the current ReplicaSet: %+v", p)
		}
	})
}

// The pod's own new selector excludes the volume's zone: removing the old pod
// wouldn't help, so the verdict isn't a rollout deadlock.
func TestHolderCanBlock(t *testing.T) {
	_, own := parseSchedulerMessage("0/3 nodes are available: 1 node(s) didn't match Pod's node affinity/selector, 2 node(s) didn't match PersistentVolume's node affinity.")
	_, held := parseSchedulerMessage("0/3 nodes are available: 1 node(s) didn't satisfy existing pods anti-affinity rules, 2 node(s) didn't match PersistentVolume's node affinity.")
	_, onlyVolume := parseSchedulerMessage("0/3 nodes are available: 3 node(s) didn't match PersistentVolume's node affinity.")
	_, memory := parseSchedulerMessage("0/3 nodes are available: 1 Insufficient memory, 2 node(s) didn't match PersistentVolume's node affinity.")
	if holderCanBlock(own) || !holderCanBlock(held) || holderCanBlock(onlyVolume) || holderCanBlock(memory) {
		t.Errorf("holderCanBlock own=%v held=%v onlyVolume=%v memory=%v, want false true false false",
			holderCanBlock(own), holderCanBlock(held), holderCanBlock(onlyVolume), holderCanBlock(memory))
	}
}

func antiAffinityTo(app string) *corev1.Affinity {
	return &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{
		RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{
			LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": app}},
			TopologyKey:   "kubernetes.io/hostname",
		}},
	}}
}

// A pod deliberately held by a scheduling gate must not age into a generic
// high-severity "Pending" problem, while an ungated aged Pending pod
// still does, and a gated pod that is ALSO stuck terminating still surfaces its
// terminating row (the guarantee is "a gate alone raises no Pending warning",
// not "gated pods emit no row").
func TestDetectProblems_SchedulingGatedPendingAging(t *testing.T) {
	defer ResetTestState()
	oldCreate := metav1.NewTime(time.Now().Add(-30 * time.Minute))
	oldDelete := metav1.NewTime(time.Now().Add(-30 * time.Minute))

	gated := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "gated", Namespace: "prod", CreationTimestamp: oldCreate},
		Spec:       corev1.PodSpec{SchedulingGates: []corev1.PodSchedulingGate{{Name: "kueue.x-k8s.io/admission"}}},
		Status:     corev1.PodStatus{Phase: corev1.PodPending},
	}
	ungated := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "ungated", Namespace: "prod", CreationTimestamp: oldCreate},
		Status:     corev1.PodStatus{Phase: corev1.PodPending},
	}
	gatedTerminating := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name: "gated-term", Namespace: "prod",
			CreationTimestamp: oldCreate,
			DeletionTimestamp: &oldDelete,
			Finalizers:        []string{"example.com/cleanup"},
		},
		Spec:   corev1.PodSpec{SchedulingGates: []corev1.PodSchedulingGate{{Name: "kueue.x-k8s.io/admission"}}},
		Status: corev1.PodStatus{Phase: corev1.PodPending},
	}

	if err := InitTestResourceCache(fake.NewClientset(gated, ungated, gatedTerminating)); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	problems := DetectProblems(GetResourceCache(), "prod")

	hasRowFor := func(name string) bool {
		for _, p := range problems {
			if p.Kind == "Pod" && p.Name == name {
				return true
			}
		}
		return false
	}

	if hasRowFor("gated") {
		t.Errorf("a scheduling-gated Pending pod must not raise a Pending-aging row: %+v", problems)
	}
	if !findProblem(problems, "Pod", "prod", "ungated", "Pending") {
		t.Errorf("an ungated Pending pod past the threshold must still raise a Pending row: %+v", problems)
	}
	if !hasRowFor("gated-term") {
		t.Errorf("a gated pod stuck terminating must still raise its terminating row: %+v", problems)
	}
}
