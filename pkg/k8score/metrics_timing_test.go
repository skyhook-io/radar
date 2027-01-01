package k8score

import (
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	ktesting "k8s.io/client-go/testing"
)

func TestMetricsSnapshotPollScopeAndRecovery(t *testing.T) {
	client := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		PodMetricsGVR: "PodMetricsList", NodeMetricsGVR: "NodeMetricsList",
	})
	store := NewMetricsHistoryStore(client)
	defer store.Stop()
	store.Namespaces = func() []string { return []string{"a", "b"} }
	now := time.Now().UTC()
	first := now.Add(-time.Hour)
	timestamp := first.Add(-30 * time.Second)
	failures := map[string]bool{}
	omit := false
	client.PrependReactor("list", "*", func(action ktesting.Action) (bool, runtime.Object, error) {
		ns := action.GetNamespace()
		if failures[ns] {
			return true, nil, errors.New("private list error")
		}
		if omit {
			return true, &unstructured.UnstructuredList{}, nil
		}
		item := unstructured.Unstructured{Object: map[string]any{"timestamp": timestamp.Format(time.RFC3339Nano)}}
		item.SetName("one")
		usage := map[string]any{"cpu": "100m", "memory": "1Mi"}
		if ns != "" {
			item.SetNamespace(ns)
			item.Object["containers"] = []any{map[string]any{"name": "app", "usage": usage}}
		} else {
			item.Object["usage"] = usage
		}
		return true, &unstructured.UnstructuredList{Items: []unstructured.Unstructured{item}}, nil
	})
	pod := func(ns string, want MetricsPollStatus, n int, collected time.Time) {
		t.Helper()
		rows, status := store.PodMetricsSnapshot(ns)
		if status != want || len(rows) != n {
			t.Fatalf("namespace %q got %s and %d rows, want %s and %d", ns, status, len(rows), want, n)
		}
		if ns != "" && n == 1 {
			row := rows[0]
			if row.Namespace != ns || row.CPU != 100_000_000 || !row.Timing.OldestPoll.Equal(collected) || !row.Timing.OldestSample.Equal(timestamp) {
				t.Fatalf("%s: %+v", ns, row)
			}
		}
	}
	node := func(want MetricsPollStatus, collected time.Time) {
		t.Helper()
		rows, status := store.NodeMetricsSnapshot()
		if status != want || len(rows) != 1 || !rows[0].ObservedAt.Equal(collected) || !rows[0].Timing.OldestSample.Equal(timestamp) {
			t.Fatalf("node metrics %s %+v", status, rows)
		}
	}
	poll := func(at time.Time) {
		store.collectPodMetrics(t.Context(), at)
		store.collectNodeMetrics(t.Context(), at)
	}
	pod("a", MetricsPollUnknown, 0, time.Time{})
	poll(first)
	pod("a", MetricsPollSucceeded, 1, first)
	node(MetricsPollSucceeded, first)

	failures["b"] = true
	later := first.Add(time.Minute)
	poll(later)
	pod("", MetricsPollPartial, 2, time.Time{})
	pod("a", MetricsPollSucceeded, 1, later)
	pod("b", MetricsPollFailed, 1, first)
	pod("outside", MetricsPollUnknown, 0, time.Time{})
	failures["a"] = true
	poll(now)
	pod("", MetricsPollFailed, 2, time.Time{})
	pod("b", MetricsPollFailed, 1, first)
	node(MetricsPollSucceeded, now)

	delete(failures, "a")
	failures[""] = true
	poll(now)
	node(MetricsPollFailed, now)
	pod("b", MetricsPollFailed, 0, time.Time{})
	pod("a", MetricsPollSucceeded, 1, now)

	clear(failures)
	recovered := now.Add(time.Minute)
	poll(recovered)
	pod("", MetricsPollSucceeded, 2, time.Time{})
	pod("b", MetricsPollSucceeded, 1, recovered)
	node(MetricsPollSucceeded, recovered)
	omit = true
	store.Namespaces = func() []string { return []string{"b"} }
	poll(recovered.Add(time.Minute))
	pod("b", MetricsPollSucceeded, 1, recovered)
	pod("a", MetricsPollUnknown, 1, recovered)
}

func TestMetricsSampleTime(t *testing.T) {
	now := time.Now()
	for _, ts := range []any{nil, 123, "bad", now.Add(time.Hour).Format(time.RFC3339)} {
		if got := metricsSampleTime(map[string]any{"timestamp": ts}, now); !got.IsZero() {
			t.Errorf("timestamp %v produced %v", ts, got)
		}
	}
}

func TestPodMetricsSnapshotDiscoveryFailureScope(t *testing.T) {
	store := NewMetricsHistoryStoreWithResolver(dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), nil)
	defer store.Stop()
	store.Namespaces = func() []string { return []string{"team"} }
	store.collectPodMetrics(t.Context(), time.Now())
	for ns, want := range map[string]MetricsPollStatus{"team": MetricsPollFailed, "outside": MetricsPollUnknown, "": MetricsPollFailed} {
		if _, status := store.PodMetricsSnapshot(ns); status != want {
			t.Errorf("scope %q: got %q, want %q", ns, status, want)
		}
	}
}
