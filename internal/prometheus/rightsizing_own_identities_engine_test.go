//go:build promengine

package prometheus

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

// A store holding one cluster can show several identities. Rightsizing reads
// it once every identity is shown to hold this cluster's Pods, and still
// withholds a store another cluster writes to.
func TestEngineRightsizingOwnIdentities(t *testing.T) {
	const ownUID, foreignUID = "aaaaaaaa-0000-4000-8000-000000000001", "bbbbbbbb-0000-4000-8000-000000000001"
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api-0", UID: types.UID(ownUID)}, Spec: corev1.PodSpec{NodeName: "node-a"}}
	created := time.Unix(1700000000, 0)
	system := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", CreationTimestamp: metav1.NewTime(created)}}
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-a"}}
	if err := k8s.InitTestResourceCache(fake.NewClientset(pod, node, system)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	cache := k8s.GetResourceCache()

	end := time.Now().Truncate(30 * time.Second).Add(-90 * time.Second)
	start, middle := end.Add(-time.Hour), end.Add(-30*time.Minute)
	type source struct {
		extra     map[string]string
		uid, node string
		pod       string
		mib       float64
		from, to  time.Time
		inventory bool
		usage     bool
		cpuOnly   bool
	}
	own := func(extra map[string]string) source {
		return source{extra: extra, uid: ownUID, node: "node-a", pod: "api-0", mib: 100, from: start, to: end, inventory: true, usage: true}
	}
	foreign := func(extra map[string]string, node, pod string) source {
		return source{extra: extra, uid: foreignUID, node: node, pod: pod, mib: 1000, from: start, to: end, inventory: true, usage: true}
	}
	usageOnly := func(s source) source { s.inventory = false; return s }
	nodeless := func(s source) source { s.node = ""; return s }
	cpuOnly := func(s source) source { s.inventory, s.cpuOnly = false, true; return s }
	during := func(s source, from, to time.Time) source { s.from, s.to = from, to; return s }
	prod, eu := map[string]string{"cluster": "prod"}, map[string]string{"location": "eu"}
	managed := map[string]string{"cluster": "prod", "project_id": "p", "location": "eu"}

	for _, tc := range []struct {
		name      string
		sources   []source
		noPodInfo bool
		want      ViewScopeState
	}{
		{name: "usage scraped twice", sources: []source{own(nil), usageOnly(own(prod))}, want: ViewScopeUnlabeled},
		{name: "everything scraped twice without Pod info", sources: []source{own(nil), own(prod)}, noPodInfo: true, want: ViewScopeUnlabeled},
		{name: "label removed", sources: []source{during(own(prod), start, middle), during(own(nil), middle, end)}, want: ViewScopeUnlabeled},
		{name: "location only", sources: []source{own(eu)}, want: ViewScopeUnlabeled},
		{name: "managed labels without Pod info", sources: []source{own(managed)}, noPodInfo: true, want: ViewScopeUnlabeled},
		{name: "another cluster under its own label", sources: []source{own(nil), foreign(map[string]string{"cluster": "b"}, "node-b", "api-1")}, want: ViewScopeSeveralClusters},
		{name: "another cluster in the same location", sources: []source{own(eu), foreign(eu, "node-b", "api-1")}, want: ViewScopeLabelMissing},
		{name: "another cluster in the same location with the same Node name", sources: []source{own(eu), foreign(eu, "node-a", "api-0")}, want: ViewScopeLabelMissing},
		{name: "another cluster that stopped reporting", sources: []source{own(nil), usageOnly(own(prod)), during(foreign(nil, "node-b", "api-1"), start, middle)}, want: ViewScopeSeveralClusters},
		{name: "another cluster's CPU only", sources: []source{own(nil), usageOnly(own(prod)), cpuOnly(foreign(prod, "node-b", "api-0"))}, want: ViewScopeSeveralClusters},
		{name: "another cluster's CPU without a Node", sources: []source{own(nil), usageOnly(own(prod)), cpuOnly(foreign(prod, "", "api-0"))}, want: ViewScopeSeveralClusters},
		{name: "location only without any Node", sources: []source{nodeless(own(eu)), foreign(eu, "", "api-1")}, noPodInfo: true, want: ViewScopeLabelMissing},
		{name: "another cluster's usage only", sources: []source{own(nil), usageOnly(foreign(prod, "node-b", "api-1"))}, want: ViewScopeSeveralClusters},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var info, namespaces, owners, memory, cpu, periods, throttled []engineSeries
			for _, s := range tc.sources {
				series := func(value float64, labels map[string]string) engineSeries {
					all := map[string]string{"namespace": "shop", "pod": s.pod}
					maps.Copy(all, s.extra)
					maps.Copy(all, labels)
					return engineSeries{labels: all, value: value, rate: value, start: s.from, end: s.to}
				}
				if s.inventory {
					clusterCreated := float64(created.Unix())
					if s.uid != ownUID {
						clusterCreated += 86400
					}
					namespaces = append(namespaces, series(clusterCreated, map[string]string{"namespace": "kube-system", "pod": "", "instance": "ksm-" + s.uid[:1]}))
					info = append(info, series(1, map[string]string{"uid": s.uid, "node": s.node}))
					owners = append(owners, series(1, map[string]string{"owner_kind": "StatefulSet", "owner_name": "api", "owner_is_controller": "true"}))
				}
				if s.usage {
					container := map[string]string{"container": "app", "id": "/kubepods/burstable/pod" + s.uid + "/c"}
					if s.node != "" {
						container["node"] = s.node
					}
					if !s.cpuOnly {
						memory = append(memory, series(s.mib*engineMiB, container))
						periods = append(periods, series(10, container))
						throttled = append(throttled, series(1, container))
					}
					container = maps.Clone(container)
					container["cpu"] = "total"
					cpu = append(cpu, series(.25, container))
				}
			}
			families := []engineFamily{
				{name: metricPodOwner, series: owners}, {name: metricMemoryWorkingSet, series: memory},
				{name: metricCPUUsage, counter: true, series: cpu}, {name: metricCFSPeriods, counter: true, series: periods}, {name: metricThrottledPeriods, counter: true, series: throttled},
			}
			if !tc.noPodInfo {
				families = append(families, engineFamily{name: metricPodInfo, series: info}, engineFamily{name: metricNamespaceCreated, series: namespaces})
			}
			c := engineClient(startEnginePrometheus(t, families), nil)
			req := rightsizingScopeRequest(`namespace="shop"`, "shop", false, rightsizingAnchors{podNamespace: "shop", pods: []string{"api-0"}}, end)
			scope, err := c.ResolveViewScope(context.Background(), req, cache)
			if err != nil || scope.State != tc.want || scope.Withheld != (tc.want != ViewScopeUnlabeled) {
				t.Fatalf("scope = %+v, error = %v, want %s", scope, err, tc.want)
			}
			chart := req
			chart.View = "chart"
			if got, err := c.ResolveViewScope(context.Background(), chart, cache); err != nil || !got.Withheld {
				t.Errorf("a view that may sum usage was opened up: %+v, %v", got, err)
			}
			if scope.Withheld {
				return
			}
			queries := buildRightsizingScanQueries([]scanWorkload{scanTestWorkload("StatefulSet", "shop", "api", "app")}, scope)
			for family, want := range map[string]float64{"memory": 100 * engineMiB, "cpu": .25, "throttle": .1} {
				if got := scalarAt(t, c, queries[family], end); got < want*.999 || got > want*1.001 {
					t.Errorf("%s = %g, want %g", family, got, want)
				}
			}
		})
	}
}

