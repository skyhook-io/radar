package k8s

import (
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/pkg/k8score"
)

func topTestOwner(apiVersion, kind, name string) metav1.OwnerReference {
	controller := true
	return metav1.OwnerReference{APIVersion: apiVersion, Kind: kind, Name: name, UID: types.UID(name), Controller: &controller}
}

func topTestPod(name string, owner metav1.OwnerReference, phase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "shop", OwnerReferences: []metav1.OwnerReference{owner}},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m")},
			Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("128Mi")},
		}}}},
		Status: corev1.PodStatus{Phase: phase, ContainerStatuses: []corev1.ContainerStatus{{Name: "app", Ready: true, RestartCount: 2}}},
	}
}

func TestTopWorkloadsSampleCoverage(t *testing.T) {
	t.Cleanup(ResetTestState)
	api := topTestOwner("apps/v1", "StatefulSet", "api")
	daemon := topTestOwner("apps/v1", "DaemonSet", "agent")
	batch := topTestOwner("batch/v1", "Job", "run")
	hidden := topTestPod("api-0", api, corev1.PodRunning)
	hidden.Namespace = "other"
	standalone := topTestPod("debug", api, corev1.PodRunning)
	standalone.OwnerReferences[0].Controller = nil
	ready := topTestPod("api-0", api, corev1.PodRunning)
	ready.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	gated := topTestPod("agent", daemon, corev1.PodRunning)
	gated.Spec.ReadinessGates = []corev1.PodReadinessGate{{ConditionType: "example.com/registered"}}
	gated.Status.Conditions = []corev1.PodCondition{
		{Type: corev1.ContainersReady, Status: corev1.ConditionTrue},
		{Type: corev1.PodReady, Status: corev1.ConditionFalse},
	}
	terminating := topTestPod("api-2", api, corev1.PodRunning)
	now := metav1.Now()
	terminating.DeletionTimestamp = &now
	if err := InitTestResourceCache(fake.NewClientset(
		ready, topTestPod("api-1", api, corev1.PodPending), terminating,
		topTestPod("api-old", api, corev1.PodFailed), gated,
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "run", UID: batch.UID}},
		topTestPod("run-0", batch, corev1.PodPending), topTestPod("run-1", batch, corev1.PodPending),
		topTestPod("past", topTestOwner("batch/v1", "Job", "past"), corev1.PodSucceeded),
		hidden, standalone,
	)); err != nil {
		t.Fatal(err)
	}
	resp := TopMetricsResponse{Namespace: "shop"}
	buildTopWorkloadItems(map[string]TopPodMetrics{
		"shop/api-0":   {CPU: 50e6, Memory: 1 << 20},
		"shop/api-old": {CPU: 1e9},
		"shop/agent":   {CPU: 60e6},
		"shop/debug":   {CPU: 2e9},
		"other/api-0":  {CPU: 3e9},
	}, GetResourceCache(), &resp)
	sortAndLimitTopMetrics(&resp, TopMetricsSortCPU, 20)
	if len(resp.Workloads) != 2 || resp.SkippedNoMetrics != 1 || resp.WorkloadCoverage == "" {
		t.Fatalf("ranking = %+v", resp)
	}
	if w := resp.Workloads[0]; w.Name != "agent" || w.VisiblePods != 0 || w.Pods != 1 || w.ReadyPods != 0 {
		t.Fatalf("complete row = %+v", w)
	}
	if w := resp.Workloads[1]; w.Name != "api" || w.Pods != 1 || w.VisiblePods != 3 || w.ReadyPods != 1 || w.CPUMilli != 50 || w.MemoryMi != 1 || w.CPURequestMilli != 100 || w.MemoryLimitMi != 128 || w.Restarts != 2 {
		t.Fatalf("partial row = %+v", w)
	}
	sortAndLimitTopMetrics(&resp, TopMetricsSortCPU, 1)
	if len(resp.Workloads) != 1 || resp.WorkloadCoverage == "" {
		t.Fatalf("partial workload below limit lost warning: %+v", resp)
	}
}

