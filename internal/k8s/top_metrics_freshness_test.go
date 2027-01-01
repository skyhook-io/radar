package k8s

import (
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/pkg/k8score"
)

func TestTopUsageFreshness(t *testing.T) {
	now := time.Now()
	var timing k8score.MetricsTiming
	timing.Include(k8score.MetricsTiming{OldestPoll: now, OldestSample: now.Add(-time.Hour)})
	timing.Include(k8score.MetricsTiming{OldestPoll: now.Add(-time.Minute), UnknownSampleTime: true})
	timing.Include(k8score.MetricsTiming{OldestPoll: now, OldestSample: now})
	got := SummarizeUsageTiming(k8score.MetricsPollPartial, timing, now)
	if got.Warning == "" || !got.UnknownSampleTime || *got.OldestPollAgeSeconds != 60 || *got.OldestSampleAgeSeconds != 3600 {
		t.Fatalf("partial: %+v", got)
	}
	got = SummarizeUsageTiming(k8score.MetricsPollFailed, k8score.MetricsTiming{}, now)
	if got.Warning == "" || got.OldestPollAgeSeconds != nil || got.OldestSampleAgeSeconds != nil {
		t.Fatalf("failed: %+v", got)
	}
	got = SummarizeUsageTiming(k8score.MetricsPollSucceeded, k8score.MetricsTiming{OldestSample: now, OldestPoll: now}, now)
	if got.Warning != "" || got.UnknownSampleTime || *got.OldestPollAgeSeconds != 0 || *got.OldestSampleAgeSeconds != 0 {
		t.Fatalf("fresh: %+v", got)
	}
	for _, sample := range []time.Time{now, now.Add(-2 * time.Hour)} {
		got = SummarizeUsageTiming(k8score.MetricsPollSucceeded, k8score.MetricsTiming{OldestSample: sample, OldestPoll: now}, now.Add(-time.Hour))
		if !got.UnknownSampleTime || got.OldestPollAgeSeconds != nil || got.OldestSampleAgeSeconds != nil {
			t.Fatalf("clock rollback: %+v", got)
		}
	}
}

func TestTopUsageAgesFollowReturnedRows(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
			k8score.PodMetricsGVR: "PodMetricsList", k8score.NodeMetricsGVR: "NodeMetricsList",
		})
		pod := func(ns, name, cpu string, age time.Duration) unstructured.Unstructured {
			item := unstructured.Unstructured{Object: map[string]any{
				"timestamp":  time.Now().Add(-age).Format(time.RFC3339),
				"containers": []any{map[string]any{"name": "main", "usage": map[string]any{"cpu": cpu, "memory": "1Mi"}}},
			}}
			item.SetName(name)
			item.SetNamespace(ns)
			return item
		}
		client.PrependReactor("list", "pods", func(ktesting.Action) (bool, runtime.Object, error) {
			return true, &unstructured.UnstructuredList{Items: []unstructured.Unstructured{
				pod("app", "active", "100m", time.Second), pod("app", "idle", "0", time.Minute), pod("other", "hot", "1", time.Hour),
			}}, nil
		})
		store := k8score.NewMetricsHistoryStore(client)
		conn := &Connection{}
		conn.metricsHistory.Store(store)
		store.Start()
		defer store.Stop()
		synctest.Wait()
		for limit, want := range map[int]int64{1: 1, 2: 60} {
			got := BuildTopMetrics(conn, TopMetricsOptions{Namespace: "app", Limit: limit})
			f := got.UsageFreshness
			if len(got.Items) != limit || f == nil || f.AgesCover != "returned rows only" || f.OldestSampleAgeSeconds == nil || *f.OldestSampleAgeSeconds != want || f.LastPoll != k8score.MetricsPollSucceeded {
				t.Fatalf("limit %d: %+v, %+v", limit, got, f)
			}
		}
	})
}

func TestTopWorkloadMixedUsageTimes(t *testing.T) {
	t.Cleanup(ResetTestState)
	owner := topTestOwner("apps/v1", "StatefulSet", "api")
	if err := InitTestResourceCache(fake.NewClientset(topTestPod("api-0", owner, corev1.PodRunning), topTestPod("api-1", owner, corev1.PodRunning))); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	old := TopPodMetrics{CPU: 10e6, Timing: k8score.MetricsTiming{OldestPoll: now, OldestSample: now.Add(-time.Hour)}}
	recent := TopPodMetrics{CPU: 20e6, Timing: k8score.MetricsTiming{OldestPoll: now.Add(-time.Minute), OldestSample: now.Add(-time.Minute)}}
	for range 2 {
		resp := TopMetricsResponse{Namespace: "shop"}
		buildTopWorkloadItems(map[string]TopPodMetrics{"shop/api-0": old, "shop/api-1": recent}, GetResourceCache(), &resp)
		if len(resp.Workloads) != 1 {
			t.Fatalf("workloads %+v", resp.Workloads)
		}
		w := resp.Workloads[0]
		f := SummarizeUsageTiming(k8score.MetricsPollSucceeded, w.timing, now)
		if w.Pods != 2 || w.CPUMilli != 30 || *f.OldestPollAgeSeconds != 60 || *f.OldestSampleAgeSeconds != 3600 {
			t.Fatalf("%+v %+v", w, f)
		}
		old, recent = recent, old
	}
}
