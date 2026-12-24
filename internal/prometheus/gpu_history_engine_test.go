//go:build promengine

package prometheus

import (
	"context"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/prom"
)

func TestEngineGPUHistorySelectsOwnedPodsAtEachTimestamp(t *testing.T) {
	end := time.Now().UTC().Truncate(time.Minute).Add(-time.Minute)
	start := end.Add(-time.Hour)
	handover := start.Add(30 * time.Minute)
	labels := func(kv ...string) map[string]string {
		out := map[string]string{"job": "dcgm", "instance": "dcgm:9400"}
		for i := 0; i+1 < len(kv); i += 2 {
			out[kv[i]] = kv[i+1]
		}
		return out
	}
	owner := func(cluster, pod, kind, name string) map[string]string {
		return labels("job", "ksm", "cluster", cluster, "namespace", "ml", "pod", pod, "owner_kind", kind, "owner_name", name, "owner_is_controller", "true")
	}
	metric := dcgmMetricGREngineUtilRatio
	url := startEnginePrometheus(t, []engineFamily{
		{name: "kube_pod_owner", series: []engineSeries{
			{labels: owner("west", "trainer-old", "ReplicaSet", "trainer-1"), value: 1, start: start, end: handover},
			{labels: owner("west", "trainer-new", "ReplicaSet", "trainer-2"), value: 1, start: handover, end: end},
			{labels: owner("west", "other", "ReplicaSet", "other-1"), value: 1, start: start, end: end},
		}},
		{name: "kube_replicaset_owner", series: []engineSeries{
			{labels: labels("job", "ksm", "cluster", "west", "namespace", "ml", "replicaset", "trainer-1", "owner_kind", "Deployment", "owner_name", "trainer", "owner_is_controller", "true"), value: 1, start: start, end: end},
			{labels: labels("job", "ksm", "cluster", "west", "namespace", "ml", "replicaset", "trainer-2", "owner_kind", "Deployment", "owner_name", "trainer", "owner_is_controller", "true"), value: 1, start: start, end: end},
			{labels: labels("job", "ksm", "cluster", "west", "namespace", "ml", "replicaset", "other-1", "owner_kind", "Deployment", "owner_name", "other", "owner_is_controller", "true"), value: 1, start: start, end: end},
		}},
		{name: metric, series: []engineSeries{
			{labels: labels("cluster", "west", "gpu", "0", "namespace", "ml", "pod", "trainer-old"), value: .9, start: start, end: handover},
			// honor_labels: false keeps the exporter's own Pod in namespace and pod.
			{labels: labels("cluster", "west", "gpu", "0", "namespace", "gpu-operator", "pod", "dcgm-exporter-x", "exported_namespace", "ml", "exported_pod", "trainer-new"), value: .2, start: handover, end: end},
			{labels: labels("cluster", "west", "gpu", "1", "namespace", "ml", "pod", "other"), value: .5, start: start, end: end},
			{labels: labels("cluster", "east", "gpu", "0", "namespace", "ml", "pod", "trainer-old"), value: .7, start: start, end: end},
		}},
	})
	query, err := buildWorkloadHistoryDCGMQuery(metric, "", prom.WorkloadHistory{
		Kind: "Deployment", Namespace: "ml", Name: "trainer", Scope: prom.WorkloadMetricsScope{ClusterLabels: map[string]string{"cluster": "west"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := prom.NewClient(prom.NewHTTPTransport(url, "", nil)).QueryWorkloadRange(context.Background(), query, start, end, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]float64{}
	for _, s := range result.Series {
		got[s.Labels[gpuHistoryPodLabel]+"@"+s.Labels["cluster"]] = s.DataPoints[len(s.DataPoints)/2].Value
	}
	if len(got) != 2 || got["trainer-old@west"] != .9 || got["trainer-new@west"] != .2 {
		t.Fatalf("selected %v, want both of the Deployment's Pods in west only", got)
	}
}
