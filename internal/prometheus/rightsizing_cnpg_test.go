package prometheus

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/skyhook-io/radar/pkg/prom"
	"github.com/skyhook-io/radar/pkg/rightsizing"
)

func cnpgTestCluster(memory, sharedBuffers string) *unstructured.Unstructured {
	spec := map[string]any{"instances": int64(2), "resources": map[string]any{"requests": map[string]any{"cpu": "500m", "memory": memory}}}
	if sharedBuffers != "" {
		spec["postgresql"] = map[string]any{"parameters": map[string]any{"shared_buffers": sharedBuffers}}
	}
	return &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"namespace": "shop", "name": "pg"}, "spec": spec}}
}

func TestCNPGRightsizing(t *testing.T) {
	const Mi = 1024 * 1024
	for _, tc := range []struct {
		name, memory, sharedBuffers string
		observed                    float64
		want, reason                string
	}{
		{name: "a cut CloudNativePG would refuse is withheld", memory: "768Mi", sharedBuffers: "512MB", observed: 200 * Mi, reason: rightsizing.ReasonBelowSharedBuffers},
		{name: "a cut that ends at shared_buffers is allowed", memory: "1Gi", sharedBuffers: "512MB", observed: 200 * Mi, want: "512Mi"},
		{name: "without shared_buffers there is no floor", memory: "768Mi", observed: 200 * Mi, want: "384Mi"},
		{name: "an increase is unaffected", memory: "256Mi", sharedBuffers: "128MB", observed: 400 * Mi, want: "512Mi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workload, err := cnpgRightsizingWorkload(cnpgTestCluster(tc.memory, tc.sharedBuffers))
			if err != nil {
				t.Fatal(err)
			}
			workload.hpaAvailable = true
			workload.observePods([]*corev1.Pod{{ObjectMeta: metav1.ObjectMeta{Name: "pg-1"}, Status: corev1.PodStatus{QOSClass: corev1.PodQOSBurstable}}})
			var owner string
			usage := podLevelQuerier(map[string]float64{"postgres": 0.4}, map[string]float64{"postgres": tc.observed}, 2016)
			resp := computeRightsizing(context.Background(), fakeRightsizingQuerier(func(q string) (*prom.QueryResult, error) {
				if strings.HasPrefix(q, "sum(count_over_time(") {
					owner = q
				}
				// No restarts: a memory cut needs that evidence.
				if strings.HasPrefix(q, "sum by (container) (increase(") {
					return containerResult(map[string]float64{"postgres": 0}), nil
				}
				return usage(q)
			}), "Cluster", "shop", "pg", workload, ViewScope{})
			if !strings.Contains(owner, `owner_kind="Cluster",owner_name="pg"`) || resp.Replicas != 2 {
				t.Errorf("owner query %q, replicas %d", owner, resp.Replicas)
			}
			row := rowFor(resp.Rows, "postgres", "memory")
			got := ""
			if row.RecommendedReq != nil {
				got = *row.RecommendedReq
			}
			if got != tc.want || tc.reason != "" && row.RecommendationReason != tc.reason {
				t.Fatalf("recommended %q (%s), want %q (%s)", got, row.RecommendationReason, tc.want, tc.reason)
			}
			if tc.reason != "" && (row.RecommendedRequestValue != nil || row.ReductionLimited || row.Decision.Status != rightsizing.DecisionReview || !slices.Equal(row.Decision.Reasons, []string{tc.reason}) || row.HasIncompleteEvidence()) {
				t.Errorf("a withheld suggestion must read as a review: %+v", row)
			}
		})
	}
}

func TestCNPGRightsizingLeavesOutAPredecessorsSamples(t *testing.T) {
	created := time.Now().Add(-24 * time.Hour).Truncate(time.Second)
	for _, tc := range []struct {
		created time.Time
		cutoff  string
	}{
		{created, fmt.Sprintf("and on () (vector(time()) >= %d)", created.Add(5*time.Minute).Unix())},
		{created.Add(-6*24*time.Hour - time.Minute), fmt.Sprintf(">= %d)", created.Add(-6*24*time.Hour+4*time.Minute).Unix())},
		{created.Add(-7 * 24 * time.Hour), ""},
	} {
		cluster := cnpgTestCluster("768Mi", "")
		cluster.SetCreationTimestamp(metav1.NewTime(tc.created))
		workload, err := cnpgRightsizingWorkload(cluster)
		if err != nil {
			t.Fatal(err)
		}
		workload.podNames = []string{"pg-1"}
		for _, owned := range []float64{1, 0} {
			var mu sync.Mutex
			var evidence []string
			computeRightsizing(context.Background(), fakeRightsizingQuerier(func(q string) (*prom.QueryResult, error) {
				mu.Lock()
				defer mu.Unlock()
				evidence = append(evidence, q)
				if strings.HasPrefix(q, "sum(count_over_time(") {
					return &prom.QueryResult{Series: []prom.Series{{DataPoints: []prom.DataPoint{{Value: owned}}}}}, nil
				}
				return nil, nil
			}), "Cluster", "shop", "pg", workload, ViewScope{})
			if len(evidence) == 0 {
				t.Fatal("no evidence queries")
			}
			for _, q := range evidence {
				if tc.cutoff == "" && strings.Contains(q, "vector(") || tc.cutoff != "" && !strings.Contains(q, tc.cutoff) {
					t.Errorf("owned=%v created=%v: %s", owned, tc.created, q)
				}
			}
		}
	}
}

func TestCNPGSharedBuffers(t *testing.T) {
	const Mi = 1024 * 1024
	for raw, want := range map[string]int64{"512MB": 512 * Mi, "512": 512 * Mi, "1 GB": 1024 * Mi, "131072kB": 128 * Mi, "1.5GB": 1536 * Mi, "134217728B": 128 * Mi, "": 0, "25%": 0} {
		workload, err := cnpgRightsizingWorkload(cnpgTestCluster("1Gi", raw))
		if err != nil {
			t.Fatal(err)
		}
		if got := workload.sharedBuffers; (got == nil) != (want == 0) || got != nil && got.Value() != want {
			t.Errorf("%q = %v, want %d", raw, got, want)
		}
	}

	hugePages := cnpgTestCluster("256Mi", "512MB")
	_ = unstructured.SetNestedField(hugePages.Object, "512Mi", "spec", "resources", "limits", "hugepages-2Mi")
	if workload, err := cnpgRightsizingWorkload(hugePages); err != nil || workload.sharedBuffers != nil {
		t.Errorf("huge pages that hold shared_buffers lift the floor: %v, %v", workload.sharedBuffers, err)
	}
}

func TestCNPGRightsizingWorkloadDefaults(t *testing.T) {
	bare := &unstructured.Unstructured{Object: map[string]any{"metadata": map[string]any{"namespace": "shop", "name": "pg", "annotations": map[string]any{"cnpg.io/hibernation": "on"}}, "spec": map[string]any{}}}
	workload, err := cnpgRightsizingWorkload(bare)
	if err != nil || workload.replicas != 1 || !workload.scaledToZero || len(workload.containers) != 1 || workload.containers[0].memReq != nil {
		t.Errorf("workload = %+v, %v", workload, err)
	}
}
