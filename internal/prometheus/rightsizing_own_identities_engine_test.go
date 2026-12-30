//go:build promengine

package prometheus

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgopencost "github.com/skyhook-io/radar/pkg/opencost"
	"github.com/skyhook-io/radar/pkg/prom"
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
		blind     bool
	}
	own := func(extra map[string]string) source {
		return source{extra: extra, uid: ownUID, node: "node-a", pod: "api-0", mib: 100, from: start, to: end, inventory: true, usage: true}
	}
	foreign := func(extra map[string]string, node, pod string) source {
		return source{extra: extra, uid: foreignUID, node: node, pod: pod, mib: 1000, from: start, to: end, inventory: true, usage: true}
	}
	usageOnly := func(s source) source { s.inventory = false; return s }
	nodeless := func(s source) source { s.node = ""; return s }
	blind := func(s source) source { s.inventory, s.blind = false, true; return s }
	cpuOnly := func(s source) source { s.inventory, s.cpuOnly = false, true; return s }
	during := func(s source, from, to time.Time) source { s.from, s.to = from, to; return s }
	prod, eu := map[string]string{"cluster": "prod"}, map[string]string{"location": "eu"}
	managed := map[string]string{"cluster": "prod", "project_id": "p", "location": "eu"}

	families := func(sources []source, noPodInfo bool) []engineFamily {
		var info, namespaces, owners, memory, cpu, periods, throttled []engineSeries
		for _, s := range sources {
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
				if s.blind {
					container["id"] = ""
				}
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
				cpu = append(cpu, series(s.mib/400, container))
			}
		}
		families := []engineFamily{
			{name: metricPodOwner, series: owners}, {name: metricMemoryWorkingSet, series: memory},
			{name: metricCPUUsage, counter: true, series: cpu}, {name: metricCFSPeriods, counter: true, series: periods}, {name: metricThrottledPeriods, counter: true, series: throttled},
		}
		if !noPodInfo {
			families = append(families, engineFamily{name: metricPodInfo, series: info}, engineFamily{name: metricNamespaceCreated, series: namespaces})
		}
		return families
	}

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
		{name: "another cluster's usage that names neither Node nor Pod UID", sources: []source{own(eu), blind(foreign(eu, "", "api-0"))}, want: ViewScopeLabelMissing},
		{name: "location only without any Node", sources: []source{nodeless(own(eu)), foreign(eu, "", "api-1")}, noPodInfo: true, want: ViewScopeLabelMissing},
		{name: "another cluster's usage only", sources: []source{own(nil), usageOnly(foreign(prod, "node-b", "api-1"))}, want: ViewScopeSeveralClusters},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := engineClient(startEnginePrometheus(t, families(tc.sources, tc.noPodInfo)), nil)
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
			if ttl := viewScopeTTL(scope); ttl != viewScopeUnscopedTTL {
				t.Errorf("decision kept for %v, want %v", ttl, viewScopeUnscopedTTL)
			}
			if wire := scope.Wire(); !wire.OwnPodsOnly || wire.Note != viewScopeOwnIdentitiesNote {
				t.Errorf("wire scope = %+v", wire)
			}
			queries := buildRightsizingScanQueries([]scanWorkload{scanTestWorkload("StatefulSet", "shop", "api", "app")}, scope)
			// A global view drops a cluster whose store is down, history included,
			// and shows it again while this decision is still cached.
			returned := append(slices.Clone(tc.sources), foreign(map[string]string{"location": "us"}, "node-b", "api-0"))
			for name, store := range map[string]*Client{
				"alone":                         c,
				"after another cluster returns": engineClient(startEnginePrometheus(t, families(returned, tc.noPodInfo)), nil),
			} {
				for family, want := range map[string]float64{"memory": 100 * engineMiB, "cpu": .25, "throttle": .1} {
					if got := scalarAt(t, store, queries[family], end); got < want*.999 || got > want*1.001 {
						t.Errorf("%s: %s = %g, want %g", name, family, got, want)
					}
				}
			}
		})
	}
}

