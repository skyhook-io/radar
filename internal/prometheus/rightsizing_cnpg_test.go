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
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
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
	if err != nil || workload.replicas != 0 || !workload.scaledToZero || len(workload.containers) != 1 || workload.containers[0].memReq != nil {
		t.Errorf("workload = %+v, %v", workload, err)
	}
	bare.SetAnnotations(nil)
	if workload, err = cnpgRightsizingWorkload(bare); err != nil || workload.replicas != 1 || workload.scaledToZero {
		t.Errorf("running workload = %+v, %v", workload, err)
	}
}

func TestCNPGRightsizingIgnoresAnotherClusterKindsAutoscaler(t *testing.T) {
	for apiVersion, want := range map[string]bool{"postgresql.cnpg.io/v1": true, "cluster.x-k8s.io/v1beta1": false} {
		hpa := utilizationHPA("shop", "pg")
		hpa.Spec.ScaleTargetRef.Kind, hpa.Spec.ScaleTargetRef.APIVersion = "Cluster", apiVersion
		managed := rightsizing.HPATargets{}
		AddHPATargetResources(managed, hpa, "Cluster", "pg")
		if managed["cpu"] != want {
			t.Errorf("%s: managed = %v, want %v", apiVersion, managed, want)
		}
	}
}

// Hub accepts only Pods verified against a template, which a Cluster lacks.
func TestCNPGRightsizingThroughHubNamesTheMissingScope(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	client := testClient(t, "cnpg-rightsizing-hub", k8s.GetResourceCache())
	store, _ := bindingTestStore(t)
	connectBindingTestClient(t, client, store.URL)
	resolver := resolveRightsizingScope
	resolveRightsizingScope = func(context.Context, *Client, ViewScopeRequest, *k8s.ResourceCache) (ViewScope, error) {
		return ViewScope{State: ViewScopeUnlabeled}, nil
	}
	t.Cleanup(func() { resolveRightsizingScope = resolver })
	pod := sizingIdentityPod()
	resp, err := client.RightsizingForCNPGCluster(sizingTunnelTestContext(context.Background()), cnpgTestCluster("768Mi", ""), []*corev1.Pod{&pod}, nil)
	if err != nil || resp.Kind != "Cluster" || resp.SampleAvailable || !strings.Contains(resp.Reason, "Configure the Prometheus cluster scope") {
		t.Errorf("resp = %+v, %v", resp, err)
	}
}

func cnpgScanCluster(namespace, name string, created time.Time) *unstructured.Unstructured {
	cluster := cnpgTestCluster("768Mi", "512MB")
	cluster.SetAPIVersion("postgresql.cnpg.io/v1")
	cluster.SetKind("Cluster")
	cluster.SetNamespace(namespace)
	cluster.SetName(name)
	cluster.SetUID(types.UID(namespace + "-" + name))
	cluster.SetCreationTimestamp(metav1.NewTime(created))
	return cluster
}

var cnpgScanResources = []k8s.APIResource{{Group: "postgresql.cnpg.io", Version: "v1", Kind: "Cluster", Name: "clusters", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}}}

func cnpgScanClient(clusters ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		{Group: "postgresql.cnpg.io", Version: "v1", Resource: "clusters"}: "ClusterList",
	}, clusters...)
}

