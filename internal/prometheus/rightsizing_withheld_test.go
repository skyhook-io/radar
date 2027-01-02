package prometheus

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/prom"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

func TestRightsizingAddsUpCoresWithoutAWholeContainerCounter(t *testing.T) {
	full := podLevelQuerier(map[string]float64{"app": 0.1}, map[string]float64{"app": 100 << 20}, 2016)
	perCore := func(query string) bool { return strings.Contains(query, `cpu=~"cpu[0-9]+"`) }
	for name, tc := range map[string]struct {
		whole, wantFallback bool
	}{"per-core only": {wantFallback: true}, "whole container": {whole: true}} {
		t.Run("detail/"+name, func(t *testing.T) {
			q := &recordingRightsizingQuerier{answer: func(query string) (*prom.QueryResult, error) {
				if !tc.whole && strings.Contains(query, `cpu=~"total|"`) {
					return &prom.QueryResult{}, nil
				}
				return full(query)
			}}
			resp := computeRightsizing(context.Background(), q, "Deployment", "payments", "api", goldenWorkload("api-1"), unlabeledRightsizingScope())
			fellBack := false
			for _, query := range q.queries {
				fellBack = fellBack || perCore(query)
			}
			if row := rowFor(resp.Rows, "app", "cpu"); fellBack != tc.wantFallback || row.Observed == nil || row.SampleCount != 2016 {
				t.Fatalf("fallback = %v, row = %+v", fellBack, row)
			}
		})
	}

	t.Run("detail/mixed containers", func(t *testing.T) {
		wholeOnly := podLevelQuerier(map[string]float64{"app": .1}, map[string]float64{"app": 100 << 20, "sidecar": 100 << 20}, 2016)
		coresOnly := podLevelQuerier(map[string]float64{"app": .9, "sidecar": .2}, nil, 2016)
		fail := false
		q := &recordingRightsizingQuerier{answer: func(query string) (*prom.QueryResult, error) {
			if perCore(query) && fail {
				return nil, errors.New("boom")
			}
			if perCore(query) {
				return coresOnly(query)
			}
			return wholeOnly(query)
		}}
		workload := goldenWorkload("api-1")
		workload.containers = append(workload.containers, containerSpec{name: "sidecar"})
		resp := computeRightsizing(context.Background(), q, "Deployment", "payments", "api", workload, unlabeledRightsizingScope())
		for container, want := range map[string]float64{"app": .1, "sidecar": .2} {
			if row := rowFor(resp.Rows, container, "cpu"); row.Observed == nil || row.Observed.Value != want || row.SampleCount != 2016 {
				t.Errorf("%s = %+v, want %g", container, row, want)
			}
		}
		fail = true
		resp = computeRightsizing(context.Background(), q, "Deployment", "payments", "api", workload, unlabeledRightsizingScope())
		if app, sidecar := rowFor(resp.Rows, "app", "cpu"), rowFor(resp.Rows, "sidecar", "cpu"); app.Observed == nil || app.QueryError != "" || sidecar.QueryError == "" || len(resp.Warnings) != 1 || resp.Warnings[0].Code != "cpu_query_failed" {
			t.Errorf("app = %+v, sidecar = %+v, warnings = %+v", app, sidecar, resp.Warnings)
		}
	})

	t.Run("current Pods", func(t *testing.T) {
		workload := currentSizingWorkload()
		now := time.Unix(60000000, 0)
		client := &fakeScanQuerier{rangeFn: func(query string) (*prom.QueryResult, error) {
			if strings.Contains(query, `cpu=~"total|"`) {
				return &prom.QueryResult{}, nil
			}
			if strings.Contains(query, metricCPUUsage) && !strings.Contains(query, "sum without (cpu) (rate(") {
				t.Errorf("cores are not added up: %s", query)
			}
			var out []prom.Series
			for _, identity := range workload.workload.podIdentities {
				out = append(out, currentSizingSeries(identity, now.Add(-rightsizingWindow), 4, .2))
			}
			return &prom.QueryResult{ResultType: "matrix", Series: out}, nil
		}}
		got := queryCurrentPodRightsizing(context.Background(), client, workload, now)
		if len(got.cpu[scanKey{"apps", "Deployment", "api", "app"}]) != 4 || len(got.errors) != 0 {
			t.Fatalf("evidence = %+v", got)
		}
	})

	t.Run("scan/mixed batch", func(t *testing.T) {
		batch := []scanWorkload{scanTestWorkload("StatefulSet", "shop", "whole", "app"), scanTestWorkload("StatefulSet", "shop", "cores", "app")}
		series := func(workload string, value float64) prom.Series {
			return prom.Series{Labels: map[string]string{"namespace": "shop", "workload_kind": "StatefulSet", "workload": workload, "container": "app"}, DataPoints: []prom.DataPoint{{Value: value}}}
		}
		for _, fail := range []bool{false, true} {
			client := &fakeScanQuerier{rangeFn: func(query string) (*prom.QueryResult, error) {
				switch {
				case perCore(query) && fail:
					return nil, errors.New("boom")
				case perCore(query):
					return &prom.QueryResult{Series: []prom.Series{series("whole", 9), series("cores", 2)}}, nil
				case strings.Contains(query, metricMemoryWorkingSet):
					return &prom.QueryResult{Series: []prom.Series{series("whole", 1), series("cores", 1)}}, nil
				case strings.Contains(query, metricCPUUsage):
					return &prom.QueryResult{Series: []prom.Series{series("whole", 1)}}, nil
				}
				return &prom.QueryResult{}, nil
			}}
			got := queryRightsizingScanBatch(context.Background(), client, batch, time.Now(), unlabeledRightsizingScope(), &scanMemoryBudget{})
			whole, cores := got.cpu[scanKey{"shop", "StatefulSet", "whole", "app"}], got.cpu[scanKey{"shop", "StatefulSet", "cores", "app"}]
			if len(whole) != 1 || whole[0] != 1 || (len(cores) == 1) == fail || (got.errors["cpu"] != nil) != fail {
				t.Fatalf("fail = %v: cpu = %v, errors = %v", fail, got.cpu, got.errors)
			}
			for i, wantError := range []bool{false, fail} {
				if row := rowFor(buildScanWorkload(batch[i], got).Rows, "app", "cpu"); (row.QueryError != "") != wantError || (row.Observed == nil) != wantError {
					t.Errorf("fail = %v: %s = %+v", fail, batch[i].name, row)
				}
			}
		}
	})

	t.Run("scan/refused for memory", func(t *testing.T) {
		workload := scanTestWorkload("StatefulSet", "shop", "db", "app")
		series := prom.Series{Labels: map[string]string{"namespace": "shop", "workload_kind": "StatefulSet", "workload": "db", "container": "app"}, DataPoints: []prom.DataPoint{{Value: 1}}}
		other := prom.Series{Labels: map[string]string{"namespace": "shop", "workload_kind": "StatefulSet", "workload": "whole", "container": "app"}, DataPoints: []prom.DataPoint{{Value: 1}}}
		refused := false
		client := &fakeScanQuerier{rangeFn: func(query string) (*prom.QueryResult, error) {
			if perCore(query) && !refused {
				refused = true
				return nil, vmMemoryRefusal(150)
			}
			if perCore(query) || strings.Contains(query, metricMemoryWorkingSet) {
				return &prom.QueryResult{Series: []prom.Series{series}}, nil
			}
			if strings.Contains(query, metricCPUUsage) {
				return &prom.QueryResult{Series: []prom.Series{other}}, nil
			}
			return &prom.QueryResult{}, nil
		}}
		batch := []scanWorkload{workload, scanTestWorkload("StatefulSet", "shop", "whole", "app")}
		got := queryRightsizingScanBatch(context.Background(), client, batch, time.Now(), unlabeledRightsizingScope(), &scanMemoryBudget{})
		if !refused || len(got.cpu) != 2 || got.errors["cpu"] != nil {
			t.Fatalf("cpu = %v, errors = %v", got.cpu, got.errors)
		}
	})

	for name, fail := range map[string]bool{"answers": false, "fails": true} {
		t.Run("scan/"+name, func(t *testing.T) {
			workload := scanTestWorkload("StatefulSet", "shop", "db", "app")
			series := prom.Series{Labels: map[string]string{"namespace": "shop", "workload_kind": "StatefulSet", "workload": "db", "container": "app"}, DataPoints: []prom.DataPoint{{Value: 1}}}
			client := &fakeScanQuerier{rangeFn: func(query string) (*prom.QueryResult, error) {
				if perCore(query) && fail {
					return nil, errors.New("boom")
				}
				if perCore(query) || (strings.Contains(query, metricMemoryWorkingSet)) {
					return &prom.QueryResult{Series: []prom.Series{series}}, nil
				}
				return &prom.QueryResult{}, nil
			}}
			got := queryRightsizingScanBatch(context.Background(), client, []scanWorkload{workload}, time.Now(), unlabeledRightsizingScope(), &scanMemoryBudget{})
			if (got.errors["cpu"] != nil) != fail || (len(got.cpu) == 1) == fail {
				t.Fatalf("cpu = %v, errors = %v", got.cpu, got.errors)
			}
		})
	}
}

