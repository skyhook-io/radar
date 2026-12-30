package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

func TestResourceIssuesRecoveryRequiresCurrentNamedResource(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "shop", Namespace: "test", UID: "original", ResourceVersion: "4", CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour).UTC().Truncate(time.Second))}, Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}}}
	useTestResourceCache(t, fake.NewClientset(append(testNamespaces("test"), pod)...))
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	dyn := dynamicfake.NewSimpleDynamicClient(scheme, pod.DeepCopy())
	if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{Version: "v1", Kind: "Pod", Name: "pods", Namespaced: true, Verbs: []string{"get", "watch", "list"}}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	gvr := corev1.SchemeGroupVersion.WithResource("pods")
	if _, err := k8s.GetDynamicResourceCache().ListBlocking(gvr, "test", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	rt := chi.NewRouter()
	rt.Get("/api/issues/resource/{kind}/{namespace}/{name}", newAuthServer(auth.Config{Mode: "none"}).handleResourceIssues)
	read := func(query string) *issuesapi.RecoveryEvidence {
		t.Helper()
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/issues/resource/Pod/test/shop?coverage=1"+query, nil))
		var resp ResourceIssuesResponse
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &resp) != nil {
			t.Fatalf("got %d %s", rec.Code, rec.Body.String())
		}
		return resp.Recovery
	}
	if read("") != nil || read("&recoveryFor=unknown") != nil {
		t.Fatal("unexpected unsolicited recovery")
	}
	if got := read("&recoveryFor=image_pull_failed"); got == nil || !got.CreatedAt.Equal(pod.CreationTimestamp.Time) || got.Summary != "The pod is running and Ready." {
		t.Fatalf("fresh read: %+v", got)
	}
	live, err := dyn.Resource(gvr).Namespace("test").Get(t.Context(), "shop", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	live.SetResourceVersion("5")
	if _, err = dyn.Resource(gvr).Namespace("test").Update(t.Context(), live, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if read("&recoveryFor=image_pull_failed") != nil {
		t.Fatal("cache is stale")
	}
	live.SetResourceVersion("4")
	live.SetUID("replacement")
	if _, err = dyn.Resource(gvr).Namespace("test").Update(t.Context(), live, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if read("&recoveryFor=image_pull_failed") != nil {
		t.Fatal("target was replaced")
	}
}

func TestPodRecoveryMatchesOriginalSymptom(t *testing.T) {
	now := time.Now()
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{UID: "pod", ResourceVersion: "1"}, Spec: corev1.PodSpec{NodeName: "worker", Containers: []corev1.Container{{Name: "app"}}}, Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionTrue}}, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(now.Add(-time.Minute))}}}}}}
	observed := func(c issuesapi.Category) bool { return observedPods([]*corev1.Pod{p}, c, now) != "" }
	if !observed(issuesapi.CategoryUnschedulable) || observed(issuesapi.CategoryReadinessFailed) {
		t.Fatal("scheduled but not ready")
	}
	p.Status.Conditions = append(p.Status.Conditions, corev1.PodCondition{Type: corev1.PodReady, Status: corev1.ConditionTrue})
	if !observed(issuesapi.CategoryImagePullFailed) || observed(issuesapi.CategoryCrashLoop) {
		t.Fatal("ready before stability window")
	}
	p.Status.ContainerStatuses[0].State.Running.StartedAt = metav1.NewTime(now.Add(-6 * time.Minute))
	if !observed(issuesapi.CategoryCrashLoop) || !observed(issuesapi.CategoryOOMKilled) {
		t.Fatal("stable after window")
	}
	list := &corev1.PodList{Items: []corev1.Pod{*p.DeepCopy()}}
	if !sameObservedPods([]*corev1.Pod{p}, list) {
		t.Fatal("same pod versions")
	}
	list.Items[0].ResourceVersion = "2"
	if sameObservedPods([]*corev1.Pod{p}, list) {
		t.Fatal("new pod observation")
	}
	p.DeletionTimestamp = &metav1.Time{Time: now}
	if observed(issuesapi.CategoryUnschedulable) {
		t.Fatal("deleting pod")
	}
}

func TestRecoveryCurrentRolloutAndResourceConditions(t *testing.T) {
	n := int32(2)
	dep := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Generation: 2}, Spec: appsv1.DeploymentSpec{Replicas: &n}, Status: appsv1.DeploymentStatus{ObservedGeneration: 2, Replicas: 2, UpdatedReplicas: 2, ReadyReplicas: 2, AvailableReplicas: 2}}
	current := func() bool { return allReplicasCurrent(dep, health.WorkloadRollout(dep)) }
	if !current() {
		t.Fatal("current rollout")
	}
	dep.Status.ObservedGeneration = 1
	if current() {
		t.Fatal("stale controller")
	}
	dep.Status.ObservedGeneration = 2
	dep.Status.Replicas = 3
	if current() {
		t.Fatal("old replica")
	}
	n = 0
	dep.Status.Replicas = 0
	dep.Status.UpdatedReplicas = 0
	if current() {
		t.Fatal("scaled to zero")
	}
	for _, tc := range []struct {
		obj      any
		category issuesapi.Category
		healthy  bool
	}{
		{&corev1.PersistentVolumeClaim{Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}}, issuesapi.CategoryPVCPending, false},
		{&corev1.PersistentVolumeClaim{Spec: corev1.PersistentVolumeClaimSpec{VolumeName: "pv1"}, Status: corev1.PersistentVolumeClaimStatus{Phase: corev1.ClaimBound}}, issuesapi.CategoryPVCPending, true},
		{&corev1.Node{Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}, issuesapi.CategoryNodeNotReady, false},
		{&corev1.Service{Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer}, Status: corev1.ServiceStatus{LoadBalancer: corev1.LoadBalancerStatus{Ingress: []corev1.LoadBalancerIngress{{Hostname: "lb.test"}}}}}, issuesapi.CategoryLoadBalancerPending, true},
		{&corev1.Service{}, issuesapi.CategoryLoadBalancerPending, false},
	} {
		if (observedResource(tc.obj, tc.category) != "") != tc.healthy {
			t.Errorf("wrong observation for %T, %s", tc.obj, tc.category)
		}
	}
}