func cnpgScanPod(namespace, name, apiVersion, uid string) *corev1.Pod {
	controller := true
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID(name), Labels: map[string]string{"cnpg.io/cluster": "pg"}, OwnerReferences: []metav1.OwnerReference{{APIVersion: apiVersion, Kind: "Cluster", Name: "pg", UID: types.UID(uid), Controller: &controller}}},
		Status:     corev1.PodStatus{QOSClass: corev1.PodQOSBurstable, ContainerStatuses: []corev1.ContainerStatus{{Name: "postgres", LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", FinishedAt: metav1.Now()}}}}},
	}
}

func TestScanSizesCNPGClusters(t *testing.T) {
	unlabelled := cnpgScanPod("bank", "pg-2", "postgresql.cnpg.io/v1", "bank-pg")
	unlabelled.Labels = nil
	hpa := utilizationHPA("shop", "pg")
	hpa.Spec.ScaleTargetRef.Kind, hpa.Spec.ScaleTargetRef.APIVersion = "Cluster", "cluster.x-k8s.io/v1beta1"
	if err := k8s.InitTestResourceCache(fake.NewClientset(hpa,
		cnpgScanPod("shop", "pg-1", "postgresql.cnpg.io/v1", "shop-pg"),
		cnpgScanPod("bank", "pg-1", "postgresql.cnpg.io/v1", "a-deleted-namesake"),
		unlabelled,
	)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := k8s.InitTestDynamicResourceCache(cnpgScanClient(cnpgScanCluster("shop", "pg", old), cnpgScanCluster("bank", "pg", old)), cnpgScanResources); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)

	kinds := RightsizingScanKinds(k8s.GetResourceDiscovery())
	if len(kinds) != 4 || kinds[3] != (RightsizingScanKind{Kind: "Cluster", Group: "postgresql.cnpg.io", Resource: "clusters"}) || len(RightsizingWorkloadKinds) != 3 {
		t.Fatalf("kinds = %+v", kinds)
	}
	clusters, covered, read := readScanClusters(context.Background(), nil)
	if !read || covered != nil || len(clusters) != 2 {
		t.Fatalf("read %d Clusters of %v, %v", len(clusters), covered, read)
	}
	workloads, unavailable, _ := snapshotScanWorkloads(context.Background(), k8s.GetResourceCache(), map[string][]string{"Cluster": nil}, clusters, time.Now())
	if len(workloads) != 2 || len(unavailable) != 0 {
		t.Fatalf("workloads = %+v, unavailable %v", workloads, unavailable)
	}
	for _, workload := range workloads {
		w := workload.workload
		if workload.replicas != 2 || !w.hpaAvailable || len(w.hpaManaged) != 0 || w.liveInventoryUnavailable {
			t.Errorf("%s: %+v", workload.namespace, workload)
		}
		if got, want := w.currentPodOOM["postgres"], workload.namespace == "shop"; got != want {
			t.Errorf("%s: OOM kill = %v, want %v", workload.namespace, got, want)
		}
		key := scanKey{workload.namespace, "Cluster", "pg", "postgres"}
		w.currentPodOOM = map[string]bool{}
		out := buildScanWorkload(scanWorkload{kind: "Cluster", namespace: workload.namespace, name: "pg", replicas: 2, workload: w}, scanBatchEvidence{
			memory: map[scanKey][]float64{key: slices.Repeat([]float64{200 << 20}, 2016)}, restarts: map[scanKey]float64{key: 0},
		})
		if out.Group != "postgresql.cnpg.io" || rowFor(out.Rows, "postgres", "memory").RecommendationReason != rightsizing.ReasonBelowSharedBuffers {
			t.Errorf("%s: %+v", workload.namespace, out)
		}
	}
}

func TestScanReadsOnlyTheCNPGNamespacesRadarWatches(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	client := cnpgScanClient(cnpgScanCluster("shop", "pg", time.Now()), cnpgScanCluster("bank", "pg", time.Now()))
	client.PrependReactor("list", "clusters", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetNamespace() == "shop" {
			return false, nil, nil
		}
		return true, nil, apierrors.NewForbidden(a.GetResource().GroupResource(), "", nil)
	})
	if err := k8s.InitTestDynamicResourceCacheWithFallbacks(client, cnpgScanResources, []string{"shop", "bank"}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	for _, tc := range []struct {
		requested, covered []string
		read               bool
	}{
		{nil, []string{"shop"}, true},
		{[]string{"shop", "bank"}, []string{"shop"}, true},
		{[]string{"bank"}, []string{}, false},
	} {
		clusters, covered, read := readScanClusters(context.Background(), tc.requested)
		if covered == nil || !slices.Equal(covered, tc.covered) || read != tc.read || len(clusters) != len(tc.covered) {
			t.Errorf("%v: %d Clusters, covered %v, read %v", tc.requested, len(clusters), covered, read)
		}
	}
	metrics := testClient(t, "cnpg-scan", k8s.GetResourceCache())
	resp := runRightsizingScan(context.Background(), RightsizingScanScope{NamespacesByKind: map[string][]string{"Cluster": nil}}, metrics, k8s.GetResourceCache(), func(RightsizingScanResponse) {})
	if resp.Coverage.WorkloadsDiscovered != 1 || !slices.Equal(resp.Coverage.PartiallyCachedKinds, []string{"Cluster"}) || !slices.Equal(resp.Coverage.ScannedNamespacesByKind["Cluster"], []string{"shop"}) {
		t.Errorf("coverage = %+v", resp.Coverage)
	}
	resp = runRightsizingScan(context.Background(), RightsizingScanScope{NamespacesByKind: map[string][]string{"Cluster": {"bank"}}, RestrictedKinds: []string{"Deployment", "StatefulSet", "DaemonSet"}}, metrics, k8s.GetResourceCache(), func(RightsizingScanResponse) {})
	if !slices.Equal(resp.Coverage.UnavailableKinds, []string{"Cluster"}) || len(resp.Coverage.PartiallyCachedKinds) != 0 || resp.Reason != "workload_kinds_unavailable" {
		t.Errorf("unread Clusters: %+v", resp)
	}
}

func TestScanCountsClustersAmongUnreadableKindsOnlyWhereServed(t *testing.T) {
	builtin := []string{"Deployment", "StatefulSet", "DaemonSet"}
	for _, tc := range []struct {
		name  string
		scope RightsizingScanScope
		want  string
	}{
		{"CloudNativePG not installed", RightsizingScanScope{RestrictedKinds: builtin}, "workload_kinds_unavailable"},
		{"only Clusters readable", RightsizingScanScope{RestrictedKinds: builtin, NamespacesByKind: map[string][]string{"Cluster": nil}}, "limited_scope_no_workloads"},
		{"Clusters denied too", RightsizingScanScope{RestrictedKinds: append(slices.Clone(builtin), "Cluster")}, "workload_kinds_unavailable"},
	} {
		if resp := computeRightsizingScan(context.Background(), &fakeScanQuerier{}, nil, newRightsizingScanResponse(time.Now(), tc.scope)); resp.Reason != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, resp.Reason, tc.want)
		}
	}
	if kinds := RightsizingScanKinds(nil); len(kinds) != 3 {
		t.Errorf("without CloudNativePG: %+v", kinds)
	}
}