func TestTopWorkloadsControllerIdentity(t *testing.T) {
	t.Cleanup(ResetTestState)
	rs := topTestOwner("apps/v1", "ReplicaSet", "web-abc")
	job := topTestOwner("batch/v1", "Job", "run")
	if err := InitTestResourceCache(fake.NewClientset(
		&appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: rs.Name, UID: rs.UID, OwnerReferences: []metav1.OwnerReference{topTestOwner("argoproj.io/v1alpha1", "Rollout", "web")}}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: job.Name, UID: job.UID, OwnerReferences: []metav1.OwnerReference{topTestOwner("batch/v1", "CronJob", "nightly")}}},
		&batchv1.Job{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "manual", UID: "manual"}},
		topTestPod("web", rs, corev1.PodRunning),
		topTestPod("run", job, corev1.PodRunning),
		topTestPod("other", topTestOwner("batch.volcano.sh/v1alpha1", "Job", "run"), corev1.PodRunning),
		topTestPod("manual", topTestOwner("batch/v1", "Job", "manual"), corev1.PodRunning),
		topTestPod("same", topTestOwner("batch.volcano.sh/v1alpha1", "Job", "manual"), corev1.PodRunning),
	)); err != nil {
		t.Fatal(err)
	}
	cache := GetResourceCache()
	resp := TopMetricsResponse{}
	buildTopWorkloadItems(map[string]TopPodMetrics{"shop/web": {CPU: 50}, "shop/run": {CPU: 40}, "shop/other": {CPU: 30}, "shop/manual": {}, "shop/same": {}}, cache, &resp)
	sortAndLimitTopMetrics(&resp, TopMetricsSortCPU, 5)
	want := []string{"argoproj.io/Rollout/web", "/CronJob/nightly", "batch.volcano.sh/Job/run", "/Job/manual", "batch.volcano.sh/Job/manual"}
	if len(resp.Workloads) != len(want) || resp.WorkloadCoverage != "" || !hasTopMetrics(resp) {
		t.Fatalf("ranking = %+v", resp)
	}
	for i, w := range resp.Workloads {
		if got := w.Group + "/" + w.Kind + "/" + w.Name; got != want[i] {
			t.Errorf("row %d = %s, want %s", i, got, want[i])
		}
	}
	rs.UID = "previous"
	if owner, resolved := metricsWorkloadOwner(cache, topTestPod("old", rs, corev1.PodRunning)); resolved || owner.Kind != "ReplicaSet" || owner.Name != "web-abc" {
		t.Fatalf("recreated intermediary = %+v", owner)
	}
}

func TestTopWorkloadsInventoryAndMetricsGaps(t *testing.T) {
	t.Cleanup(ResetTestState)
	if err := InitScopedTestResourceCache(fake.NewClientset(topTestPod("new", topTestOwner("apps/v1", "ReplicaSet", "new-abc"), corev1.PodPending)), map[string]k8score.ResourceScope{k8score.Pods: {Enabled: true, Namespace: "shop"}}); err != nil {
		t.Fatal(err)
	}
	cache := GetResourceCache()
	split := TopMetricsResponse{Namespace: "shop"}
	buildTopWorkloadItems(map[string]TopPodMetrics{"shop/new": {}}, cache, &split)
	if len(split.Workloads) != 1 || split.Workloads[0].Kind != "ReplicaSet" || split.WorkloadCoverage == "" {
		t.Fatalf("missing intermediary = %+v", split)
	}
	for _, ns := range []string{"shop", "other"} {
		resp := TopMetricsResponse{Namespace: ns}
		buildTopWorkloadItems(nil, cache, &resp)
		if hasTopMetrics(resp) {
			t.Fatalf("%s: ranked an unsampled workload", ns)
		}
		if ns == "shop" && (resp.SkippedNoMetrics != 1 || resp.Reason != "") || ns == "other" && (resp.SkippedNoMetrics != 0 || resp.Reason == "") {
			t.Fatalf("%s: %+v", ns, resp)
		}
	}
}