// A slow scope check must not leave the usage queries less time than they had
// without one.
func TestRightsizingScopeCheckHasItsOwnBudget(t *testing.T) {
	previous := rightsizingDetailTimeout
	rightsizingDetailTimeout = 400 * time.Millisecond
	t.Cleanup(func() { rightsizingDetailTimeout = previous })
	cache := initBindingTestCluster(t)
	client := testClient(t, "binding-test", cache)
	store, _ := bindingTestStore(t)
	connectBindingTestClient(t, client, store.URL)
	replaceRightsizingScopeResolver(t, func() { time.Sleep(rightsizingDetailTimeout + 50*time.Millisecond) })

	resp, err := client.RightsizingForWorkload(context.Background(), "Deployment", "shop", "api")
	if err != nil {
		t.Fatal(err)
	}
	if resp.Reason == ReasonRightsizingQueriesFailed || len(resp.Warnings) != 0 {
		t.Fatalf("the check used up the queries' time: %+v", resp)
	}
}

func TestViewScopeSaysWhyTheCheckFailed(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api-0", UID: "aaaaaaaa-0000-4000-8000-000000000001"}}
	if err := k8s.InitTestResourceCache(fake.NewClientset(pod)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	req := viewRequest(true, cpuMetric)
	req.Namespace = "shop"
	for warning, want := range map[string]string{"warnings": viewScopeIncompleteNote, "": viewScopeUnlabeledNote} {
		store := &viewScopeStore{answer: func(string) []byte { return attributionEvidence(nil, warning) }}
		scope, err := newViewScopeClient(t, store).ResolveViewScope(context.Background(), req, k8s.GetResourceCache())
		if err != nil || scope.Note != want {
			t.Errorf("%s: scope = %+v, error = %v", warning, scope, err)
		}
	}
	for _, note := range []string{viewScopeSeveralNote, viewScopeTimeoutNote, unverifiedClusterQualifier("m", nil).Note} {
		if !strings.Contains(note, "--prometheus-single-cluster") || !strings.Contains(note, "--prometheus-cluster-label") {
			t.Errorf("note names only one remedy: %s", note)
		}
	}
}

func TestOwnIdentityPods(t *testing.T) {
	now := time.Now()
	pod := func(namespace, name, uid string, age time.Duration) *corev1.Pod {
		return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID(uid), CreationTimestamp: metav1.NewTime(now.Add(-age))}}
	}
	pods := []*corev1.Pod{
		pod("shop", "young", "aaaaaaaa-0000-4000-8000-000000000001", time.Hour),
		pod("shop", "old", "aaaaaaaa-0000-4000-8000-000000000002", 48*time.Hour),
		pod("infra", "oldest", "aaaaaaaa-0000-4000-8000-000000000003", 96*time.Hour),
		pod("infra", "no-uid", "", 200*time.Hour),
	}
	got := ownIdentityPods(pods, "", []ViewMetric{{Name: "m", AnchorLabel: "pod", AnchorNamespace: "shop"}})
	var names []string
	for _, p := range got {
		names = append(names, p.Name)
	}
	if strings.Join(names, ",") != "old,young,oldest" {
		t.Fatalf("pods = %v", names)
	}
}