func TestScanQueriesReadClusterPodsAndLeaveOutAPredecessors(t *testing.T) {
	if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	old, recreated := time.Now().Add(-30*24*time.Hour), time.Now().Add(-3*24*time.Hour)
	workloads, _, _ := snapshotScanWorkloads(context.Background(), k8s.GetResourceCache(), map[string][]string{"Cluster": nil}, []*unstructured.Unstructured{
		cnpgScanCluster("shop", "pg", old), cnpgScanCluster("shop", "pg2", old), cnpgScanCluster("shop", "young", recreated),
	}, time.Now())
	sortScanWorkloads(workloads)
	owner := rightsizingScanOwnerVector(append(workloads, scanWorkload{kind: "StatefulSet", namespace: "shop", name: "queue"}), ViewScope{})
	term := func(kind, names, cutoff string) string {
		return `label_replace((label_replace(max by (namespace,pod,owner_name) (kube_pod_owner{namespace="shop",owner_kind="` + kind + `",owner_name=~"^(` + names + `)$",owner_is_controller="true"}), "workload", "$1", "owner_name", "(.*)")` + cutoff + `), "workload_kind", "` + kind + `", "workload", ".*")`
	}
	want := strings.Join([]string{
		term("Cluster", "young", fmt.Sprintf(" and on () (vector(time()) >= %d)", recreated.Add(5*time.Minute).Unix())),
		term("StatefulSet", "queue", ""),
		term("Cluster", "pg|pg2", ""),
	}, " or ")
	if owner != want {
		t.Errorf("owner vector\n got %s\nwant %s", owner, want)
	}
}

func TestScanSaysClustersNeedAClusterScope(t *testing.T) {
	workload, err := cnpgRightsizingWorkload(cnpgScanCluster("shop", "pg", time.Now().Add(-30*24*time.Hour)))
	if err != nil {
		t.Fatal(err)
	}
	resp := computeRightsizingScanProgress(context.Background(), &fakeScanQuerier{}, func(context.Context, []scanWorkload) (ViewScope, error) { return currentPodUIDScope(), nil },
		[]scanWorkload{{kind: "Cluster", namespace: "shop", name: "pg", replicas: 2, workload: workload}}, newRightsizingScanResponse(time.Now(), RightsizingScanScope{}), func(RightsizingScanResponse) {})
	if len(resp.Warnings) != 1 || resp.Warnings[0].Code != "cluster_scope_required" || !strings.Contains(resp.Warnings[0].Message, "Configure the Prometheus cluster scope") {
		t.Errorf("warnings = %+v", resp.Warnings)
	}
	if len(resp.Workloads) != 1 || resp.Workloads[0].Rows[0].RecommendationReason != "cluster_scope_required" {
		t.Errorf("workloads = %+v", resp.Workloads)
	}
}