// While a decision is cached, another cluster's store can come back. A store
// accepted without a proven cluster label keeps reading only what was checked.
func TestEngineViewsIgnoreAClusterThatReturns(t *testing.T) {
	const ownUID, foreignUID = "aaaaaaaa-0000-4000-8000-000000000001", "bbbbbbbb-0000-4000-8000-000000000001"
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "web-0", UID: types.UID(ownUID)}, Spec: corev1.PodSpec{NodeName: "node-a"}}
	system := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system"}}
	if err := k8s.InitTestResourceCache(fake.NewClientset(pod, system, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-a"}})); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	cache := k8s.GetResourceCache()
	end := time.Now().Truncate(30 * time.Second).Add(-90 * time.Second)

	type source struct {
		uid              string
		inventory, usage map[string]string
		mib              float64
	}
	families := func(sources ...source) []engineFamily {
		names := []string{metricPodInfo, metricPodOwner, metricRestarts, metricMemoryWorkingSet, metricCPUUsage, metricCFSPeriods, metricThrottledPeriods, pkgopencost.MetricCPUAllocation, pkgopencost.MetricNodeCPUHourlyCost}
		series := map[string][]engineSeries{}
		for _, s := range sources {
			add := func(name string, value float64, all ...map[string]string) {
				labels := map[string]string{"namespace": "shop", "pod": "web-0"}
				for _, extra := range all {
					maps.Copy(labels, extra)
				}
				series[name] = append(series[name], engineSeries{labels: labels, value: value, rate: value, start: end.Add(-2 * time.Hour), end: end})
			}
			container := map[string]string{"container": "app", "id": "/kubepods/burstable/pod" + s.uid + "/c"}
			add(metricPodInfo, 1, s.inventory, map[string]string{"uid": s.uid, "node": "node-a"})
			add(metricPodOwner, 1, s.inventory, map[string]string{"uid": s.uid, "owner_kind": "StatefulSet", "owner_name": "web", "owner_is_controller": "true"})
			add(metricRestarts, 0, s.inventory, map[string]string{"container": "app"})
			add(metricMemoryWorkingSet, s.mib*engineMiB, s.usage, container)
			add(metricCPUUsage, s.mib/400, s.usage, container, map[string]string{"cpu": "total"})
			add(metricCFSPeriods, 10, s.usage, container)
			add(metricThrottledPeriods, s.mib/100, s.usage, container)
			node := map[string]string{"node": "node-" + s.uid[:1]}
			add(pkgopencost.MetricCPUAllocation, s.mib/100, s.usage, container, node)
			add(pkgopencost.MetricNodeCPUHourlyCost, 1, s.usage, node)
		}
		var out []engineFamily
		for _, name := range names {
			out = append(out, engineFamily{name: name, counter: name == metricCPUUsage || name == metricCFSPeriods || name == metricThrottledPeriods, series: series[name]})
		}
		return out
	}

	prometheus, prod := map[string]string{"prometheus": "eu"}, map[string]string{"cluster": "prod"}
	for name, tc := range map[string]struct {
		inventory, usage, returning map[string]string
		mixed                       bool
	}{
		"prometheus, then location":       {inventory: prometheus, usage: prometheus, returning: map[string]string{"location": "us"}},
		"prometheus, then cluster":        {inventory: prometheus, usage: prometheus, returning: map[string]string{"cluster": "b"}},
		"no labels, then cluster":         {returning: map[string]string{"cluster": "b"}},
		"only inventory labeled":          {inventory: prod, returning: map[string]string{"cluster": "b"}},
		"nothing but prometheus to go by": {inventory: prometheus, usage: prometheus, returning: map[string]string{"prometheus": "us"}, mixed: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			own := source{ownUID, tc.inventory, tc.usage, 100}
			alone := engineClient(startEnginePrometheus(t, families(own)), nil)
			returned := engineClient(startEnginePrometheus(t, families(own, source{foreignUID, tc.returning, tc.returning, 900})), nil)
			req := rightsizingScopeRequest(`namespace="shop"`, "shop", false, rightsizingAnchors{podNamespace: "shop", pods: []string{"web-0"}}, end)
			scope, err := alone.ResolveViewScope(context.Background(), req, cache)
			if err != nil || scope.State != ViewScopeUnlabeled || scope.Withheld || scope.Wire().OwnPodsOnly {
				t.Fatalf("scope = %+v, error = %v", scope, err)
			}
			if ttl := viewScopeTTL(scope); ttl != viewScopeUnscopedTTL {
				t.Errorf("decision kept for %v, want %v", ttl, viewScopeUnscopedTTL)
			}
			chart := func(category prom.MetricCategory) (scoped, unfiltered string) {
				req := namespaceChartScopeRequest("shop", category, 0, cache)
				req.At = end
				view, err := alone.ResolveViewScope(context.Background(), req, cache)
				if err != nil || view.State != ViewScopeUnlabeled || view.Withheld {
					t.Fatalf("%s chart scope = %+v, error = %v", category, view, err)
				}
				return prom.BuildNamespaceQueryFiltered("shop", category, true, view.Filter), prom.BuildNamespaceQuery("shop", category)
			}
			chartMemory, chartMemoryUnfiltered := chart(prom.CategoryMemory)
			chartCPU, chartCPUUnfiltered := chart(prom.CategoryCPU)
			cost, err := alone.ResolveViewScope(context.Background(), ViewScopeRequest{View: "cost", Joined: true, Span: 65 * time.Minute, Namespace: "shop", Metrics: []ViewMetric{
				podMetric(pkgopencost.MetricCPUAllocation, "", "web-0"), podMetric(pkgopencost.MetricNodeCPUHourlyCost, "", "web-0"), podMetric(pkgopencost.MetricMemoryAllocation, "", "web-0"),
			}}, cache)
			if err != nil || cost.State != ViewScopeUnlabeled || cost.Withheld {
				t.Fatalf("cost scope = %+v, error = %v", cost, err)
			}
			costOf := func(c *Client) float64 {
				return pkgopencost.ComputeCostSummaryFromProm(context.Background(), prom.NewClient(prom.NewHTTPTransport(strings.TrimSuffix(c.manualURL, "/"), "", nil)), pkgopencost.SummaryOptions{SkipNodeCost: true, Scope: pkgopencost.StoreScope{Filter: cost.Filter, Strict: true}}).TotalAllocatedCost
			}
			if got := costOf(alone); got < .999 || got > 1.001 {
				t.Errorf("costs of this cluster alone = %g, want 1", got)
			}
			wantCost := 1.0
			if tc.mixed {
				wantCost = 10
			}
			if got := costOf(returned); got < wantCost*.999 || got > wantCost*1.001 {
				t.Errorf("costs after another cluster returns = %g, want %g", got, wantCost)
			}
			batch := []scanWorkload{scanTestWorkload("StatefulSet", "shop", "web", "app")}
			selection := metricSelection{podPattern: "^web-.*$", scope: scope}
			unfiltered := selection
			unfiltered.scope = ViewScope{State: ViewScopeUnlabeled}
			for _, read := range []struct {
				name           string
				query, without string
				want, mixed    float64
			}{
				{"scan memory", buildRightsizingScanQueries(batch, scope)["memory"], buildRightsizingScanQueries(batch, unfiltered.scope)["memory"], 100 * engineMiB, 900 * engineMiB},
				{"scan CPU", buildRightsizingScanQueries(batch, scope)["cpu"], buildRightsizingScanQueries(batch, unfiltered.scope)["cpu"], .25, 2.25},
				{"scan throttling", buildRightsizingScanQueries(batch, scope)["throttle"], buildRightsizingScanQueries(batch, unfiltered.scope)["throttle"], .1, .5},
				{"panel memory", buildRightsizingQueries("shop", selection)["memory_stat"], buildRightsizingQueries("shop", unfiltered)["memory_stat"], 100 * engineMiB, 900 * engineMiB},
				{"panel CPU", buildRightsizingQueries("shop", selection)["cpu_stat"], buildRightsizingQueries("shop", unfiltered)["cpu_stat"], .25, 2.25},
				{"memory chart", chartMemory, chartMemoryUnfiltered, 100 * engineMiB, 900 * engineMiB},
				{"CPU chart", chartCPU, chartCPUUnfiltered, .25, 2.5},
			} {
				if got, before := scalarAt(t, alone, read.query, end), scalarAt(t, alone, read.without, end); got != before || got < read.want*.999 || got > read.want*1.001 {
					t.Errorf("%s of this cluster alone = %g, without the filter %g, want %g", read.name, got, before, read.want)
				}
				want := read.want
				if tc.mixed {
					want = read.mixed
				}
				if got := scalarAt(t, returned, read.query, end); got < want*.999 || got > want*1.001 {
					t.Errorf("%s after another cluster returns = %g, want %g", read.name, got, want)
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
	// web-0's two counters carry different labels, web-1 is quiet.
	for _, pod := range []string{"web-0", "web-1"} {
		owners = append(owners, engineSeries{labels: map[string]string{"namespace": "shop", "pod": pod, "owner_kind": "StatefulSet", "owner_name": "web", "owner_is_controller": "true"}, value: 1, start: start, end: end})
	}
	add("web-0", "", 3, 10)
	throttled[len(throttled)-1].labels = map[string]string{"namespace": "shop", "pod": "web-0", "container": "app", "cluster": "prod"}
	add("web-1", "", 0, 10)
	c := engineClient(startEnginePrometheus(t, []engineFamily{{name: metricPodOwner, series: owners}, {name: metricCFSPeriods, counter: true, series: periods}, {name: metricThrottledPeriods, counter: true, series: throttled}}), nil)
	scope := ViewScope{State: ViewScopeUnlabeled, CollectedTwice: true}
	for workload, want := range map[string]float64{"api": .125, "db": .12, "web": .15} {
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

// The Pods that vouch for an identity are a sample. Another cluster's Pod must
// be noticed under the name of one of this cluster's that isn't in it.
func TestEngineRightsizingOwnIdentitiesChecksEveryPod(t *testing.T) {
	end := time.Now().Truncate(30 * time.Second).Add(-90 * time.Second)
	uid := func(cluster string, i int) string { return fmt.Sprintf("%s-0000-4000-8000-%012d", cluster, i) }
	var pods []*corev1.Pod
	var memory []engineSeries
	add := func(uid, pod string, extra map[string]string) {
		labels := map[string]string{"namespace": "shop", "pod": pod, "container": "app", "id": "/kubepods.slice/kubepods-pod" + strings.ReplaceAll(uid, "-", "_") + ".slice/c"}
		maps.Copy(labels, extra)
		memory = append(memory, engineSeries{labels: labels, value: 1, start: end.Add(-30 * time.Minute), end: end})
	}
	prod := map[string]string{"cluster": "prod"}
	for i := range 60 {
		name := fmt.Sprintf("api-%d", i)
		pods = append(pods, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: name, UID: types.UID(uid("aaaaaaaa", i)), CreationTimestamp: metav1.NewTime(end.Add(time.Duration(i) * time.Second))}})
		add(uid("aaaaaaaa", i), name, nil)
		add(uid("aaaaaaaa", i), name, prod)
	}
	local := slices.Clone(memory)
	with := func(uid, pod string, extra map[string]string) []engineSeries {
		memory = slices.Clone(local)
		add(uid, pod, extra)
		return memory
	}
	// Every scrape target of the last case also serves a Pod of this cluster.
	onTarget := func(series []engineSeries, instance string) []engineSeries {
		out := slices.Clone(series)
		for i := range out {
			out[i].labels = maps.Clone(out[i].labels)
			out[i].labels["instance"] = instance
		}
		return out
	}
	kubelet := onTarget(local, "10.0.0.1:10250")
	onNode := func(series []engineSeries, instance string) []engineSeries {
		out := onTarget(series, instance)
		for i := range out {
			out[i].labels["node"] = "node-a"
		}
		return out
	}
	without := func(label string, series []engineSeries) []engineSeries {
		out := slices.Clone(series)
		for i := range out {
			out[i].labels = maps.Clone(out[i].labels)
			delete(out[i].labels, label)
		}
		return out
	}
	const static = "0123456789abcdef0123456789abcdef"
	pods = append(pods, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "proxy-node-a", UID: types.UID(uid("aaaaaaaa", 99)),
		Annotations: map[string]string{"kubernetes.io/config.hash": static}, CreationTimestamp: metav1.NewTime(end.Add(time.Hour))}})
	staticPod := engineSeries{labels: map[string]string{"namespace": "shop", "pod": "proxy-node-a", "container": "app", "id": "/kubepods/burstable/pod" + static + "/c"}, value: 1, start: end.Add(-30 * time.Minute), end: end}
	nodes := []*corev1.Node{{ObjectMeta: metav1.ObjectMeta{Name: "node-a"}}}
	req, err := normalizeViewScopeRequest(rightsizingScopeRequest(`namespace="shop"`, "shop", false, rightsizingAnchors{podNamespace: "shop", pods: []string{"api-0"}}, end))
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		series []engineSeries
		want   bool
	}{
		"only this cluster":                    {local, true},
		"a static Pod":                         {append(slices.Clone(local), staticPod), true},
		"another cluster's namesake":           {with(uid("bbbbbbbb", 59), "api-59", prod), false},
		"a Pod this cluster doesn't have":      {with(uid("bbbbbbbb", 60), "api-60", prod), false},
		"that Pod on another scrape target":    {append(slices.Clone(kubelet), onTarget(with(uid("bbbbbbbb", 60), "api-60", prod)[len(local):], "10.0.0.2:10250")...), false},
		"a Pod that just went away":            {append(slices.Clone(kubelet), onTarget(with(uid("aaaaaaaa", 60), "api-60", prod)[len(local):], "10.0.0.1:10250")...), true},
		"a Pod that just went away, on a Node": {with(uid("aaaaaaaa", 60), "api-60", map[string]string{"cluster": "prod", "node": "node-a"}), true},
		"a Pod that just went away, on a Node both agents scrape": {append(append(onNode(local, "10.0.0.1:10250"), onNode(local, "node-a")...),
			onNode(with(uid("aaaaaaaa", 60), "api-60", prod)[len(local):], "node-a")...), true},
		"another cluster's Pod on a Node of the same name": {append(onNode(local, "10.0.0.1:10250"), onNode(with(uid("bbbbbbbb", 60), "api-60", prod)[len(local):], "10.9.0.1:10250")...), false},
		"that Pod without a cgroup id":                     {append(onNode(local, "10.0.0.1:10250"), without("id", onNode(with(uid("bbbbbbbb", 60), "api-60", prod)[len(local):], "10.9.0.1:10250"))...), false},
	} {
		t.Run(name, func(t *testing.T) {
			c := engineClient(startEnginePrometheus(t, []engineFamily{{name: metricMemoryWorkingSet, series: tc.series}}), nil)
			if filters, err := ownIdentityFilters(context.Background(), strictInstantQuerier{c}, req, end, pods, nodes, time.Unix(1700000000, 0)); err != nil || (filters != nil) != tc.want {
				t.Fatalf("filters = %v, error = %v, want own = %v", filters, err, tc.want)
			}
		})
	}
}