func TestOwnIdentitiesNeedReadableNodes(t *testing.T) {
	client := newViewScopeClient(t, &viewScopeStore{answer: func(string) []byte { t.Error("queried without Nodes"); return nil }})
	if _, ok, err := client.ownIdentitiesScope(context.Background(), viewRequest(true, cpuMetric), time.Now(), &k8s.ResourceCache{}); ok || err != nil {
		t.Fatalf("ok = %v, err = %v", ok, err)
	}
}

func TestViewScopeSaysWhyTheOwnershipCheckFailed(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api-0", UID: "aaaaaaaa-0000-4000-8000-000000000001"}}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-a"}}
	system := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: metav1.NamespaceSystem}}
	if err := k8s.InitTestResourceCache(fake.NewClientset(pod, node, system)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	const refused = `{"status":"error","errorType":"execution","error":"query processing would load too many samples into memory"}`
	for name, tc := range map[string]struct {
		answer      []byte
		delay       time.Duration
		note        string
		probeFailed bool
	}{
		"partial": {attributionEvidence(nil, "warnings"), 0, viewScopeIncompleteNote, true},
		"refused": {[]byte(refused), 0, viewScopeSeveralNote, false},
		"slow":    {attributionEvidence(nil, ""), time.Second, viewScopeTimeoutNote, true},
	} {
		t.Run(name, func(t *testing.T) {
			store := &viewScopeStore{answer: func(query string) []byte {
				switch {
				case strings.Contains(query, "topk(9,"):
					time.Sleep(tc.delay)
					return tc.answer
				case strings.Contains(query, "topk(2,"):
					return attributionEvidence([]prom.Series{viewRow(cpuMetric.Name, nil), viewRow(cpuMetric.Name, clusterA)}, "")
				}
				return attributionEvidence(nil, "")
			}}
			req := viewRequest(true, cpuMetric)
			req.View, req.Namespace = rightsizingScopeView, "shop"
			client := newViewScopeClient(t, store)
			// The caller gives up before the shared check does.
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			scope, err := client.ResolveViewScope(ctx, req, k8s.GetResourceCache())
			if (err != nil) != (tc.delay > 0) || !scope.Withheld || scope.ProbeFailed != tc.probeFailed || scope.Note != tc.note {
				t.Fatalf("scope = %+v, error = %v", scope, err)
			}
			if name != "refused" {
				return
			}
			asked := store.count()
			if _, err := client.ResolveViewScope(ctx, req, k8s.GetResourceCache()); err != nil || store.count() != asked {
				t.Errorf("asked the store again right after it refused: %d queries, then %d, error = %v", asked, store.count(), err)
			}
		})
	}
}