// A second agent that sees only the quiet replica must not dilute the other's
// throttling.
func TestEngineRightsizingUnevenDuplicateThrottling(t *testing.T) {
	end := time.Now().Truncate(30 * time.Second).Add(-90 * time.Second)
	start := end.Add(-30 * time.Minute)
	var owners, periods, throttled []engineSeries
	add := func(pod, agent string, rate, total float64) {
		labels := map[string]string{"namespace": "shop", "pod": pod, "container": "app", "cluster": agent}
		periods = append(periods, engineSeries{labels: labels, rate: total, start: start, end: end})
		throttled = append(throttled, engineSeries{labels: labels, rate: rate, start: start, end: end})
	}
	for _, pod := range []string{"api-0", "api-1"} {
		owners = append(owners, engineSeries{labels: map[string]string{"namespace": "shop", "pod": pod, "owner_kind": "StatefulSet", "owner_name": "api", "owner_is_controller": "true"}, value: 1, start: start, end: end})
	}
	add("api-0", "", 2.5, 10)
	add("api-1", "", 0, 10)
	add("api-1", "prod", 0, 5)
	// The agents disagree on db-0: 12% and 5%.
	owners = append(owners, engineSeries{labels: map[string]string{"namespace": "shop", "pod": "db-0", "owner_kind": "StatefulSet", "owner_name": "db", "owner_is_controller": "true"}, value: 1, start: start, end: end})
	add("db-0", "", .6, 5)
	add("db-0", "prod", .5, 10)
	c := engineClient(startEnginePrometheus(t, []engineFamily{{name: metricPodOwner, series: owners}, {name: metricCFSPeriods, counter: true, series: periods}, {name: metricThrottledPeriods, counter: true, series: throttled}}), nil)
	scope := ViewScope{State: ViewScopeUnlabeled, CollectedTwice: true}
	for workload, want := range map[string]float64{"api": .125, "db": .12} {
		selection := metricSelection{podPattern: "^" + workload + "-.*$", scope: scope}
		for name, query := range map[string]string{
			"detail": buildRightsizingQueries("shop", selection)["throttle"],
			"scan":   buildRightsizingScanQueries([]scanWorkload{scanTestWorkload("StatefulSet", "shop", workload, "app")}, scope)["throttle"],
		} {
			if got := scalarAt(t, c, query, end); got < want*.999 || got > want*1.001 {
				t.Errorf("%s throttling of %s = %g, want %g", name, workload, got, want)
			}
		}
	}
}
